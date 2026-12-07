package liveenv

// LIVE OBSERVATION (odys-live-v1, opt-in): the Brain-safe live lane's input.
// It reads the metric plane (EpisodeSession.LiveMetrics: records nothing)
// and the Kubernetes plane (a read of the namespace's objects) for a window
// that is still open. Logs and traces are UNAVAILABLE in a live observation:
// their capture is the continuous, write-once observation-window capture,
// which only the final Collect finishes. Nothing here touches the pod
// tracking, the log capture, the trace capture records or the resource
// sampler that the final Collect relies on.

import (
	"context"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

type liveMetricSession interface {
	LiveMetrics(ctx context.Context, start, end time.Time, step time.Duration) (liveworld.EpisodeMetrics, error)
}

var (
	_ liveMetricSession                    = liveSession{}
	_ episodeharness.LiveObservationSource = (*Environment)(nil)
)

// LiveObservation is the raw input of one live Brain-safe view.
func (e *Environment) LiveObservation(ctx context.Context, window brainview.Window) (brainview.Input, error) {
	in := liveInput(window)
	live, ok := e.opts.Session.(liveMetricSession)
	if !ok {
		in.Metrics = brainview.MetricInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}}
	} else {
		m, err := live.LiveMetrics(ctx, window.Start, window.End, e.opts.MetricStep)
		in.Metrics = metricPlane(m, err)
	}
	in.Kubernetes = e.liveKubernetes(ctx, window)

	return in, nil
}

// liveKubernetesRead is one Kubernetes read taken for a live view.
type liveKubernetesRead struct {
	objects []liveworld.EpisodeKubernetesObject
	err     error
}

var _ episodeharness.LiveKubernetesPrimer = (*Environment)(nil)

// PrimeLiveKubernetes reads the Kubernetes plane just before a live view's
// window end (episodeharness live lane). A read taken after the window end
// stamps every object after it, and the causal view rightly drops them: the
// live views then carried no pod, deployment or event (live smoke F03,
// 2026-12-07), and governance could never see the target workload observed.
func (e *Environment) PrimeLiveKubernetes(ctx context.Context) {
	objects, err := e.opts.Session.CollectKubernetes(ctx)
	e.mu.Lock()
	e.liveKube = &liveKubernetesRead{objects: objects, err: err}
	e.mu.Unlock()
}

// liveKubernetes is the Kubernetes plane of one live view: the primed read
// when every object of it lies inside the window, else a read now (whose
// objects, after the window end, the view drops: never a later state
// presented as earlier).
func (e *Environment) liveKubernetes(ctx context.Context, window brainview.Window) brainview.KubernetesInput {
	e.mu.Lock()
	r := e.liveKube
	e.liveKube = nil
	e.mu.Unlock()
	if r != nil && r.err == nil && len(r.objects) > 0 && insideWindow(r.objects, window) {
		return kubernetesPlane(r.objects, window, nil, e.imageSalt)
	}
	objects, err := e.opts.Session.CollectKubernetes(ctx)

	return kubernetesPlane(objects, window, err, e.imageSalt)
}

func insideWindow(objects []liveworld.EpisodeKubernetesObject, window brainview.Window) bool {
	for _, o := range objects {
		if o.ObservedAt.Before(window.Start) || o.ObservedAt.After(window.End) {
			return false
		}
	}

	return true
}

func liveInput(window brainview.Window) brainview.Input {
	return brainview.Input{
		Window: window,
		Logs:   brainview.LogInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}},
		Traces: brainview.TraceInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}},
	}
}

// liveDualMetricSession can read the live BRAIN_5S plane beside the Factory
// Step plane (liveworld.EpisodeSession.LiveMetricsDualCadence).
type liveDualMetricSession interface {
	LiveMetricsDualCadence(ctx context.Context, start, end time.Time, step, brainStep, preroll time.Duration) (
		liveworld.EpisodeMetrics, *liveworld.EpisodeBrainMetrics, error)
}

var (
	_ liveDualMetricSession               = liveSession{}
	_ episodeharness.LiveBrainPlaneSource = (*Environment)(nil)
)

// LiveObservationBrain5s is LiveObservation plus the live BRAIN_5S metric
// plane of the same window, read only when the Brain plane is on for this
// episode (EnableBrainPlane5s: ARENA_BRAIN_PLANE_5S=on). Off, it is exactly
// LiveObservation and the plane is not Enabled. On, the Factory Step plane
// and the Brain plane come from one dual-cadence read (exact thinning), and a
// Brain plane that could not be read carries its status and no series.
func (e *Environment) LiveObservationBrain5s(ctx context.Context, window brainview.Window) (brainview.Input, episodeharness.LiveBrainPlane, error) {
	if e.brainStep() <= 0 {
		in, err := e.LiveObservation(ctx, window)

		return in, episodeharness.LiveBrainPlane{}, err
	}
	dual, ok := e.opts.Session.(liveDualMetricSession)
	if !ok {
		in, err := e.LiveObservation(ctx, window)

		return in, episodeharness.LiveBrainPlane{Enabled: true, Status: brainview.Plane5sNotRead}, err
	}
	in := liveInput(window)
	m, brain, err := dual.LiveMetricsDualCadence(ctx, window.Start, window.End, e.opts.MetricStep, e.brainStep(), e.brainPreroll())
	in.Metrics = metricPlane(m, err)
	p := episodeharness.LiveBrainPlane{Enabled: true}
	switch {
	case err != nil:
		p.Status = brainview.Plane5sReadFailed
	case brain == nil:
		p.Status = brainview.Plane5sNotRead
	case brain.Status != "":
		p.Status = brain.Status
	default:
		p.Metrics, p.From = brain.MetricInput(), brain.MetricsFrom
	}
	in.Kubernetes = e.liveKubernetes(ctx, window)

	return in, p, nil
}
