package science

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
)

// The Prometheus stage export (day8eng/regress/cp-prep/tools/export_prometheus.py)
// carries no schema strings: SUMMARY.json is written last as the completion
// marker, DERIVED.json holds the evaluator's derived query_range results at
// the 5 s step. Both are evaluator-class (raw scrapes may carry fault
// labels).

// PromStepS is the export step.
const PromStepS = 5

// derivedNames are the DERIVED.json queries the exporter writes.
var derivedNames = map[string]bool{"front_door_rps": true, "internal_http_rps": true, "http_rps_by_service_status": true,
	"first_attempt_rps": true, "retry_rps": true, "retry_by_service": true, "retry_suppressed_rps": true,
	"error_ratio_by_service": true, "http_p95_s": true, "queue_depth_max": true, "targets_up": true}

// PromSeries is one derived series: absolute epoch seconds and values
// (nil where Prometheus returned NaN or Inf).
type PromSeries struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
	T      []float64         `json:"t"`
	V      []*float64        `json:"v"`
}

// PromExport is a verified SUMMARY + DERIVED pair.
type PromExport struct {
	Namespace     string       `json:"namespace"`
	Start         float64      `json:"start"`
	End           float64      `json:"end"`
	StepS         float64      `json:"step_s"`
	Series        []PromSeries `json:"series"`
	SummarySHA256 string       `json:"summary_sha256"`
	DerivedSHA256 string       `json:"derived_sha256"`
}

// DecodePromExport parses SUMMARY.json and DERIVED.json of one stage and
// binds them to the episode's namespace (arena-<episode id>).
func DecodePromExport(summary, derived []byte, episodeID string) (PromExport, error) {
	if err := keys("prom-summary", summary, []string{"namespace", "start", "end", "step_s", "metrics"}, nil); err != nil {
		return PromExport{}, err
	}
	var s struct {
		Namespace string  `json:"namespace"`
		Start     float64 `json:"start"`
		End       float64 `json:"end"`
		StepS     float64 `json:"step_s"`
		Metrics   map[string]struct {
			Series  int `json:"series"`
			Samples int `json:"samples"`
		} `json:"metrics"`
	}
	if err := loose("prom-summary", summary, &s); err != nil {
		return PromExport{}, err
	}
	if s.Namespace == "" || s.Namespace != "arena-"+episodeID {
		return PromExport{}, refuse("prom-summary", EIdentityMismatch, "namespace %q is not arena-%s", s.Namespace, episodeID)
	}
	if !(s.End > s.Start) || s.StepS != PromStepS {
		return PromExport{}, refuse("prom-summary", EInvalidRecord, "range or step")
	}
	var rawD map[string][]struct {
		Metric map[string]string    `json:"metric"`
		Values [][2]json.RawMessage `json:"values"`
	}
	if err := loose("prom-derived", derived, &rawD); err != nil {
		return PromExport{}, err
	}
	out := PromExport{Namespace: s.Namespace, Start: s.Start, End: s.End, StepS: s.StepS, Series: []PromSeries{},
		SummarySHA256: SHA256Hex(summary), DerivedSHA256: SHA256Hex(derived)}
	names := make([]string, 0, len(rawD))
	for n := range rawD {
		if !derivedNames[n] {
			return PromExport{}, refuse("prom-derived", EUnknownField, "derived query %q", n)
		}
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		for _, r := range rawD[n] {
			ps := PromSeries{Name: n, Labels: r.Metric, T: make([]float64, 0, len(r.Values)), V: make([]*float64, 0, len(r.Values))}
			if ps.Labels == nil {
				ps.Labels = map[string]string{}
			}
			prev := math.Inf(-1)
			for _, pair := range r.Values {
				var ts float64
				var vs string
				if json.Unmarshal(pair[0], &ts) != nil || json.Unmarshal(pair[1], &vs) != nil || ts <= prev ||
					ts < s.Start-1 || ts > s.End+1 {
					return PromExport{}, refuse("prom-derived", EInvalidRecord, "%s sample", n)
				}
				prev = ts
				f, err := strconv.ParseFloat(vs, 64)
				if err != nil {
					return PromExport{}, refuse("prom-derived", EInvalidRecord, "%s value %q", n, vs)
				}
				ps.T = append(ps.T, ts)
				if math.IsNaN(f) || math.IsInf(f, 0) {
					ps.V = append(ps.V, nil)
				} else {
					ps.V = append(ps.V, &f)
				}
			}
			out.Series = append(out.Series, ps)
		}
	}

	return out, nil
}
