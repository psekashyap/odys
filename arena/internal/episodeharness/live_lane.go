package episodeharness

// LIVE OBSERVATION LANE (odys-live-v1, opt-in; off unless Runner.Live.Sink
// is set). While OBSERVING, every Live.Cadence from the aligned window start
// t0, the runner reads the environment's live observation for [t0, now] and
// projects it with brainview.Build, the same constructive allowlist as the
// sealed view, then hands the canonical bytes to the sink. The Brain reads
// them; the evaluator truth never enters this path (Build carries no truth,
// and the lane is given nothing else).
//
// Nothing about the lane can fail, stall or change an episode: a read, build
// or write that fails skips that view and is counted; the lane runs on its
// predeclared schedule over the whole capture window for every arm and ends
// after the capture window closed, before the final capture (never with the
// fault schedule), and the sealed archive, the verdict and every Factory
// consumer are exactly as without it.
// Window bounds are whole seconds (t0 is aligned, the cadence is whole
// seconds), so a live view carries no sub-second fraction (BLIND-2).

import (
	"context"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// LiveKubernetesPrimer is a LiveObservationSource that reads the Kubernetes
// plane of the next live view just before that view's window end, so its
// objects lie inside the window (a read after the end stamps them after it,
// and the causal view drops them).
type LiveKubernetesPrimer interface {
	PrimeLiveKubernetes(ctx context.Context)
}

// liveKubernetesLead is how long before a live view's end its Kubernetes
// plane is read.
const liveKubernetesLead = 5 * time.Second

// LiveObservationSource is an environment that can read a Brain-safe live
// observation of a window that is still open (liveenv.Environment).
type LiveObservationSource interface {
	LiveObservation(ctx context.Context, window brainview.Window) (brainview.Input, error)
}

// LiveBrainPlane is the live BRAIN_5S metric plane of one window. Enabled is
// false when the episode has no Brain plane (ARENA_BRAIN_PLANE_5S off): the
// lane then writes exactly the Factory-step views. Enabled with a Status is
// a plane that could not be read (no series; the status says why).
type LiveBrainPlane struct {
	Enabled bool
	Metrics brainview.MetricInput
	From    time.Time
	Status  brainview.Plane5sStatus
}

// LiveBrainPlaneSource is a LiveObservationSource that can also read the
// live BRAIN_5S plane (liveenv.Environment).
type LiveBrainPlaneSource interface {
	LiveObservationBrain5s(ctx context.Context, window brainview.Window) (brainview.Input, LiveBrainPlane, error)
}

// LiveView5sSink is a LiveViewSink that also takes each window's BRAIN_5S
// view (canonical MarshalBrain5s bytes) or the status of its absence.
type LiveView5sSink interface {
	WriteLiveViews(seq int, window brainview.Window, view, view5s []byte, status5s brainview.Plane5sStatus) error
}

// LiveViewSink receives each live view: its sequence number (from 1), the
// window and the canonical brainview bytes.
type LiveViewSink interface {
	WriteLiveView(seq int, window brainview.Window, view []byte) error
}

// LiveLane configures the lane. The zero value is off.
type LiveLane struct {
	Sink    LiveViewSink
	Cadence time.Duration
}

// MinLiveCadence bounds the read rate on the world's Prometheus.
const MinLiveCadence = 10 * time.Second

// LiveLaneResult counts what the lane did (operator-side; never sealed into
// the Brain view and never part of a verdict).
type LiveLaneResult struct {
	Written int `json:"written"`
	Skipped int `json:"skipped"`
	// Brain5s counts the written views that carried a BRAIN_5S view.
	Brain5s int `json:"brain_5s"`
}

func (l LiveLane) on() bool {
	return l.Sink != nil && l.Cadence >= MinLiveCadence && l.Cadence%time.Second == 0
}

// liveFinishGrace bounds how long the runner waits, once the capture window
// has ended, for the lane's last scheduled view before cancelling it.
const liveFinishGrace = 2 * time.Minute

// startLiveLane runs the lane on its fixed, arm-independent schedule
// t0 + seq*cadence <= hardEnd (the plan's predeclared capture end). Neither the
// number of views nor when they stop depends on the faults: the runner calls
// finish only once the capture window has closed (the traffic driver holds the
// world open to hardEnd for every arm), and finish lets the last scheduled view
// complete. stop cancels at once (failure paths). Both wait for the goroutine.
func (r *Runner) startLiveLane(ctx context.Context, t0, hardEnd time.Time) (finish, stop func() LiveLaneResult) {
	src, ok := r.Env.(LiveObservationSource)
	if !r.Live.on() || !ok {
		none := func() LiveLaneResult { return LiveLaneResult{} }

		return none, none
	}
	lctx, cancel := context.WithCancel(ctx)
	var (
		wg  sync.WaitGroup
		res LiveLaneResult
	)
	done := make(chan struct{})
	wg.Add(1)
	go func() {
		defer close(done)
		defer wg.Done()
		defer func() {
			// a lane failure never fails, delays or crashes the episode
			if recover() != nil {
				res.Skipped++
			}
		}()
		for seq := 1; ; seq++ {
			end := t0.Add(time.Duration(seq) * r.Live.Cadence)
			if end.After(hardEnd) {
				return
			}
			if primer, ok := src.(LiveKubernetesPrimer); ok && r.Live.Cadence > liveKubernetesLead {
				// read the Kubernetes plane inside the window, just before its end
				if err := r.Clock.SleepUntil(lctx, end.Add(-liveKubernetesLead)); err != nil || lctx.Err() != nil {
					return
				}
				primer.PrimeLiveKubernetes(lctx)
			}
			if err := r.Clock.SleepUntil(lctx, end); err != nil || lctx.Err() != nil {
				return
			}
			w := brainview.Window{Start: t0, End: end}
			b, b5, st5, err := liveViews(lctx, src, w)
			if err == nil {
				if s5, ok := r.Live.Sink.(LiveView5sSink); ok && (b5 != nil || st5 != "") {
					err = s5.WriteLiveViews(seq, w, b, b5, st5)
				} else {
					err = r.Live.Sink.WriteLiveView(seq, w, b)
				}
			}
			if err != nil {
				res.Skipped++
			} else {
				res.Written++
				if b5 != nil {
					res.Brain5s++
				}
			}
		}
	}()

	stop = func() LiveLaneResult {
		cancel()
		wg.Wait()

		return res
	}
	finish = func() LiveLaneResult {
		t := time.NewTimer(liveFinishGrace)
		defer t.Stop()
		select {
		case <-done:
		case <-t.C:
		}

		return stop()
	}

	return finish, stop
}

// liveViews builds one window's Factory-step view and, when the source reads
// the BRAIN_5S plane, its BRAIN_5S view (brainview.BuildBrain5s: the same
// constructive allowlist as the sealed brain/brainview-5s.json; never an
// interpolated or resampled sample) or the status of its absence. A BRAIN_5S
// view that cannot be built is BUILD_REFUSED; the Factory-step view stands.
func liveViews(ctx context.Context, src LiveObservationSource, w brainview.Window) (view, view5s []byte, status5s brainview.Plane5sStatus, err error) {
	var plane LiveBrainPlane
	var in brainview.Input
	if s5, ok := src.(LiveBrainPlaneSource); ok {
		in, plane, err = s5.LiveObservationBrain5s(ctx, w)
	} else {
		in, err = src.LiveObservation(ctx, w)
	}
	if err != nil {
		return nil, nil, "", err
	}
	in.Window = w
	v, err := brainview.Build(in)
	if err != nil {
		return nil, nil, "", err
	}
	if view, err = brainview.Marshal(v); err != nil {
		return nil, nil, "", err
	}
	if !plane.Enabled {
		return view, nil, "", nil
	}
	if plane.Status != "" {
		return view, nil, plane.Status, nil
	}
	in5 := in
	in5.Metrics = plane.Metrics
	from := plane.From
	v5, err := brainview.BuildBrain5s(in5, &from)
	if err == nil {
		view5s, err = brainview.MarshalBrain5s(v5)
	}
	if err != nil {
		return view, nil, brainview.Plane5sBuildRefused, nil
	}

	return view, view5s, "", nil
}
