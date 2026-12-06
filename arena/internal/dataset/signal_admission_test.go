package dataset

import (
	"fmt"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// f1Window is a live-length (12 minute) evidence window.
var f1Window = brainview.Window{Start: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)}

func init() { f1Window.End = f1Window.Start.Add(12 * time.Minute) }

// f1Policy is the Gate-B runtime telemetry policy as admission reads it.
var f1Policy = PlanePolicy{
	Required:       []string{"kubernetes", "logs", "metrics", "traces"},
	SnapshotMaxAge: 2 * time.Minute,
	SignalMaxGap:   time.Minute,
}

// series is one raw Prometheus series sampled at the given offsets.
func series(labels map[string]string, value func(i int) string, offsets ...time.Duration) brainview.RawSeries {
	s := brainview.RawSeries{Labels: labels}
	for i, off := range offsets {
		s.Samples = append(s.Samples, brainview.RawSample{At: f1Window.Start.Add(off), Value: value(i)})
	}

	return s
}

func every(step time.Duration) []time.Duration {
	var out []time.Duration
	for off := time.Second; off < 12*time.Minute; off += step {
		out = append(out, off)
	}

	return out
}

func constant(v string) func(int) string { return func(int) string { return v } }

// f1View builds and encodes a validated BrainView over f1Window: complete
// continuous planes, the given metric series, and the Kubernetes plane as
// the live collector reports it (one snapshot, INCOMPLETE [read, end]).
func f1View(t *testing.T, metrics []brainview.RawSeries, snapshotAge time.Duration) []byte {
	t.Helper()
	w := f1Window
	in := brainview.Input{
		Window:  w,
		Metrics: brainview.MetricInput{Capture: brainview.Capture{Status: brainview.CaptureComplete}, Series: metrics},
		Logs:    brainview.LogInput{Capture: brainview.Capture{Status: brainview.CaptureComplete}},
		Traces:  brainview.TraceInput{Capture: brainview.Capture{Status: brainview.CaptureComplete}},
	}
	for i, off := range every(15 * time.Second) {
		at := w.Start.Add(off)
		in.Logs.Lines = append(in.Logs.Lines, []byte(fmt.Sprintf(
			`{"event":"request_complete","service":"svc-001","time":%q,"endpoint":"/e0","status":200}`, at.Format(time.RFC3339Nano))))
		in.Traces.Spans = append(in.Traces.Spans, brainview.RawSpan{
			TraceID: fmt.Sprintf("%032x", i+1), SpanID: fmt.Sprintf("%016x", i+1), Name: "http GET /e0", Kind: "SPAN_KIND_SERVER",
			Start: at, End: at.Add(time.Millisecond), StatusCode: "STATUS_CODE_OK", Resource: map[string]string{"service.name": "svc-001"},
		})
	}
	if snapshotAge >= 0 {
		snap := w.End.Add(-snapshotAge)
		labels := `"labels":{"app.kubernetes.io/name":"svc-001","arena.aiops/owned":"true"}`
		in.Kubernetes = brainview.KubernetesInput{
			Capture: brainview.Capture{Status: brainview.CaptureIncomplete, CoveredFrom: snap, CoveredTo: w.End},
			Objects: []brainview.RawKubernetesObject{
				{ObservedAt: snap, JSON: []byte(`{"kind":"Pod","metadata":{"name":"svc-001-a",` + labels + `},"status":{"phase":"Running"}}`)},
				{ObservedAt: snap, JSON: []byte(`{"kind":"Deployment","metadata":{"name":"svc-001",` + labels + `},"status":{"readyReplicas":1}}`)},
			},
		}
		if snapshotAge == 0 {
			in.Kubernetes.Capture.CoveredFrom = w.Start
		}
	} else {
		in.Kubernetes = brainview.KubernetesInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}}
	}
	view, err := brainview.Build(in)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	raw, err := brainview.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

// http covers the whole window: an unrelated signal at the window edges.
func httpSeries() brainview.RawSeries {
	return series(map[string]string{"__name__": "http_requests_total", "service": "svc-001", "endpoint": "/e0", "status": "200"},
		func(i int) string { return fmt.Sprint(i * 10) }, every(15*time.Second)...)
}

