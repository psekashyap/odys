package brainview_test

import (
	"bytes"
	"errors"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// healthyInput is a complete capture of a healthy window: same planes, same
// shapes, ordinary values.
func healthyInput(t *testing.T) brainview.Input {
	t.Helper()
	at := t0.Add(time.Minute)
	req := logBase(at, "request_complete", frontService)
	req["endpoint"], req["status"], req["degraded"] = "/checkout", 200, false
	down := logBase(at, "downstream_call", frontService)
	down["call_slot"], down["outcome"], down["required"] = "c0", "ok", true

	return brainview.Input{
		Window: window,
		Logs:   brainview.LogInput{Capture: completeCapture(), Lines: [][]byte{jsonLine(t, req), jsonLine(t, down)}},
		Metrics: brainview.MetricInput{Capture: completeCapture(), Series: []brainview.RawSeries{
			{Labels: map[string]string{"job": brainview.WorldScrapeJob, "__name__": "downstream_calls_total", "service": frontService, "call_slot": "c0", "outcome": "ok"},
				Samples: []brainview.RawSample{{At: at, Value: "0"}, {At: at.Add(time.Minute), Value: "12"}}},
			{Labels: map[string]string{"job": brainview.WorldScrapeJob, "__name__": "queue_depth", "service": frontService, "queue_slot": "q0"},
				Samples: []brainview.RawSample{{At: at, Value: "0"}}},
		}},
		Traces: brainview.TraceInput{Capture: completeCapture(), Spans: []brainview.RawSpan{
			{TraceID: traceA, SpanID: spanServer, Name: "http POST /checkout", Kind: "SERVER", Start: at, End: at.Add(20 * time.Millisecond),
				Resource: map[string]string{"service.name": frontService}, Attributes: map[string]any{"http.route": "/checkout"}},
			{TraceID: traceA, SpanID: spanCallee, ParentSpanID: spanServer, Name: "http POST /orders", Kind: "SERVER", Start: at, End: at.Add(10 * time.Millisecond),
				Resource: map[string]string{"service.name": depService}},
		}},
		Kubernetes: brainview.KubernetesInput{Capture: completeCapture(), Objects: []brainview.RawKubernetesObject{
			{ObservedAt: at, JSON: []byte(`{"kind":"Pod","metadata":{"name":"svc-front-6d4cf56db6-abcde","labels":{"app.kubernetes.io/name":"svc-front","arena.aiops/owned":"true"}},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"name":"arena-node","ready":true,"restartCount":0,"state":{"running":{}}}]}}`)},
		}},
	}
}

func allComplete(t *testing.T, v brainview.BrainView) {
	t.Helper()
	c := v.Completeness
	for name, pc := range map[string]brainview.PlaneCompleteness{"logs": c.Logs, "metrics": c.Metrics, "traces": c.Traces, "kubernetes": c.Kubernetes} {
		if pc.Status != brainview.PlaneComplete || pc.Covered == nil || !pc.Covered.Start.Equal(window.Start) || !pc.Covered.End.Equal(window.End) {
			t.Errorf("%s completeness = %+v, want COMPLETE over the window", name, pc)
		}
	}
}

func TestCompletenessCompleteHealthyObservation(t *testing.T) {
	v, b := buildAndMarshal(t, healthyInput(t))
	allComplete(t, v)
	// A genuine observed zero is kept as a measurement.
	if !strings.Contains(string(b), `"value":0`) {
		t.Error("observed zero sample was dropped")
	}
}

func TestCompletenessCompleteFaultedObservation(t *testing.T) {
	in, _ := hostileInput(t)
	v, _ := buildAndMarshal(t, in)
	allComplete(t, v)

	// Healthy and faulted views have the identical shape: nothing but the
	// observed values distinguishes them.
	h, _ := buildAndMarshal(t, healthyInput(t))
	if !sameKeySet(t, mustJSON(t, h.Completeness), mustJSON(t, v.Completeness)) {
		t.Error("completeness shape differs between healthy and faulted views")
	}
}

func sameKeySet(t *testing.T, a, b string) bool {
	t.Helper()

	return strings.Count(a, `"status"`) == strings.Count(b, `"status"`) && strings.Count(a, `"covered"`) == strings.Count(b, `"covered"`)
}

type planeCase struct {
	name   string
	mutate func(in *brainview.Input)
	check  func(t *testing.T, v brainview.BrainView)
}

func TestCompletenessMissingAndIncompletePlanes(t *testing.T) {
	cases := []planeCase{
		{"missing logs", func(in *brainview.Input) {
			in.Logs = brainview.LogInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}}
		},
			func(t *testing.T, v brainview.BrainView) {
				wantStatus(t, "logs", v.Completeness.Logs, brainview.PlaneMissing)
				wantStatus(t, "metrics", v.Completeness.Metrics, brainview.PlaneComplete)
				if len(v.Logs) != 0 {
					t.Error("missing logs produced records")
				}
			}},
		{"missing metrics", func(in *brainview.Input) { in.Metrics = brainview.MetricInput{} },
			func(t *testing.T, v brainview.BrainView) {
				wantStatus(t, "metrics", v.Completeness.Metrics, brainview.PlaneMissing)
				wantStatus(t, "logs", v.Completeness.Logs, brainview.PlaneComplete)
			}},
		{"missing traces", func(in *brainview.Input) {
			in.Traces = brainview.TraceInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}}
		},
			func(t *testing.T, v brainview.BrainView) {
				// "No spans" is not "no dependencies": the plane is MISSING.
				wantStatus(t, "traces", v.Completeness.Traces, brainview.PlaneMissing)
			}},
		{"missing kubernetes", func(in *brainview.Input) { in.Kubernetes = brainview.KubernetesInput{} },
			func(t *testing.T, v brainview.BrainView) {
				wantStatus(t, "kubernetes", v.Completeness.Kubernetes, brainview.PlaneMissing)
				if len(v.Kubernetes.Pods) != 0 {
					t.Error("missing kubernetes produced pods")
				}
			}},
		{"multiple incomplete planes", func(in *brainview.Input) {
			in.Logs.Capture = brainview.Capture{Status: brainview.CaptureIncomplete, CoveredFrom: t0.Add(-time.Hour), CoveredTo: t0.Add(4 * time.Minute)}
			in.Metrics.Capture = brainview.Capture{Status: brainview.CaptureIncomplete}
			in.Traces.Capture = brainview.Capture{} // records but no report
			in.Kubernetes = brainview.KubernetesInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}}
		}, func(t *testing.T, v brainview.BrainView) {
			wantStatus(t, "logs", v.Completeness.Logs, brainview.PlaneIncomplete)
			if c := v.Completeness.Logs.Covered; c == nil || !c.Start.Equal(t0) || !c.End.Equal(t0.Add(4*time.Minute)) {
				t.Errorf("logs coverage = %+v, want clipped to [window start, +4m]", c)
			}
			wantStatus(t, "metrics", v.Completeness.Metrics, brainview.PlaneIncomplete)
			if v.Completeness.Metrics.Covered != nil {
				t.Error("unknown coverage reported as known")
			}
			wantStatus(t, "traces", v.Completeness.Traces, brainview.PlaneIncomplete)
			wantStatus(t, "kubernetes", v.Completeness.Kubernetes, brainview.PlaneMissing)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := healthyInput(t)
			tc.mutate(&in)
			v, b := buildAndMarshal(t, in)
			tc.check(t, v)
			if strings.Contains(strings.ToLower(string(b)), "because") || strings.Contains(string(b), "reason\":\"missing") {
				t.Error("completeness carries a reason")
			}
		})
	}
}

