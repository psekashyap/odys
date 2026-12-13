package factory

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"
)

var (
	tcStart = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	tcEnd   = tcStart.Add(10 * time.Minute)
	tcStep  = 15 * time.Second
)

func expect(signal string, kind SignalKind) SignalExpectation {
	return SignalExpectation{Signal: signal, Kind: kind, Applicable: true, WindowStart: tcStart, WindowEnd: tcEnd, Step: tcStep}
}

func samples(values ...float64) []Sample {
	out := make([]Sample, len(values))
	for i, v := range values {
		out[i] = Sample{At: tcStart.Add(time.Duration(i) * tcStep), Value: v}
	}

	return out
}

func full(value float64) []Sample {
	n := int(tcEnd.Sub(tcStart)/tcStep) + 1
	vs := make([]float64, n)
	for i := range vs {
		vs[i] = value
	}

	return samples(vs...)
}

func signal(t *testing.T, r TelemetryCompletenessReport, name string) SignalCompleteness {
	t.Helper()
	for _, s := range r.Signals {
		if s.Signal == name {
			return s
		}
	}
	t.Fatalf("no signal %s", name)

	return SignalCompleteness{}
}

// The five states are distinct, and none of them is a blind zero.
func TestTelemetryCompletenessStatesAreNeverCollapsed(t *testing.T) {
	queueNA := expect("queue_depth", SignalGauge)
	queueNA.Applicable = false
	queueNA.NotApplicableReason = "world has no asynchronous queues"

	report, err := BuildTelemetryCompleteness(
		[]SignalExpectation{
			expect("errors_total", SignalCounter),
			expect("requests_total", SignalCounter),
			expect("db_wait_seconds", SignalGauge),
			expect("cache_hits_total", SignalCounter),
			queueNA,
		},
		map[string]SignalCollection{
			"errors_total":     {Samples: full(0)},
			"requests_total":   {Samples: full(7)},
			"cache_hits_total": {Failed: true, FailureClass: "PROMETHEUS_TIMEOUT"},
			// db_wait_seconds: expected, nothing collected.
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]SignalState{
		"errors_total":     SignalObservedZero,
		"requests_total":   SignalObservedValue,
		"db_wait_seconds":  SignalMissing,
		"cache_hits_total": SignalCollectionFailed,
		"queue_depth":      SignalNotApplicable,
	}
	for name, state := range want {
		if got := signal(t, report, name).State; got != state {
			t.Fatalf("%s: state %s want %s", name, got, state)
		}
	}

	zero := signal(t, report, "errors_total")
	missing := signal(t, report, "db_wait_seconds")
	na := signal(t, report, "queue_depth")
	failed := signal(t, report, "cache_hits_total")
	if zero.SampleCount == 0 || *zero.CoveragePct != 100 {
		t.Fatalf("observed zero lost its samples: %+v", zero)
	}
	if missing.SampleCount != 0 || *missing.CoveragePct != 0 || missing.ObservedWindow != nil || *missing.MaxGapSeconds != 600 {
		t.Fatalf("missing signal: %+v", missing)
	}
	if na.CoveragePct != nil || na.ExpectedSampleCount != 0 || na.MaxGapSeconds != nil || na.Reason == "" {
		t.Fatalf("not-applicable signal carries collection metadata: %+v", na)
	}
	if failed.Reason != "PROMETHEUS_TIMEOUT" {
		t.Fatalf("collection failure lost its class: %+v", failed)
	}

	// Serialized, the states stay apart and unknown metrics are null.
	raw, _ := json.Marshal(report)
	var back TelemetryCompletenessReport
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if err := back.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, state := range want {
		if got := signal(t, back, name).State; got != state {
			t.Fatalf("round trip %s: %s want %s", name, got, state)
		}
	}
	sum := report.Summary()
	if sum.ObservedZero != 1 || sum.ObservedValue != 1 || sum.Missing != 1 || sum.NotApplicable != 1 || sum.CollectionFailed != 1 {
		t.Fatalf("summary %+v", sum)
	}
	if sum.MinCoveragePct == nil || *sum.MinCoveragePct != 0 {
		t.Fatalf("min coverage %v", sum.MinCoveragePct)
	}
}

func TestPartialSamplesNeverTurnFailedCollectionIntoObservation(t *testing.T) {
	s, err := ClassifySignal(expect("requests_total", SignalCounter), SignalCollection{
		Failed: true, FailureClass: "CHUNK_READ_FAILED", Samples: samples(1, 2, 3),
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if s.State != SignalCollectionFailed || s.SampleCount != 3 {
		t.Fatalf("partial failed collection: %+v", s)
	}
}

func TestCompletenessMetadata(t *testing.T) {
	lag := 7 * time.Second
	in := samples(1, 2, 3, 1, 2) // a counter reset after the third sample
	in = append(in, Sample{At: tcStart.Add(2 * time.Minute), Value: 4})
	in = append(in, Sample{At: tcStart.Add(time.Minute), Value: math.NaN()}, Sample{At: tcEnd.Add(time.Hour), Value: 1})
	s, err := ClassifySignal(expect("requests_total", SignalCounter), SignalCollection{Samples: in, IngestionLag: &lag}, true)
	if err != nil {
		t.Fatal(err)
	}
	if s.State != SignalObservedValue || s.SampleCount != 6 || s.ExpectedSampleCount != 41 || s.InvalidSampleCount != 2 {
		t.Fatalf("counts: %+v", s)
	}
	if math.Abs(*s.CoveragePct-100*6.0/41) > 1e-9 {
		t.Fatalf("coverage %v", *s.CoveragePct)
	}
	// Gaps: 60 s (4th sample at 60 s -> 120 s) and 480 s to window end.
	if *s.MaxGapSeconds != 480 {
		t.Fatalf("max gap %v", *s.MaxGapSeconds)
	}
	if s.CounterResetCount == nil || *s.CounterResetCount != 1 {
		t.Fatalf("counter resets %v", s.CounterResetCount)
	}
	if s.IngestionLagSeconds == nil || *s.IngestionLagSeconds != 7 {
		t.Fatalf("ingestion lag %v", s.IngestionLagSeconds)
	}
	if s.ObservedWindow == nil || !s.ObservedWindow.Start.Equal(tcStart) || !s.ObservedWindow.End.Equal(tcStart.Add(2*time.Minute)) {
		t.Fatalf("observed window %+v", s.ObservedWindow)
	}

	// Unmeasured lag stays unknown, and a gauge has no reset count.
	g, err := ClassifySignal(expect("db_wait_seconds", SignalGauge), SignalCollection{Samples: full(0.2)}, true)
	if err != nil {
		t.Fatal(err)
	}
	if g.IngestionLagSeconds != nil || g.CounterResetCount != nil {
		t.Fatalf("unknown metadata was filled: %+v", g)
	}

	// Only invalid samples (NaN) are missing, never zero.
	nan, err := ClassifySignal(expect("db_wait_seconds", SignalGauge), SignalCollection{Samples: []Sample{{At: tcStart, Value: math.NaN()}}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if nan.State != SignalMissing {
		t.Fatalf("NaN-only signal classified %s", nan.State)
	}
}

func TestCompletenessRefusesContradictions(t *testing.T) {
	na := expect("queue_depth", SignalGauge)
	na.Applicable = false
	na.NotApplicableReason = "no queues"
	if _, err := ClassifySignal(na, SignalCollection{Samples: samples(0)}, true); !errors.Is(err, ErrInvalidTelemetryCompleteness) {
		t.Fatalf("not-applicable signal with samples accepted: %v", err)
	}
	na.NotApplicableReason = ""
	if _, err := ClassifySignal(na, SignalCollection{}, false); !errors.Is(err, ErrInvalidTelemetryCompleteness) {
		t.Fatalf("not-applicable without reason accepted: %v", err)
	}
	if _, err := ClassifySignal(expect("x", SignalGauge), SignalCollection{Failed: true}, true); !errors.Is(err, ErrInvalidTelemetryCompleteness) {
		t.Fatalf("failure without class accepted: %v", err)
	}
	if _, err := BuildTelemetryCompleteness(
		[]SignalExpectation{expect("a", SignalGauge)},
		map[string]SignalCollection{"a": {}, "undeclared": {Samples: samples(1)}},
	); !errors.Is(err, ErrInvalidTelemetryCompleteness) {
		t.Fatalf("undeclared signal accepted: %v", err)
	}

	report, err := BuildTelemetryCompleteness(
		[]SignalExpectation{expect("a", SignalGauge), expect("b", SignalGauge)},
		map[string]SignalCollection{"a": {Samples: full(0)}},
	)
	if err != nil {
		t.Fatal(err)
	}
	// Tampered records that collapse states are refused.
	for name, mutate := range map[string]func(*SignalCompleteness){
		"zero without samples": func(s *SignalCompleteness) { s.SampleCount = 0 },
		"missing as zero":      func(s *SignalCompleteness) { s.State = SignalObservedZero },
		"unknown state":        func(s *SignalCompleteness) { s.State = "ZERO_FILLED" },
	} {
		cp := report
		cp.Signals = append([]SignalCompleteness(nil), report.Signals...)
		idx := 0
		if name == "missing as zero" {
			idx = 1
		}
		mutate(&cp.Signals[idx])
		if err := cp.Validate(); !errors.Is(err, ErrInvalidTelemetryCompleteness) {
			t.Errorf("%s: validated: %v", name, err)
		}
	}
}
