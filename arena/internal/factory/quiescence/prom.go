package quiescence

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// series is one exported Prometheus range series.
type series struct {
	labels map[string]string
	t, v   []float64
}

// export is the stage's pinned Prometheus export (export_prom_v2.py): one
// <metric>.json range-query result per metric and SUMMARY.json.
type export struct {
	namespace  string
	start, end float64
	step       float64
	metrics    map[string][]series
}

// loadExport reads dir/SUMMARY.json and the named metric files. A missing
// summary is an error; a missing or unreadable metric file leaves the
// metric absent (its checks are then INCONCLUSIVE).
func loadExport(dir string, names ...string) (*export, error) {
	var sum struct {
		Namespace string  `json:"namespace"`
		Start     float64 `json:"start"`
		End       float64 `json:"end"`
		StepS     float64 `json:"step_s"`
	}
	raw, err := os.ReadFile(filepath.Join(dir, "SUMMARY.json"))
	if err != nil {
		return nil, fmt.Errorf("prometheus export: %w", err)
	}
	if err := json.Unmarshal(raw, &sum); err != nil || sum.Namespace == "" || !(sum.End > sum.Start) || !(sum.StepS > 0) {
		return nil, fmt.Errorf("prometheus export summary unusable (%v)", err)
	}
	e := &export{namespace: sum.Namespace, start: sum.Start, end: sum.End, step: sum.StepS, metrics: map[string][]series{}}
	for _, n := range names {
		raw, err := os.ReadFile(filepath.Join(dir, n+".json"))
		if err != nil {
			continue
		}
		var doc struct {
			Status string `json:"status"`
			Data   struct {
				Result []struct {
					Metric map[string]string `json:"metric"`
					Values [][2]any          `json:"values"`
				} `json:"result"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &doc) != nil || doc.Status != "success" {
			continue
		}
		var out []series
		for _, r := range doc.Data.Result {
			s := series{labels: r.Metric}
			for _, p := range r.Values {
				ts, ok1 := p[0].(float64)
				vs, ok2 := p[1].(string)
				if !ok1 || !ok2 {
					continue
				}
				v, err := strconv.ParseFloat(vs, 64)
				if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
					continue
				}
				s.t, s.v = append(s.t, ts), append(s.v, v)
			}
			if len(s.t) > 0 {
				out = append(out, s)
			}
		}
		e.metrics[n] = out
	}

	return e, nil
}

// selector matches series by exact label values ("" values must match an
// absent or empty label).
type selector map[string]string

func (sel selector) match(l map[string]string) bool {
	for k, v := range sel {
		if l[k] != v {
			return false
		}
	}

	return true
}

func (e *export) sel(metric string, sel selector) []series {
	var out []series
	for _, s := range e.metrics[metric] {
		if sel.match(s.labels) {
			out = append(out, s)
		}
	}

	return out
}

// window is a closed interval of unix seconds.
type window struct{ a, b float64 }

func (w window) dur() float64 { return w.b - w.a }

// coverage reports whether the union of the series' samples covers w: at
// least minSamples samples inside it and no gap (edges included) longer
// than maxGap.
func coverage(ss []series, w window, minSamples int, maxGap float64) (bool, string) {
	var ts []float64
	for _, s := range ss {
		for _, t := range s.t {
			if t >= w.a && t <= w.b {
				ts = append(ts, t)
			}
		}
	}
	if len(ts) == 0 {
		return false, "no sample in the window"
	}
	sort.Float64s(ts)
	uniq := ts[:1]
	for _, t := range ts[1:] {
		if t != uniq[len(uniq)-1] {
			uniq = append(uniq, t)
		}
	}
	if len(uniq) < minSamples {
		return false, fmt.Sprintf("%d sample instants < %d", len(uniq), minSamples)
	}
	gap := uniq[0] - w.a
	for i := 1; i < len(uniq); i++ {
		gap = math.Max(gap, uniq[i]-uniq[i-1])
	}
	gap = math.Max(gap, w.b-uniq[len(uniq)-1])
	if gap > maxGap {
		return false, fmt.Sprintf("a %.1f s gap > %.1f s", gap, maxGap)
	}

	return true, ""
}

// increase is a counter's increase over w: last value at or before w.b
// minus last value at or before w.a. A series born inside the window (its
// first sample after w.a) started at 0; a series with an earlier sample is
// never treated as born (a scrape gap at the window start is judged by
// coverage). A decrease between samples in the window is a counter reset: the increase is unknowable (reset=true).
// present is false when the series has no sample at or before w.b.
func increase(s series, w window) (inc float64, present, reset bool) {
	v0, have0 := 0.0, false
	v1, have1 := 0.0, false
	prev, havePrev := 0.0, false
	for i, t := range s.t {
		if t <= w.a {
			v0, have0 = s.v[i], true
		}
		if t <= w.b {
			v1, have1 = s.v[i], true
		}
		if t > w.a && t <= w.b && havePrev && s.v[i] < prev {
			reset = true
		}
		if t <= w.b {
			prev, havePrev = s.v[i], true
		}
	}
	if !have1 {
		return 0, false, false
	}
	if !have0 {
		v0 = 0
	}

	return v1 - v0, true, reset
}

// sumIncrease sums increase over the series; ok is false when none is
// present or any reset.
func sumIncrease(ss []series, w window) (float64, bool, string) {
	total, any := 0.0, false
	for _, s := range ss {
		inc, present, reset := increase(s, w)
		if reset {
			return 0, false, fmt.Sprintf("counter reset in %v", s.labels)
		}
		if present {
			total, any = total+inc, true
		}
	}
	if !any {
		return 0, false, "no series"
	}

	return total, true, ""
}

// non2xxRatio is the share of non-2xx requests among http_requests_total
// series matching sel over w.
func (e *export) non2xxRatio(sel selector, w window) (float64, string) {
	ss := e.sel("http_requests_total", sel)
	all, ok, why := sumIncrease(ss, w)
	if !ok {
		return 0, "http_requests_total: " + why
	}
	if !(all > 0) {
		return 0, "http_requests_total: no request in the window"
	}
	var bad []series
	for _, s := range ss {
		if !strings.HasPrefix(s.labels["status"], "2") {
			bad = append(bad, s)
		}
	}
	nb := 0.0
	if len(bad) > 0 {
		if v, ok, why := sumIncrease(bad, w); ok {
			nb = v
		} else if why != "no series" {
			return 0, "http_requests_total non-2xx: " + why
		}
	}

	return nb / all, ""
}

// rate is the summed counter increase per second over w.
func (e *export) rate(metric string, sel selector, w window) (float64, string) {
	v, ok, why := sumIncrease(e.sel(metric, sel), w)
	if !ok {
		return 0, metric + ": " + why
	}

	return v / w.dur(), ""
}

// quantile is histogram_quantile(q) of the summed bucket increases of the
// *_bucket series matching sel over w (Prometheus' linear interpolation
// within the bucket). A quantile in the +Inf bucket is not a measurement: it
// is refused.
func (e *export) quantile(q float64, metric string, sel selector, w window) (float64, string) {
	byLE := map[float64]float64{}
	for _, s := range e.sel(metric, sel) {
		le, err := strconv.ParseFloat(s.labels["le"], 64)
		switch {
		case s.labels["le"] == "+Inf":
			le = math.Inf(1)
		case err != nil || math.IsNaN(le) || math.IsInf(le, 0):
			return 0, fmt.Sprintf("%s: bucket bound %q is not a finite number (or +Inf)", metric, s.labels["le"])
		}
		inc, present, reset := increase(s, w)
		if reset {
			return 0, metric + ": counter reset"
		}
		if present {
			byLE[le] += inc
		}
	}
	if len(byLE) == 0 {
		return 0, metric + ": no series"
	}
	les := make([]float64, 0, len(byLE))
	for le := range byLE {
		les = append(les, le)
	}
	sort.Float64s(les)
	if !math.IsInf(les[len(les)-1], 1) {
		return 0, metric + ": no +Inf bucket"
	}
	total := byLE[les[len(les)-1]]
	if !(total > 0) {
		return 0, metric + ": no observation in the window"
	}
	rank := q * total
	lower, prevCount := 0.0, 0.0
	for _, le := range les {
		c := byLE[le]
		if c >= rank {
			if math.IsInf(le, 1) {
				return 0, fmt.Sprintf("%s: the %.2f quantile is in the +Inf bucket (not a measurement)", metric, q)
			}
			v := le
			if c != prevCount {
				v = lower + (le-lower)*(rank-prevCount)/(c-prevCount)
			}
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return 0, metric + ": the quantile is not a finite number"
			}

			return v, ""
		}
		lower, prevCount = le, c
	}

	return 0, metric + ": inconsistent buckets"
}

// gaugeMax is the largest sample of the matching series inside w.
func (e *export) gaugeMax(metric string, sel selector, w window) (float64, bool) {
	m, any := math.Inf(-1), false
	for _, s := range e.sel(metric, sel) {
		for i, t := range s.t {
			if t >= w.a && t <= w.b {
				m, any = math.Max(m, s.v[i]), true
			}
		}
	}

	return m, any
}

// gaugeMin is the smallest sample of the matching series inside w.
func (e *export) gaugeMin(metric string, sel selector, w window) (float64, bool) {
	m, any := math.Inf(1), false
	for _, s := range e.sel(metric, sel) {
		for i, t := range s.t {
			if t >= w.a && t <= w.b {
				m, any = math.Min(m, s.v[i]), true
			}
		}
	}

	return m, any
}

// podsOf are the up series of service's Deployment pods: pod names
// <service>-<replicaset hash>-<pod id>, never another service that merely
// shares the prefix.
func (e *export) podsOf(service string) []series {
	// Kubernetes' pod-template-hash and generated pod suffix alphabet.
	re := targetPodRE(service)
	if re == nil {
		return nil
	}
	var out []series
	for _, s := range e.metrics["up"] {
		if re.MatchString(s.labels["pod"]) {
			out = append(out, s)
		}
	}

	return out
}

// podsReporting are the pods of service whose up series has a sample
// inside w.
func (e *export) podsReporting(service string, w window) map[string]bool {
	out := map[string]bool{}
	for _, s := range e.podsOf(service) {
		p := s.labels["pod"]
		for _, t := range s.t {
			if t >= w.a && t <= w.b {
				out[p] = true
				break
			}
		}
	}

	return out
}

// drainBound is the upper bound of the highest finite bucket of the summed
// *_bucket series that received an observation over w (0 when none did).
// An observation beyond the last finite bucket (+Inf above it) has no
// bound, and a reset makes the increase unknowable: both are refused.
func drainBound(ss []series, w window) (float64, string) {
	byLE := map[float64]float64{}
	for _, s := range ss {
		le, err := strconv.ParseFloat(s.labels["le"], 64)
		switch {
		case s.labels["le"] == "+Inf":
			le = math.Inf(1)
		case err != nil || math.IsNaN(le) || math.IsInf(le, 0):
			return 0, fmt.Sprintf("bucket bound %q is not a finite number (or +Inf)", s.labels["le"])
		}
		inc, present, reset := increase(s, w)
		if reset {
			return 0, "counter reset in a duration histogram"
		}
		if present {
			byLE[le] += inc
		}
	}
	if len(byLE) == 0 {
		return 0, "no duration histogram series"
	}
	les := make([]float64, 0, len(byLE))
	for le := range byLE {
		les = append(les, le)
	}
	sort.Float64s(les)
	if !math.IsInf(les[len(les)-1], 1) {
		return 0, "no +Inf bucket"
	}
	total := byLE[les[len(les)-1]]
	if !(total > 0) {
		return 0, ""
	}
	for _, le := range les {
		if byLE[le] >= total {
			if math.IsInf(le, 1) {
				return 0, "an observation lies beyond the last finite bucket (its duration has no bound)"
			}

			return le, ""
		}
	}

	return 0, "inconsistent buckets"
}

// ScrapeTimestampsFile is the export file of the real scrape instants
// (export_prometheus.py, C12): timestamp(up) per scrape target at the export's
// steps. It is not a metric family (SUMMARY.json does not list it).
const ScrapeTimestampsFile = "SCRAPE-TIMESTAMPS.json"

// scrapeSeries is one target's scrape instant at each export step.
type scrapeSeries map[float64]float64

func (s scrapeSeries) at(step float64) (float64, bool) { v, ok := s[step]; return v, ok }

// lastAtOrBefore is the last step at or before t with a scrape instant
// (-Inf when none).
func (s scrapeSeries) lastAtOrBefore(t float64) float64 {
	last := math.Inf(-1)
	for step := range s {
		if step <= t && step > last {
			last = step
		}
	}

	return last
}

// targetKey identifies a series' scrape target (Prometheus' target labels
// on every series it scrapes).
func targetKey(l map[string]string) string {
	return l["job"] + "|" + l["instance"] + "|" + l["pod"]
}

// loadScrapes reads stageDir/prometheus-export/SCRAPE-TIMESTAMPS.json.
func loadScrapes(stageDir string) (map[string]scrapeSeries, error) {
	raw, err := os.ReadFile(filepath.Join(stageDir, "prometheus-export", ScrapeTimestampsFile))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Values [][2]any          `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Status != "success" {
		return nil, fmt.Errorf("%s is not a successful query result (%v)", ScrapeTimestampsFile, err)
	}
	out := map[string]scrapeSeries{}
	for _, r := range doc.Data.Result {
		k := targetKey(r.Metric)
		if _, dup := out[k]; dup || (r.Metric["instance"] == "" && r.Metric["pod"] == "") {
			return nil, fmt.Errorf("%s: target %q is not unique or has no identity", ScrapeTimestampsFile, k)
		}
		s := scrapeSeries{}
		for _, p := range r.Values {
			ts, ok1 := p[0].(float64)
			vs, ok2 := p[1].(string)
			v, err := strconv.ParseFloat(vs, 64)
			if !ok1 || !ok2 || err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, fmt.Errorf("%s: malformed sample in %q", ScrapeTimestampsFile, k)
			}
			s[ts] = v
		}
		out[k] = s
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s has no target", ScrapeTimestampsFile)
	}

	return out, nil
}