func wantStatus(t *testing.T, plane string, pc brainview.PlaneCompleteness, want brainview.PlaneStatus) {
	t.Helper()
	if pc.Status != want {
		t.Errorf("%s status = %s, want %s", plane, pc.Status, want)
	}
}

// A MISSING plane and a COMPLETE plane with no records serialize
// differently: absence of telemetry is never rendered as "healthy".
func TestMissingPlaneIsDistinctFromCompleteQuietPlane(t *testing.T) {
	quiet := healthyInput(t)
	quiet.Logs.Lines = nil
	missing := healthyInput(t)
	missing.Logs = brainview.LogInput{}

	vq, bq := buildAndMarshal(t, quiet)
	vm, bm := buildAndMarshal(t, missing)
	if bytes.Equal(bq, bm) {
		t.Fatal("missing logs and complete-but-quiet logs serialize identically")
	}
	wantStatus(t, "quiet", vq.Completeness.Logs, brainview.PlaneComplete)
	wantStatus(t, "missing", vm.Completeness.Logs, brainview.PlaneMissing)
}

// Missing telemetry is not converted to zero, false, "" or healthy.
func TestMissingValuesAreNotZero(t *testing.T) {
	in := healthyInput(t)
	at := t0.Add(2 * time.Minute)
	sparse := logBase(at, "request_complete", frontService) // no status/degraded/latency
	in.Logs.Lines = [][]byte{jsonLine(t, sparse), []byte(`{"time":"` + at.Format(time.RFC3339Nano) + `","event":"request_complete","service":"svc-front","status":"200","degraded":"false"}`)}
	in.Metrics.Series = []brainview.RawSeries{
		{Labels: map[string]string{"job": brainview.WorldScrapeJob, "__name__": "queue_depth", "service": frontService, "queue_slot": "q0"},
			Samples: []brainview.RawSample{{At: at, Value: "NaN"}, {At: at.Add(time.Minute), Value: ""}, {At: t0.Add(-time.Hour), Value: "5"}}},
		{Labels: map[string]string{"job": brainview.WorldScrapeJob, "__name__": "queue_depth", "service": frontService, "queue_slot": "q1"},
			Samples: []brainview.RawSample{{At: at, Value: "NaN"}, {At: at.Add(time.Minute), Value: "0"}}},
	}
	v, b := buildAndMarshal(t, in)

	for _, r := range v.Logs {
		if r.Status != nil || r.Degraded != nil || r.LatencyMS != nil || r.Attempt != nil {
			t.Errorf("absent/mistyped log field rendered as a value: %+v", r)
		}
	}
	if strings.Contains(string(b), `"status":0`) || strings.Contains(string(b), `"degraded":false`) {
		t.Error("absent log field serialized as zero/false")
	}
	if len(v.Metrics) != 1 || v.Metrics[0].QueueSlot != "q1" || len(v.Metrics[0].Samples) != 1 || v.Metrics[0].Samples[0].Value != 0 {
		t.Fatalf("metrics = %+v; want only the q1 series with its single observed zero", v.Metrics)
	}
}

