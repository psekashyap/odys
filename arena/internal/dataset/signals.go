package dataset

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// RequiredSignal names one Brain-visible metric family a catalogue scenario
// needs to be a useful dataset, optionally narrowed to one service and local
// slot. It is label-side configuration: the BrainView never names it.
type RequiredSignal struct {
	Name    string
	Service string
	Slot    string
}

// knownCompanions maps a metric family to the family that says whether its
// value is a real measurement.
var knownCompanions = map[string]string{
	"queue_depth": "queue_depth_known",
}

// histogramComponents are the series a projected histogram family is carried
// as; a required histogram needs every one of them (F1-09).
var histogramComponents = []string{"_bucket", "_count", "_sum"}

// MinKnownFraction is how much of a required signal's samples its
// known-state companion must report known at the same instant.
const MinKnownFraction = 0.9

// PlanePolicy is how admission reads the archived BrainView: the scenario's
// required planes and the runtime telemetry policy's own bounds.
//
//   - Continuous planes (metrics, logs, traces) must be COMPLETE.
//   - The Kubernetes plane is a snapshot plane: it is never a continuous
//     COMPLETE capture, and is admitted by exactly the snapshot rule the
//     runtime policy applies (SnapshotMaxAge), nothing looser (F1-08).
//   - A required signal must cover the evidence window: its samples may
//     never leave a gap longer than SignalMaxGap, from window start to
//     window end, which is the runtime policy's edge tolerance (F1-04).
type PlanePolicy struct {
	// Required uses the BrainView plane names (metrics, logs, traces,
	// kubernetes).
	Required       []string
	SnapshotMaxAge time.Duration
	SignalMaxGap   time.Duration
}

// BrainViewFacts is what the admission decision reads from one archived
// BrainView.
type BrainViewFacts struct {
	Valid          bool
	PlanesComplete bool
	Signals        []SignalFacts
}

// InspectBrainView parses the archived BrainView bytes, validates them and
// derives the plane-adequacy and required-signal facts.
func InspectBrainView(raw []byte, policy PlanePolicy, required []RequiredSignal) BrainViewFacts {
	v, err := decodeBrainView(raw)
	if err != nil {
		return BrainViewFacts{Signals: missingSignals(required)}
	}
	out := BrainViewFacts{Valid: true, PlanesComplete: true}
	status := map[string]brainview.PlaneStatus{
		"logs":    v.Completeness.Logs.Status,
		"metrics": v.Completeness.Metrics.Status,
		"traces":  v.Completeness.Traces.Status,
	}
	for _, p := range policy.Required {
		if p == "kubernetes" {
			if v.KubernetesSnapshotAdequate(policy.SnapshotMaxAge) != nil {
				out.PlanesComplete = false
			}

			continue
		}
		if status[p] != brainview.PlaneComplete {
			out.PlanesComplete = false
		}
	}
	for _, r := range required {
		out.Signals = append(out.Signals, signalFacts(v.Metrics, r, v.Window, policy.SignalMaxGap))
	}

	return out
}

func missingSignals(required []RequiredSignal) []SignalFacts {
	out := make([]SignalFacts, 0, len(required))
	for _, r := range required {
		out = append(out, SignalFacts{Name: r.Name})
	}

	return out
}

func matches(s brainview.MetricSeries, name string, r RequiredSignal) bool {
	if s.Name != name || (r.Service != "" && s.Service != r.Service) {
		return false
	}
	if r.Slot == "" {
		return true
	}

	return s.QueueSlot == r.Slot || s.DatastoreSlot == r.Slot || s.CallSlot == r.Slot
}

// covers reports whether sample instants cover the window: none of the gaps
// from window start, between samples and to window end exceeds maxGap. A
// bounded number of missed scrapes is tolerated; a sparse, isolated or
// edge-only series is not.
func covers(instants []time.Time, w brainview.Window, maxGap time.Duration) bool {
	if len(instants) == 0 || maxGap <= 0 {
		return false
	}
	sort.Slice(instants, func(i, j int) bool { return instants[i].Before(instants[j]) })
	prev := w.Start
	for _, at := range instants {
		if at.Sub(prev) > maxGap {
			return false
		}
		prev = at
	}

	return w.End.Sub(prev) <= maxGap
}

