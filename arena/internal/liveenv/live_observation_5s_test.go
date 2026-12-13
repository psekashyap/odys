package liveenv

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

type liveDualSession struct {
	*fakeSession
	calls []dcCall
	brain *liveworld.EpisodeBrainMetrics
	err   error
}

func (s *liveDualSession) LiveMetricsDualCadence(ctx context.Context, start, end time.Time, step, brainStep, preroll time.Duration) (
	liveworld.EpisodeMetrics, *liveworld.EpisodeBrainMetrics, error) {
	s.calls = append(s.calls, dcCall{liveworld.EpisodeCaptureFinal, step, brainStep, preroll})
	if s.err != nil {
		return liveworld.EpisodeMetrics{}, nil, s.err
	}
	m, _, err := s.fakeSession.CollectTelemetry(ctx, liveworld.EpisodeCaptureFinal, start, end, step)

	return m, s.brain, err
}

// odys-live-v1: the live BRAIN_5S plane is read only with the Brain plane on
// (EnableBrainPlane5s), at the Brain step and pre-roll, beside the Factory
// step; off, the live observation is exactly LiveObservation; a failed or
// absent plane is explicit.
func TestLiveObservationBrain5sOnlyWithTheBrainPlaneOn(t *testing.T) {
	w := brainview.Window{Start: base, End: base.Add(60 * time.Second)}
	fake := healthySession()
	dual := &liveDualSession{fakeSession: fake, brain: dcBrain()}
	off := dcEnv(t, dual, fake, Options{})
	if _, p, err := off.LiveObservationBrain5s(context.Background(), w); err != nil || p.Enabled || len(dual.calls) != 0 {
		t.Fatalf("off: plane %+v err %v calls %+v", p, err, dual.calls)
	}

	on := dcEnv(t, dual, fake, Options{})
	on.EnableBrainPlane5s()
	in, p, err := on.LiveObservationBrain5s(context.Background(), w)
	if err != nil || !p.Enabled || p.Status != "" || len(p.Metrics.Series) != 1 || !p.From.Equal(base.Add(-15*time.Second)) {
		t.Fatalf("on: plane %+v err %v", p, err)
	}
	if c := dual.calls[0]; c.step != 15*time.Second || c.brainStep != BrainMetricStep || c.preroll != DefaultBrainMetricPreroll {
		t.Fatalf("read %+v", c)
	}
	if in.Logs.Capture.Status != brainview.CaptureUnavailable || in.Traces.Capture.Status != brainview.CaptureUnavailable {
		t.Fatalf("a live observation claims logs or traces: %+v %+v", in.Logs.Capture, in.Traces.Capture)
	}

	dual.brain = &liveworld.EpisodeBrainMetrics{Status: brainview.Plane5sThinMismatch}
	if _, p, _ := on.LiveObservationBrain5s(context.Background(), w); !p.Enabled || p.Status != brainview.Plane5sThinMismatch || len(p.Metrics.Series) != 0 {
		t.Fatalf("mismatch: %+v", p)
	}
	dual.err = errors.New("prometheus down")
	if in, p, _ := on.LiveObservationBrain5s(context.Background(), w); p.Status != brainview.Plane5sReadFailed || in.Metrics.Capture.Status == brainview.CaptureComplete {
		t.Fatalf("failed: %+v metrics %+v", p, in.Metrics.Capture)
	}

	// a session without the live dual read: NOT_READ, the Factory-step live read stands
	plain := dcEnv(t, fake, fake, Options{})
	plain.EnableBrainPlane5s()
	if _, p, err := plain.LiveObservationBrain5s(context.Background(), w); err != nil || !p.Enabled || p.Status != brainview.Plane5sNotRead {
		t.Fatalf("no dual read: %+v %v", p, err)
	}
}