func queue(name string, value func(int) string, offsets ...time.Duration) brainview.RawSeries {
	return series(map[string]string{"__name__": name, "service": "svc-007", "queue_slot": "q0"}, value, offsets...)
}

// F1-04: required-signal validity is temporal coverage of the evidence
// window, not the existence of a sample. One isolated queue sample in a
// 12-minute window, even with its known-state companion and unrelated
// metrics covering both window edges, is not the signal.
func TestF104SparseRequiredSignalIsNotAdmitted(t *testing.T) {
	req := []RequiredSignal{{Name: "queue_depth", Service: "svc-007", Slot: "q0"}}
	mid := 6 * time.Minute
	cases := map[string]struct {
		metrics        []brainview.RawSeries
		present, known bool
	}{
		"one isolated sample, edges covered by unrelated metrics": {
			metrics: []brainview.RawSeries{httpSeries(), queue("queue_depth", constant("3"), mid), queue("queue_depth_known", constant("1"), mid)},
		},
		"edge samples only": {
			metrics: []brainview.RawSeries{queue("queue_depth", constant("3"), time.Second, 12*time.Minute-time.Second),
				queue("queue_depth_known", constant("1"), time.Second, 12*time.Minute-time.Second)},
		},
		"sampled series, known-state reported once": {
			metrics: []brainview.RawSeries{queue("queue_depth", constant("3"), every(15*time.Second)...), queue("queue_depth_known", constant("1"), mid)},
			present: true,
		},
		"sampled series, known-state mostly unknown": {
			metrics: []brainview.RawSeries{queue("queue_depth", constant("0"), every(15*time.Second)...),
				queue("queue_depth_known", func(i int) string { return map[bool]string{true: "1", false: "0"}[i%3 == 0] }, every(15*time.Second)...)},
			present: true,
		},
		"sampled series with known-state coverage": {
			metrics: []brainview.RawSeries{queue("queue_depth", constant("3"), every(15*time.Second)...), queue("queue_depth_known", constant("1"), every(15*time.Second)...)},
			present: true, known: true,
		},
		"bounded missed scrapes are tolerated": {
			metrics: []brainview.RawSeries{
				queue("queue_depth", constant("3"), append(every(15 * time.Second)[:10], every(15 * time.Second)[13:]...)...),
				queue("queue_depth_known", constant("1"), append(every(15 * time.Second)[:10], every(15 * time.Second)[13:]...)...),
			},
			present: true, known: true,
		},
	}
	for name, tc := range cases {
		f := InspectBrainView(f1View(t, tc.metrics, 30*time.Second), f1Policy, req)
		if !f.Valid || len(f.Signals) != 1 || f.Signals[0].Present != tc.present || f.Signals[0].Known != tc.known {
			t.Fatalf("SPARSE_REQUIRED_SIGNAL_ADMITTED: %s: %+v", name, f)
		}
		d := Decide(trainableEvidence(f))
		if admitted := d.Disposition == Trainable; admitted != (tc.present && tc.known) {
			t.Fatalf("%s: decision %+v", name, d)
		}
	}
}

// trainableEvidence is otherwise-TRAINABLE healthy evidence carrying the
// inspected BrainView facts.
func trainableEvidence(f BrainViewFacts) Evidence {
	return Evidence{
		Healthy: true, EpisodeState: StateArchived, Validity: ValidityValid,
		BaselineObservedRPS: 10, EffectiveRPS: 10,
		ObservationStart: f1Window.Start.UnixNano(), ObservationEnd: f1Window.End.UnixNano(),
		ArchiveFinalized: true, ArchiveReadable: true, BrainViewValid: f.Valid,
		RequiredPlanesComplete: f.PlanesComplete, TruthPresent: true, RequiredSignals: f.Signals,
		CleanupState: CleanupStateComplete,
	}
}

