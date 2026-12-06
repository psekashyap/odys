package liveenv

// DUAL-CADENCE CANDIDATE: only the observation window takes the
// dual-cadence read; the Factory plane Collect returns is the session's
// Factory plane unchanged, and the Brain plane reaches the runner only
// through BrainPlane5s for the same window.

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/liveworld"
)

type dcCall struct {
	phase                    liveworld.EpisodeCapturePhase
	step, brainStep, preroll time.Duration
}

type dcDualSession struct {
	*fakeSession
	calls []dcCall
	brain *liveworld.EpisodeBrainMetrics
}

func (s *dcDualSession) CollectTelemetryDualCadence(ctx context.Context, phase liveworld.EpisodeCapturePhase, start, end time.Time,
	step, brainStep, preroll time.Duration,
) (liveworld.EpisodeMetrics, *liveworld.EpisodeBrainMetrics, liveworld.EpisodeLogs, error) {
	s.calls = append(s.calls, dcCall{phase, step, brainStep, preroll})
	m, l, err := s.fakeSession.CollectTelemetry(ctx, phase, start, end, step)

	return m, s.brain, l, err
}

func dcEnv(t *testing.T, s session, fake *fakeSession, opts Options) *Environment {
	t.Helper()
	opts.Session, opts.Resolver, opts.Clock, opts.Warm, opts.MetricStep = s, stubResolver{}, fastClock{}, time.Millisecond, 15*time.Second
	env, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	capture, err := fake.StartLogCapture(context.Background(), fastClock{}.Now)
	if err != nil {
		t.Fatal(err)
	}
	env.logCapture = capture

	return env
}

func dcBrain() *liveworld.EpisodeBrainMetrics {
	return &liveworld.EpisodeBrainMetrics{
		Step: 5 * time.Second, MetricsFrom: base.Add(-15 * time.Second),
		Series: []liveworld.EpisodeMetricSeries{{
			Labels:  map[string]string{"__name__": "downstream_attempts_total", "service": "svc-001", "call_slot": "c0", "attempt": "retry"},
			Samples: []liveworld.EpisodeMetricSample{{Timestamp: "1", Value: "1"}},
		}},
	}
}

func TestDCObservationWindowTakesTheDualCadenceReadOnly(t *testing.T) {
	legacyFake := healthySession()
	legacy, err := dcEnv(t, legacyFake, legacyFake, Options{}).Collect(context.Background(), window())
	if err != nil {
		t.Fatal(err)
	}

	fake := healthySession()
	dual := &dcDualSession{fakeSession: fake, brain: dcBrain()}
	env := dcEnv(t, dual, fake, Options{BrainMetricStep: BrainMetricStep})
	if _, err := env.collect(context.Background(), liveworld.EpisodeCaptureBaseline, window()); err != nil {
		t.Fatal(err)
	}
	if len(dual.calls) != 0 {
		t.Fatalf("the baseline took the dual-cadence read: %+v", dual.calls)
	}
	if _, _, ok := env.BrainPlane5s(window()); ok {
		t.Fatal("a Brain plane exists before the observation window was read")
	}
	got, err := env.Collect(context.Background(), window())
	if err != nil {
		t.Fatal(err)
	}
	if want := []dcCall{{liveworld.EpisodeCaptureFinal, 15 * time.Second, BrainMetricStep, DefaultBrainMetricPreroll}}; !reflect.DeepEqual(dual.calls, want) {
		t.Fatalf("dual-cadence calls %+v, want %+v", dual.calls, want)
	}
	if !reflect.DeepEqual(got.Metrics, legacy.Metrics) {
		t.Fatal("the Factory metric plane differs from the 72427b7 collection")
	}
	if env.MetricStep() != 15*time.Second || DefaultMetricStep != 15*time.Second {
		t.Fatal("the Factory metric step must stay 15 s")
	}
	plane, from, ok := env.BrainPlane5s(window())
	if !ok || !from.Equal(base.Add(-15*time.Second)) || len(plane.Series) != 1 || plane.Series[0].Labels["attempt"] != "retry" {
		t.Fatalf("brain plane %+v %v %v", plane, from, ok)
	}
	other := window()
	other.End = other.End.Add(time.Second)
	if _, _, ok := env.BrainPlane5s(other); ok {
		t.Fatal("a Brain plane was handed out for another window")
	}
}

func TestDCBrainPlaneDisabledOrAbsentLeavesTheFactoryPlane(t *testing.T) {
	fake := healthySession()
	dual := &dcDualSession{fakeSession: fake, brain: dcBrain()}
	env := dcEnv(t, dual, fake, Options{BrainMetricStep: -1})
	if _, err := env.Collect(context.Background(), window()); err != nil {
		t.Fatal(err)
	}
	if len(dual.calls) != 0 {
		t.Fatal("a disabled Brain plane still took the dual-cadence read")
	}
	if _, _, ok := env.BrainPlane5s(window()); ok {
		t.Fatal("a disabled Brain plane exists")
	}

	fake2 := healthySession()
	none := &dcDualSession{fakeSession: fake2}
	env2 := dcEnv(t, none, fake2, Options{BrainMetricStep: BrainMetricStep, BrainMetricPreroll: time.Hour})
	if _, err := env2.Collect(context.Background(), window()); err != nil {
		t.Fatal(err)
	}
	if none.calls[0].preroll != 15*time.Second {
		t.Fatalf("pre-roll %v not bounded to 15 s", none.calls[0].preroll)
	}
	if _, _, ok := env2.BrainPlane5s(window()); ok {
		t.Fatal("a session that read no Brain plane produced one")
	}
}
