package episodeharness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

type instantClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *instantClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *instantClock) SleepUntil(ctx context.Context, t time.Time) error {
	c.mu.Lock()
	if t.After(c.now) {
		c.now = t
	}
	c.mu.Unlock()

	return ctx.Err()
}

type liveEnv struct {
	Environment // only LiveObservation is called
	fail        map[int]bool
	calls       int
}

func (e *liveEnv) LiveObservation(_ context.Context, w brainview.Window) (brainview.Input, error) {
	e.calls++
	if e.fail[e.calls] {
		return brainview.Input{}, errors.New("prometheus unavailable")
	}
	un := brainview.Capture{Status: brainview.CaptureUnavailable}

	return brainview.Input{Window: w, Logs: brainview.LogInput{Capture: un}, Metrics: brainview.MetricInput{Capture: un},
		Traces: brainview.TraceInput{Capture: un}, Kubernetes: brainview.KubernetesInput{Capture: un}}, nil
}

type memSink struct {
	windows []brainview.Window
	views   [][]byte
}

func (s *memSink) WriteLiveView(seq int, w brainview.Window, v []byte) error {
	if seq <= len(s.windows) {
		return errors.New("sequence reused")
	}
	s.windows, s.views = append(s.windows, w), append(s.views, v)

	return nil
}

func TestLiveLaneWritesBrainSafeViewsOnWholeSecondsAndNeverFails(t *testing.T) {
	t0 := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	env := &liveEnv{fail: map[int]bool{2: true}}
	sink := &memSink{}
	r := &Runner{Env: env, Clock: &instantClock{now: t0}, Live: LiveLane{Sink: sink, Cadence: 30 * time.Second}}
	finish, _ := r.startLiveLane(context.Background(), t0, t0.Add(2*time.Minute))
	// finish lets the predeclared schedule complete: the view count is fixed by
	// the window and the cadence alone, never by the faults
	res := finish()
	// 30 s, 60 s, 90 s, 120 s: four reads; the second failed and was skipped, the lane went on
	if env.calls != 4 || res.Written != 3 || res.Skipped != 1 || len(sink.windows) != 3 {
		t.Fatalf("calls %d result %+v windows %d", env.calls, res, len(sink.windows))
	}
	for i, w := range sink.windows {
		if !w.Start.Equal(t0) || w.End.Nanosecond() != 0 || w.End.After(t0.Add(2*time.Minute)) {
			t.Fatalf("window %d: %+v", i, w)
		}
		var v brainview.BrainView
		if err := json.Unmarshal(sink.views[i], &v); err != nil || v.Validate() != nil {
			t.Fatalf("view %d is not a valid brainview: %v", i, err)
		}
		if again, err := brainview.Marshal(v); err != nil || !bytes.Equal(again, sink.views[i]) {
			t.Fatalf("view %d is not canonical: %v", i, err)
		}
		if strings.Contains(string(sink.views[i]), "truth") || strings.Contains(string(sink.views[i]), "fault") {
			t.Fatalf("view %d names truth: %s", i, sink.views[i])
		}
	}
}

func TestLiveLaneIsOffUnlessConfigured(t *testing.T) {
	t0 := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	env := &liveEnv{}
	for _, l := range []LiveLane{{}, {Sink: &memSink{}, Cadence: 5 * time.Second}, {Sink: &memSink{}, Cadence: 15500 * time.Millisecond}} {
		r := &Runner{Env: env, Clock: &instantClock{now: t0}, Live: l}
		finish, stop := r.startLiveLane(context.Background(), t0, t0.Add(time.Hour))
		if res := finish(); res != (LiveLaneResult{}) || stop() != (LiveLaneResult{}) || env.calls != 0 {
			t.Fatalf("lane %+v ran: %+v calls %d", l, res, env.calls)
		}
	}
}

type panicEnv struct{ Environment }

func (panicEnv) LiveObservation(context.Context, brainview.Window) (brainview.Input, error) {
	panic("live read exploded")
}

func TestLiveLanePanicIsContainedAndCounted(t *testing.T) {
	t0 := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	r := &Runner{Env: panicEnv{}, Clock: &instantClock{now: t0}, Live: LiveLane{Sink: &memSink{}, Cadence: 30 * time.Second}}
	finish, _ := r.startLiveLane(context.Background(), t0, t0.Add(2*time.Minute))
	if res := finish(); res.Written != 0 || res.Skipped != 1 {
		t.Fatalf("result %+v", res)
	}
}

func TestLiveLaneStopCancelsAtOnce(t *testing.T) {
	t0 := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	env := &liveEnv{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // STOP before the first view
	r := &Runner{Env: env, Clock: &instantClock{now: t0}, Live: LiveLane{Sink: &memSink{}, Cadence: 30 * time.Second}}
	_, stop := r.startLiveLane(ctx, t0, t0.Add(time.Hour))
	if res := stop(); res.Written != 0 || env.calls != 0 {
		t.Fatalf("lane wrote after STOP: %+v calls %d", res, env.calls)
	}
}

// primingEnv records, for each live view, the clock instant of its Kubernetes
// prime: it must be inside the view's window, before its end.
type primingEnv struct {
	liveEnv
	clock  *instantClock
	primed []time.Time
	views  []brainview.Window
}

func (e *primingEnv) PrimeLiveKubernetes(context.Context) { e.primed = append(e.primed, e.clock.Now()) }

func (e *primingEnv) LiveObservation(ctx context.Context, w brainview.Window) (brainview.Input, error) {
	e.views = append(e.views, w)

	return e.liveEnv.LiveObservation(ctx, w)
}

func TestLiveLanePrimesKubernetesInsideEachViewWindow(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	clock := &instantClock{now: t0}
	env := &primingEnv{clock: clock}
	r := &Runner{Env: env, Clock: clock, Live: LiveLane{Sink: &memSink{}, Cadence: 15 * time.Second}}
	finish, _ := r.startLiveLane(context.Background(), t0, t0.Add(time.Minute))
	finish()
	if len(env.primed) != len(env.views) || len(env.views) != 4 {
		t.Fatalf("primed %d views %d", len(env.primed), len(env.views))
	}
	for i, w := range env.views {
		if p := env.primed[i]; p.Before(w.Start) || !p.Before(w.End) || w.End.Sub(p) != liveKubernetesLead {
			t.Fatalf("view %d window %+v primed at %s", i, w, p)
		}
	}
}