// instantsOf are the sample instants of every series named name that
// matches the requirement's scope.
func instantsOf(series []brainview.MetricSeries, name string, r RequiredSignal) []time.Time {
	var out []time.Time
	for _, s := range series {
		if matches(s, name, r) {
			for _, smp := range s.Samples {
				out = append(out, smp.At)
			}
		}
	}

	return out
}

// sampleKey identifies one sample of one scoped series at one instant, so a
// known-state sample aligns with exactly the value it qualifies.
func sampleKey(s brainview.MetricSeries, at time.Time) string {
	return s.Service + "|" + s.QueueSlot + "|" + s.DatastoreSlot + "|" + s.CallSlot + "|" + at.UTC().Format(time.RFC3339Nano)
}

func signalFacts(series []brainview.MetricSeries, r RequiredSignal, w brainview.Window, maxGap time.Duration) SignalFacts {
	f := SignalFacts{Name: r.Name}
	// A histogram family is satisfied only by its own projected component
	// series, in scope, each covering the window (F1-09).
	if brainview.HistogramFamily(r.Name) {
		f.Present = true
		for _, suffix := range histogramComponents {
			if !covers(instantsOf(series, r.Name+suffix, r), w, maxGap) {
				f.Present = false
			}
		}
		f.Known = f.Present

		return f
	}
	f.Present = covers(instantsOf(series, r.Name, r), w, maxGap)
	companion, ok := knownCompanions[r.Name]
	if !ok {
		f.Known = f.Present

		return f
	}
	// Known-state must be aligned with the signal (a known sample of the
	// same scoped series at the same instant) and must itself cover the
	// window; unrelated series never count (F1-04).
	known := map[string]bool{}
	var knownAt []time.Time
	for _, s := range series {
		if !matches(s, companion, r) {
			continue
		}
		for _, smp := range s.Samples {
			if smp.Value == 1 {
				known[sampleKey(s, smp.At)] = true
				knownAt = append(knownAt, smp.At)
			}
		}
	}
	var aligned, total int
	for _, s := range series {
		if !matches(s, r.Name, r) {
			continue
		}
		for _, smp := range s.Samples {
			total++
			if known[sampleKey(s, smp.At)] {
				aligned++
			}
		}
	}
	f.Known = f.Present && total > 0 && float64(aligned) >= MinKnownFraction*float64(total) && covers(knownAt, w, maxGap)

	return f
}

// decodeBrainView strictly decodes an archived BrainView: an unknown field
// fails the decode, and the view must pass the package's own Validate.
func decodeBrainView(raw []byte) (brainview.BrainView, error) {
	var v brainview.BrainView
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return brainview.BrainView{}, err
	}

	return v, v.Validate()
}

// forbiddenKeyFragments are key-name fragments no feature artifact may carry:
// scenario/fault/actuator identity, expectations, ground truth, onset,
// trainability, labels and severity. The BrainView's strict decode already
// rejects any key outside its schema; this parse-level scan is the
// independent second check an adversarial review asks for.
var forbiddenKeyFragments = []string{
	"scenario", "fault", "actuator", "expected", "truth", "onset", "inject",
	"trainable", "ground_truth", "anomaly", "severity", "catalogue", "recovery", "target",
	"provider_ref", "uid",
}

// ForbiddenKeys parses raw JSON and returns every object key, at any depth,
// whose lower-cased name contains a forbidden fragment, as a JSON path.
func ForbiddenKeys(raw []byte) ([]string, error) {
	var doc any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	var out []string
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch t := v.(type) {
		case map[string]any:
			for k, child := range t {
				lk := strings.ToLower(k)
				for _, f := range forbiddenKeyFragments {
					if strings.Contains(lk, f) {
						out = append(out, path+"."+k)

						break
					}
				}
				walk(path+"."+k, child)
			}
		case []any:
			for _, child := range t {
				walk(path+"[]", child)
			}
		}
	}
	walk("$", doc)
	sort.Strings(out)

	return dedupe(out), nil
}

func dedupe(xs []string) []string {
	out := xs[:0]
	for i, x := range xs {
		if i == 0 || x != xs[i-1] {
			out = append(out, x)
		}
	}

	return out
}