func TestCompletenessContradictionsAreRejected(t *testing.T) {
	cases := map[string]func(in *brainview.Input){
		"unavailable with records": func(in *brainview.Input) { in.Logs.Capture.Status = brainview.CaptureUnavailable },
		"complete with partial coverage": func(in *brainview.Input) {
			in.Metrics.Capture = brainview.Capture{Status: brainview.CaptureComplete, CoveredFrom: t0, CoveredTo: t0.Add(time.Minute)}
		},
		"incomplete outside window": func(in *brainview.Input) {
			in.Traces.Capture = brainview.Capture{Status: brainview.CaptureIncomplete, CoveredFrom: t0.Add(-2 * time.Hour), CoveredTo: t0.Add(-time.Hour)}
		},
		"unknown status": func(in *brainview.Input) { in.Kubernetes.Capture.Status = "HEALTHY" },
		"empty window":   func(in *brainview.Input) { in.Window.End = in.Window.Start },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			in := healthyInput(t)
			mutate(&in)
			if _, err := brainview.Build(in); !errors.Is(err, brainview.ErrInvalidInput) {
				t.Fatalf("Build error = %v, want ErrInvalidInput", err)
			}
		})
	}
}

// Identical semantic input produces identical bytes, regardless of the order
// records, series, samples, spans or objects arrive in.
func TestBrainViewSerializationIsDeterministic(t *testing.T) {
	in, _ := hostileInput(t)
	_, want := buildAndMarshal(t, in)

	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 50; i++ {
		shuffled, _ := hostileInput(t)
		rng.Shuffle(len(shuffled.Logs.Lines), func(a, b int) {
			shuffled.Logs.Lines[a], shuffled.Logs.Lines[b] = shuffled.Logs.Lines[b], shuffled.Logs.Lines[a]
		})
		rng.Shuffle(len(shuffled.Metrics.Series), func(a, b int) {
			shuffled.Metrics.Series[a], shuffled.Metrics.Series[b] = shuffled.Metrics.Series[b], shuffled.Metrics.Series[a]
		})
		for _, s := range shuffled.Metrics.Series {
			rng.Shuffle(len(s.Samples), func(a, b int) { s.Samples[a], s.Samples[b] = s.Samples[b], s.Samples[a] })
		}
		rng.Shuffle(len(shuffled.Traces.Spans), func(a, b int) {
			shuffled.Traces.Spans[a], shuffled.Traces.Spans[b] = shuffled.Traces.Spans[b], shuffled.Traces.Spans[a]
		})
		rng.Shuffle(len(shuffled.Kubernetes.Objects), func(a, b int) {
			shuffled.Kubernetes.Objects[a], shuffled.Kubernetes.Objects[b] = shuffled.Kubernetes.Objects[b], shuffled.Kubernetes.Objects[a]
		})
		// Same instants in another zone are the same semantic input.
		shuffled.Window = brainview.Window{Start: window.Start.In(time.FixedZone("x", 5*3600)), End: window.End.In(time.FixedZone("y", -3600))}

		_, got := buildAndMarshal(t, shuffled)
		if !bytes.Equal(got, want) {
			t.Fatalf("iteration %d: BrainView bytes depend on input order", i)
		}
	}

	// Marshal re-canonicalizes a view whose slices were reordered by hand.
	v, _ := buildAndMarshal(t, in)
	for i, j := 0, len(v.Logs)-1; i < j; i, j = i+1, j-1 {
		v.Logs[i], v.Logs[j] = v.Logs[j], v.Logs[i]
	}
	for i, j := 0, len(v.Traces)-1; i < j; i, j = i+1, j-1 {
		v.Traces[i], v.Traces[j] = v.Traces[j], v.Traces[i]
	}
	got, err := brainview.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("Marshal output depends on slice order")
	}
}