// F1-08: dataset admission applies the runtime policy's snapshot rule to
// the Kubernetes plane. A live in-window snapshot (INCOMPLETE by nature)
// with pods and deployments, read no more than SnapshotMaxAge before the
// window closed, is admissible; a stale, missing or pods-only snapshot is
// not, and no continuous plane gets the same exception.
func TestF108KubernetesSnapshotIsAdmittedBySnapshotSemantics(t *testing.T) {
	metrics := []brainview.RawSeries{httpSeries()}
	valid := InspectBrainView(f1View(t, metrics, 30*time.Second), f1Policy, nil)
	if !valid.Valid || !valid.PlanesComplete {
		t.Fatalf("VALID_KUBERNETES_SNAPSHOT_ADMISSIBLE: a valid live snapshot was refused: %+v", valid)
	}
	if d := Decide(trainableEvidence(valid)); d.Disposition != Trainable {
		t.Fatalf("VALID_KUBERNETES_SNAPSHOT_ADMISSIBLE: %+v", d)
	}
	for name, age := range map[string]time.Duration{"stale snapshot": 5 * time.Minute, "no snapshot": -1} {
		if f := InspectBrainView(f1View(t, metrics, age), f1Policy, nil); f.PlanesComplete {
			t.Fatalf("%s admitted: %+v", name, f)
		}
	}
	// A pods-only snapshot.
	raw := f1View(t, metrics, 30*time.Second)
	v, err := decodeBrainView(raw)
	if err != nil {
		t.Fatal(err)
	}
	v.Kubernetes.Deployments = nil
	podsOnly, _ := brainview.Marshal(v)
	if f := InspectBrainView(podsOnly, f1Policy, nil); f.PlanesComplete {
		t.Fatal("a pods-only snapshot was admitted")
	}
	// The exception is the snapshot plane's alone: an INCOMPLETE trace
	// plane is still refused.
	v, _ = decodeBrainView(raw)
	v.Completeness.Traces = brainview.PlaneCompleteness{Status: brainview.PlaneIncomplete}
	incomplete, _ := brainview.Marshal(v)
	if f := InspectBrainView(incomplete, f1Policy, nil); f.PlanesComplete {
		t.Fatal("an INCOMPLETE continuous plane was admitted")
	}
}

func datastore(name, service, slot string, offsets []time.Duration) brainview.RawSeries {
	labels := map[string]string{"__name__": name, "service": service, "datastore_slot": slot, "kind": "minio", "op": "get"}
	if len(name) > 7 && name[len(name)-7:] == "_bucket" {
		labels["le"] = "0.5"
	}

	return series(labels, func(i int) string { return fmt.Sprint(i) }, offsets...)
}

func histogram(base, service, slot string, components ...string) []brainview.RawSeries {
	var out []brainview.RawSeries
	for _, c := range components {
		out = append(out, datastore(base+c, service, slot, every(15*time.Second)))
	}

	return out
}

// F1-09: a required histogram family is satisfied by its projected
// _bucket/_count/_sum components, scoped to the intended service and slot,
// and by nothing else.
func TestF109MinIOHistogramRequirementResolvesToItsComponents(t *testing.T) {
	req := []RequiredSignal{{Name: "datastore_duration_seconds", Service: "svc-012", Slot: "d0"}}
	all := []string{"_bucket", "_count", "_sum"}
	for name, tc := range map[string]struct {
		metrics []brainview.RawSeries
		want    bool
	}{
		"correct family components":     {histogram("datastore_duration_seconds", "svc-012", "d0", all...), true},
		"wrong service":                 {histogram("datastore_duration_seconds", "svc-011", "d0", all...), false},
		"wrong slot":                    {histogram("datastore_duration_seconds", "svc-012", "d1", all...), false},
		"unrelated similarly named":     {histogram("datastore_object_size_bytes", "svc-012", "d0", all...), false},
		"a component missing":           {histogram("datastore_duration_seconds", "svc-012", "d0", "_bucket", "_count"), false},
		"components present but sparse": {[]brainview.RawSeries{datastore("datastore_duration_seconds_bucket", "svc-012", "d0", []time.Duration{time.Minute}), datastore("datastore_duration_seconds_count", "svc-012", "d0", []time.Duration{time.Minute}), datastore("datastore_duration_seconds_sum", "svc-012", "d0", []time.Duration{time.Minute})}, false},
	} {
		f := InspectBrainView(f1View(t, append(tc.metrics, httpSeries()), 30*time.Second), f1Policy, req)
		if !f.Valid || f.Signals[0].Present != tc.want || f.Signals[0].Known != tc.want {
			t.Fatalf("MINIO_HISTOGRAM_REQUIREMENT_RESOLVES: %s: %+v", name, f)
		}
	}
}
