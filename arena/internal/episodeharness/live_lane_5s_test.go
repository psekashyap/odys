package episodeharness

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// live5sEnv reads a live BRAIN_5S plane: real 5 s samples from the pre-roll
// to the window end (never past it), or a status for chosen calls.
type live5sEnv struct {
	liveEnv
	status map[int]brainview.Plane5sStatus
	n      int
}

func (e *live5sEnv) LiveObservationBrain5s(ctx context.Context, w brainview.Window) (brainview.Input, LiveBrainPlane, error) {
	in, err := e.LiveObservation(ctx, w)
	if err != nil {
		return in, LiveBrainPlane{}, err
	}
	e.n++
	if st := e.status[e.n]; st != "" {
		return in, LiveBrainPlane{Enabled: true, Status: st}, nil
	}
	from := w.Start.Add(-15 * time.Second)
	calls := brainview.RawSeries{Labels: map[string]string{"__name__": "downstream_calls_total", "service": "svc-front",
		"call_slot": "r0", "outcome": "ok"}}
	for i := 0; !from.Add(time.Duration(i) * 5 * time.Second).After(w.End); i++ {
		calls.Samples = append(calls.Samples, brainview.RawSample{At: from.Add(time.Duration(i) * 5 * time.Second), Value: strconv.Itoa(3 * i)})
	}

	return in, LiveBrainPlane{Enabled: true, From: from,
		Metrics: brainview.MetricInput{Capture: brainview.Capture{Status: brainview.CaptureComplete}, Series: []brainview.RawSeries{calls}}}, nil
}

type mem5sSink struct {
	memSink
	views5s  [][]byte
	status5s []brainview.Plane5sStatus
}

func (s *mem5sSink) WriteLiveViews(seq int, w brainview.Window, v, v5 []byte, st brainview.Plane5sStatus) error {
	if err := s.WriteLiveView(seq, w, v); err != nil {
		return err
	}
	s.views5s, s.status5s = append(s.views5s, v5), append(s.status5s, st)

	return nil
}

// With the Brain plane on, every live window also gets a BRAIN_5S view on the
// same fixed schedule: genuine 5 s samples, bounded by the window's own end
// (its data cutoff), with metrics_from = the pre-roll start; a window whose
// Brain plane could not be read keeps its Factory-step view and names why.
func TestLiveLaneWritesBrain5sViewsOrTheirAbsence(t *testing.T) {
	t0 := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	env := &live5sEnv{status: map[int]brainview.Plane5sStatus{2: brainview.Plane5sThinMismatch}}
	sink := &mem5sSink{}
	r := &Runner{Env: env, Clock: &instantClock{now: t0}, Live: LiveLane{Sink: sink, Cadence: 30 * time.Second}}
	finish, _ := r.startLiveLane(context.Background(), t0, t0.Add(90*time.Second))
	res := finish()
	if res.Written != 3 || res.Skipped != 0 || res.Brain5s != 2 || len(sink.views5s) != 3 {
		t.Fatalf("result %+v, %d 5 s entries", res, len(sink.views5s))
	}
	if sink.views5s[1] != nil || sink.status5s[1] != brainview.Plane5sThinMismatch {
		t.Fatalf("window 2: view %v status %q", sink.views5s[1] != nil, sink.status5s[1])
	}
	for _, i := range []int{0, 2} {
		v, err := brainview.DecodeBrain5s(sink.views5s[i])
		if err != nil || sink.status5s[i] != "" {
			t.Fatalf("window %d: %v %q", i+1, err, sink.status5s[i])
		}
		end := t0.Add(time.Duration(i+1) * 30 * time.Second)
		if !v.Window.Start.Equal(t0) || !v.Window.End.Equal(end) || v.Window.MetricsFrom == nil || !v.Window.MetricsFrom.Equal(t0.Add(-15*time.Second)) {
			t.Fatalf("window %d: %+v", i+1, v.Window)
		}
		again, _ := brainview.MarshalBrain5s(v)
		if string(again) != string(sink.views5s[i]) {
			t.Fatalf("window %d: the 5 s view is not canonical", i+1)
		}
	}
}

// Off (the plane not Enabled) the lane is exactly the Factory-step lane: the
// sink is asked for WriteLiveView only, never for a 5 s entry.
func TestLiveLaneWithoutTheBrainPlaneWritesOnlyFactoryViews(t *testing.T) {
	t0 := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	sink := &mem5sSink{}
	r := &Runner{Env: &offEnv{}, Clock: &instantClock{now: t0}, Live: LiveLane{Sink: sink, Cadence: 30 * time.Second}}
	finish, _ := r.startLiveLane(context.Background(), t0, t0.Add(time.Minute))
	if res := finish(); res.Written != 2 || res.Brain5s != 0 || len(sink.views5s) != 0 || len(sink.windows) != 2 {
		t.Fatalf("result %+v, 5 s entries %d", res, len(sink.views5s))
	}
	// a failed read of both planes skips the window, as before
	bad := &live5sEnv{liveEnv: liveEnv{fail: map[int]bool{1: true}}}
	r = &Runner{Env: bad, Clock: &instantClock{now: t0}, Live: LiveLane{Sink: &mem5sSink{}, Cadence: 30 * time.Second}}
	finish, _ = r.startLiveLane(context.Background(), t0, t0.Add(time.Minute))
	if res := finish(); res.Written != 1 || res.Skipped != 1 {
		t.Fatalf("result %+v", res)
	}
}

type offEnv struct{ liveEnv }

func (e *offEnv) LiveObservationBrain5s(ctx context.Context, w brainview.Window) (brainview.Input, LiveBrainPlane, error) {
	in, err := e.LiveObservation(ctx, w)

	return in, LiveBrainPlane{}, err
}
