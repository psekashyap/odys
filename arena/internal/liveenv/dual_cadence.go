package liveenv

// DUAL-CADENCE CANDIDATE (not activated).
//
// The baseline capture is exactly 72427b7's (MetricStep, no pre-roll). The
// observation window's capture asks the session for the dual-cadence read:
// one BrainMetricStep read from a bounded pre-roll, thinned to the MetricStep
// instants for the Factory plane, with the full read (plus the attempts
// family and the scrape timestamps) kept as the BRAIN_5S metric plane. The
// Factory plane, env.MetricStep() and everything live_evidence reads are
// unchanged; the Brain plane is handed to the runner only through
// BrainPlane5s.
//
// R2 M3: the Brain plane is OFF by default (the zero Options value and
// NewProduction). It is turned on only by EnableBrainPlane5s, which
// arena-gate calls only for ARENA_BRAIN_PLANE_5S=on.

import (
	"context"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

const (
	// BrainMetricStep is the Brain-plane capture step: the arena
	// Prometheus scrape interval (episodeharness.RuntimeScrapeInterval),
	// so each step point can be one scrape. DefaultMetricStep stays 15 s.
	BrainMetricStep = 5 * time.Second
	// DefaultBrainMetricPreroll is the Brain plane's metric pre-roll: one
	// 15 s feature window of real counter history before the window.
	DefaultBrainMetricPreroll = 15 * time.Second
)

// dualCadenceSession is a session that can read the observation window at
// the Brain step (liveworld.EpisodeSession). Optional: a session without it
// gets the 72427b7 capture and the episode has no Brain plane.
type dualCadenceSession interface {
	CollectTelemetryDualCadence(
		ctx context.Context,
		phase liveworld.EpisodeCapturePhase,
		start, end time.Time,
		step, brainStep, preroll time.Duration,
	) (liveworld.EpisodeMetrics, *liveworld.EpisodeBrainMetrics, liveworld.EpisodeLogs, error)
}

// The production seams are the optional interfaces: if either assertion
// stopped holding, the Brain plane would silently never appear.
var (
	_ dualCadenceSession                    = liveSession{}
	_ dualCadenceSession                    = (*liveworld.EpisodeSession)(nil)
	_ episodeharness.BrainPlaneSource       = (*Environment)(nil)
	_ episodeharness.BrainPlaneStatusSource = (*Environment)(nil)
)

// brainPlane is the last observation-window capture's Brain plane: the read
// plane (status "") or why it is absent.
type brainPlane struct {
	window  brainview.Window
	metrics liveworld.EpisodeBrainMetrics
	status  brainview.Plane5sStatus
}

// brainStep is the Brain-plane step, 0 when the Brain plane is disabled.
// R2 M3: the zero Options value is DISABLED (the 72427b7 capture); the
// plane is on only when a caller asked for it (EnableBrainPlane5s).
func (e *Environment) brainStep() time.Duration {
	if e.opts.BrainMetricStep <= 0 {
		return 0
	}

	return e.opts.BrainMetricStep
}

// EnableBrainPlane5s turns the BRAIN_5S plane on for this episode at
// BrainMetricStep (R2 M3, the explicit operator control: arena-gate
// ARENA_BRAIN_PLANE_5S=on). It must be called before the run starts. A
// positive BrainMetricStep already set is kept. Without this call the
// environment never takes the dual-cadence read and records no Brain-plane
// status, so every episode artifact is the 72427b7 one.
func (e *Environment) EnableBrainPlane5s() {
	if e.opts.BrainMetricStep <= 0 {
		e.opts.BrainMetricStep = BrainMetricStep
	}
}

// BrainPlane5sEnabled reports whether this environment takes the Brain-step
// read (R2 M3).
func (e *Environment) BrainPlane5sEnabled() bool { return e.brainStep() > 0 }

func (e *Environment) brainPreroll() time.Duration {
	switch {
	case e.opts.BrainMetricPreroll < 0:
		return 0
	case e.opts.BrainMetricPreroll == 0:
		return DefaultBrainMetricPreroll
	case e.opts.BrainMetricPreroll > brainview.MaxMetricPreroll:
		return brainview.MaxMetricPreroll
	default:
		return e.opts.BrainMetricPreroll
	}
}

// collectTelemetry reads one window's metric and log planes. Only the
// observation window, with a dual-cadence session and the Brain plane
// enabled, takes the dual-cadence read.
func (e *Environment) collectTelemetry(
	ctx context.Context,
	phase liveworld.EpisodeCapturePhase,
	window brainview.Window,
) (liveworld.EpisodeMetrics, liveworld.EpisodeLogs, error) {
	dual, ok := e.opts.Session.(dualCadenceSession)
	if phase != liveworld.EpisodeCaptureFinal || !ok || e.brainStep() <= 0 {
		if phase == liveworld.EpisodeCaptureFinal && e.brainStep() > 0 {
			// Enabled, but this session cannot take the Brain-step read.
			e.setBrainPlane(&brainPlane{window: window, status: brainview.Plane5sNotRead})
		}
		return e.opts.Session.CollectTelemetry(ctx, phase, window.Start, window.End, e.opts.MetricStep)
	}
	metrics, brain, logs, err := dual.CollectTelemetryDualCadence(
		ctx, phase, window.Start, window.End, e.opts.MetricStep, e.brainStep(), e.brainPreroll())
	p := &brainPlane{window: window}
	switch {
	case err != nil:
		p.status = brainview.Plane5sReadFailed
	case brain == nil:
		p.status = brainview.Plane5sNotRead
	case brain.Status != "":
		p.status = brain.Status
	default:
		p.metrics = *brain
	}
	e.setBrainPlane(p)

	return metrics, logs, err
}

func (e *Environment) setBrainPlane(p *brainPlane) {
	e.mu.Lock()
	e.brainPlane = p
	e.mu.Unlock()
}

// BrainPlane5s returns the BRAIN_5S metric plane read with the observation
// window that ends at window.End, and its pre-roll start. ok is false when
// no Brain plane was read for that window; the Factory plane never depends
// on it.
func (e *Environment) BrainPlane5s(window brainview.Window) (brainview.MetricInput, time.Time, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()

	p := e.brainPlane
	if p == nil || p.status != "" || !p.window.Start.Equal(window.Start) || !p.window.End.Equal(window.End) {
		return brainview.MetricInput{}, time.Time{}, false
	}

	return p.metrics.MetricInput(), p.metrics.MetricsFrom, true
}

// BrainPlane5sStatus says why BrainPlane5s has no plane for window: "" when
// the Brain plane is disabled (the 72427b7 capture; nothing is recorded) or
// when the plane was read; otherwise a brainview.Plane5sStatus.
func (e *Environment) BrainPlane5sStatus(window brainview.Window) brainview.Plane5sStatus {
	if e.brainStep() <= 0 {
		return ""
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	p := e.brainPlane
	if p == nil || !p.window.Start.Equal(window.Start) || !p.window.End.Equal(window.End) {
		return brainview.Plane5sNotRead
	}

	return p.status
}
