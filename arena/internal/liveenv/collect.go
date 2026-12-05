package liveenv

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/tracesink"
)

// tracesinkDocument is the readback document type, aliased so the session
// seam can be substituted in tests without them importing the sink.
type tracesinkDocument = tracesink.Document

// collect reads the four observation planes for one window and returns them
// as raw collector material.
//
// Nothing here decides what the Brain may see. Each plane is handed over as
// brainview's raw input type and the caller projects it with
// brainview.Build, which is the only allowlist. In particular the raw
// Kubernetes objects are passed through untouched: they are never archived
// and only ever reach the archive as the sanitized typed projection.
//
// A plane that could not be read at all is reported UNAVAILABLE with no
// records, never as an empty COMPLETE plane. A plane that was read but does
// not cover the whole window is reported INCOMPLETE with the part it covers.
// Collection itself never fails the episode for an incomplete plane:
// incompleteness is a fact the Brain is told. Whether the episode can still
// be a dataset is decided by the runner, against the scenario's required-
// observation policy (episodeharness.TelemetryPolicy).
//
// The Kubernetes plane of the observation window is the snapshot
// DriveTraffic read shortly before the window closed; any other window is
// read now.
func (e *Environment) collect(
	ctx context.Context,
	phase liveworld.EpisodeCapturePhase,
	window brainview.Window,
) (brainview.Input, error) {
	if window.End.Before(window.Start) || window.Start.IsZero() || window.End.IsZero() {
		return brainview.Input{}, fmt.Errorf("%w: collection window is invalid", ErrEnvironment)
	}

	in := brainview.Input{Window: window}

	// DUAL-CADENCE CANDIDATE: the observation window's capture may also
	// yield the BRAIN_5S metric plane (dual_cadence.go); the returned
	// metrics are the 72427b7 Factory plane either way.
	metrics, logs, telemetryErr := e.collectTelemetry(ctx, phase, window)

	in.Metrics = metricPlane(metrics, telemetryErr)
	in.Logs = logPlane(logs, telemetryErr)

	barrier, err := e.awaitTraceHorizon(ctx, window.End)
	if err != nil {
		return brainview.Input{}, err
	}
	document, traceErr := e.opts.Session.CollectTraces(ctx, window.Start, window.End, barrier)
	in.Traces = tracePlane(document, window, e.opts.TraceSettle, traceErr)
	e.recordTraceCapture(phase, document, window, traceErr)

	if phase == liveworld.EpisodeCaptureFinal {
		// The observation window's log plane is the continuous capture that
		// ran across the whole window (every pod generation, NEW-FS1-01),
		// finished now that the window is closed and settled; a read of
		// the pods that exist now cannot see the ones that were replaced.
		logs = e.finishLogCapture(window)
		in.Logs = logPlane(logs, nil)
	}

	var (
		objects []liveworld.EpisodeKubernetesObject
		kubeErr error
	)
	if snap, ok := e.kubernetesFor(window.End); ok {
		objects, kubeErr = snap.objects, snap.err
	} else {
		objects, kubeErr = e.opts.Session.CollectKubernetes(ctx)
		e.mu.Lock()
		e.trackPodsLocked(objects, kubeErr)
		e.mu.Unlock()
	}
	in.Kubernetes = kubernetesPlane(objects, window, kubeErr, e.imageSalt)

	if in.Logs.Capture.Status == brainview.CaptureComplete && !e.logPodsCovered(logs.Pods) {
		// Real lines, but not provably all of them: a runtime pod the
		// window's snapshots showed was not read (F1-07).
		in.Logs.Capture = brainview.Capture{Status: brainview.CaptureIncomplete}
	}

	if phase == liveworld.EpisodeCaptureFinal {
		// Operator-side record of exactly why the log plane is what it is
		// (D6-LOG-01); it never changes the plane.
		e.recordLogDiagnostics(phase, logs.Pods, in.Logs.Capture.Status)
		// The Factory-v4 CPU/memory sampler ends with the window; its
		// evidence is evaluator-only and never changes a plane.
		e.finishResourceSampling(ctx)
	}

	return in, nil
}

// metricPlane maps the Prometheus range collection onto the metric plane
// (liveworld.EpisodeMetrics.MetricInput, the one capture-to-plane mapping).
func metricPlane(metrics liveworld.EpisodeMetrics, err error) brainview.MetricInput {
	if err != nil {
		return brainview.MetricInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}}
	}

	return metrics.MetricInput()
}

// logPlane maps the kubectl runtime log collection onto the log plane.
func logPlane(logs liveworld.EpisodeLogs, err error) brainview.LogInput {
	if err != nil {
		return brainview.LogInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}}
	}

	lines := make([][]byte, 0, len(logs.Lines))
	for _, line := range logs.Lines {
		lines = append(lines, []byte(line))
	}

	status := brainview.CaptureIncomplete
	if logs.Complete {
		status = brainview.CaptureComplete
	}
	if !logs.Complete && len(lines) == 0 {
		status = brainview.CaptureUnavailable
	}

	return brainview.LogInput{Capture: brainview.Capture{Status: status}, Lines: lines}
}

// awaitTraceHorizon waits until the trace sink's capture horizon has
// passed window end by the settle margin, so the window's late-exported
// spans have arrived before it is read, and returns the delivery barrier
// the window is then read at (F1-02): the sink's own clock at the probe
// that last answered. It first sleeps out the settle (no span that started
// after it can have been received earlier), then probes the sink's
// retention report at a bounded interval until both the horizon and the
// sink's clock have passed window end by the settle, or
// TraceHorizonTimeout elapses.
//
// Waiting never decides completeness: a sink that is unreachable (zero
// barrier) or whose horizon never passes simply stops the wait, and
// tracePlane reports what the real readback proves.
func (e *Environment) awaitTraceHorizon(ctx context.Context, end time.Time) (time.Time, error) {
	target := end.Add(e.opts.TraceSettle)
	if err := e.opts.Clock.SleepUntil(ctx, target); err != nil {
		return time.Time{}, err
	}
	var barrier time.Time
	deadline := target.Add(e.opts.TraceHorizonTimeout)
	probes := int(e.opts.TraceHorizonTimeout/traceHorizonProbeStep) + 1
	for i := 0; i < probes; i++ {
		// A single-instant query carries the full retention report and
		// at most the few spans starting exactly at target.
		probe, err := e.opts.Session.CollectTraces(ctx, target, target, time.Time{})
		if err != nil {
			return barrier, ctx.Err()
		}
		barrier = probe.ReportedAt
		if !probe.NewestStart.Before(target) && !probe.ReportedAt.Before(target) {
			return barrier, ctx.Err()
		}
		now := e.opts.Clock.Now()
		if !now.Before(deadline) {
			return barrier, nil
		}
		next := now.Add(traceHorizonProbeStep)
		if next.After(deadline) {
			next = deadline
		}
		if err := e.opts.Clock.SleepUntil(ctx, next); err != nil {
			return barrier, err
		}
	}

	return barrier, nil
}

// tracePlane maps the episode trace sink readback onto the trace plane.
//
// Completeness is decided for THIS window by tracesink.Assess from the
// sink's retention report, never from its lifetime drop count: a window is
// COMPLETE when it was read as of a delivery barrier settled past its end
// with no in-window span delivered after it (F1-02), the sink was capturing
// before it began, its horizon passed window end by the settle margin, and
// every span it ever evicted provably started before the window (LD-002).
// Otherwise it is INCOMPLETE, covering only the part that is provable, or
// with no coverage when none is.
func tracePlane(document tracesink.Document, window brainview.Window, settle time.Duration, err error) brainview.TraceInput {
	if err != nil {
		return brainview.TraceInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}}
	}

	spans := make([]brainview.RawSpan, 0, len(document.Spans))
	for _, s := range document.Spans {
		spans = append(spans, rawSpan(s))
	}

	capture := brainview.Capture{Status: brainview.CaptureComplete}
	if a := tracesink.Assess(document, window.Start, window.End, settle); !a.Complete {
		capture = brainview.Capture{
			Status:      brainview.CaptureIncomplete,
			CoveredFrom: a.CoveredFrom,
			CoveredTo:   a.CoveredTo,
		}
	}

	return brainview.TraceInput{Capture: capture, Spans: spans}
}

// rawSpan converts one stored span. It is a field-by-field copy into
// brainview's raw span: no allowlist is applied here, because the trace
// plane's allowlist is brainview's own projector.
func rawSpan(s tracesink.Span) brainview.RawSpan {
	out := brainview.RawSpan{
		TraceID:       s.TraceID,
		SpanID:        s.SpanID,
		ParentSpanID:  s.ParentSpanID,
		Name:          s.Name,
		Kind:          s.Kind,
		Start:         s.Start,
		End:           s.End,
		StatusCode:    s.StatusCode,
		StatusMessage: s.StatusMessage,
		Events:        append([]string(nil), s.Events...),
		Resource:      s.Resource,
	}
	if len(s.Attributes) > 0 {
		out.Attributes = make(map[string]any, len(s.Attributes))
		for key, value := range s.Attributes {
			if v := value.Any(); v != nil {
				out.Attributes[key] = v
			}
		}
	}

	return out
}

// kubernetesPlane maps the raw arena-owned objects onto the Kubernetes
// plane. Objects are read at one instant, so the plane covers the window
// only in the sense that the read happened inside it; a read outside the
// window is reported INCOMPLETE at the instant it covers.
func kubernetesPlane(objects []liveworld.EpisodeKubernetesObject, window brainview.Window, err error, imageSalt []byte) brainview.KubernetesInput {
	if err != nil {
		return brainview.KubernetesInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}}
	}
	if len(objects) == 0 {
		return brainview.KubernetesInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}}
	}

	out := make([]brainview.RawKubernetesObject, 0, len(objects))
	observed := time.Time{}
	for _, o := range objects {
		out = append(out, brainview.RawKubernetesObject{ObservedAt: o.ObservedAt, JSON: o.JSON})
		if observed.IsZero() || o.ObservedAt.After(observed) {
			observed = o.ObservedAt
		}
	}

	// A single read covers an instant, never the whole window.
	capture := brainview.Capture{Status: brainview.CaptureIncomplete}
	if !observed.IsZero() && !observed.Before(window.Start) && !observed.After(window.End) {
		capture.CoveredFrom = observed
		capture.CoveredTo = window.End
		if !capture.CoveredTo.After(capture.CoveredFrom) {
			capture.CoveredFrom = window.Start
			capture.CoveredTo = window.End
		}
	}

	return brainview.KubernetesInput{Capture: capture, Objects: out, ImageSalt: imageSalt}
}

// observedIngressRate is the arrival rate the world's traffic ingress served
// across the window: the increase of the ingress services' own
// http_requests_total counters divided by the window's length.
//
// The ingress is where the in-cluster generator sends every request (a
// generated world's front door), so its counters are the world's whole
// external workload. The entry services readiness probes are only the front
// door's routed targets and each sees a share of it, which once made a world
// driving 20 rps read as ~10 and no load tier realizable (FC-P3-01).
//
// It is what the world SERVED, which is neither the rate the plan asked for
// nor the rate the generator is configured to drive. All three are reported
// separately, so no stage can claim the requested rate was delivered
// (DB5-009).
//
// A series whose counter went backwards was reset by a restart inside the
// window; its decrease contributes nothing rather than a negative rate.
//
// The second return value is false, which is not a rate of zero but an
// unreadable workload, when no ingress is named or the plane carries no
// ingress request counter. That the ingress receives external requests only
// is proven from the world graph before this is read (externalOnlyIngress):
// this collection half never sees that graph.
func observedIngressRate(in brainview.Input, ingress []string, window brainview.Window) (float64, bool) {
	seconds := window.End.Sub(window.Start).Seconds()
	if seconds <= 0 || len(ingress) == 0 {
		return 0, false
	}
	isIngress := make(map[string]bool, len(ingress))
	for _, s := range ingress {
		isIngress[s] = true
	}

	total := 0.0
	found := false
	for _, series := range in.Metrics.Series {
		if series.Labels["__name__"] != "http_requests_total" {
			continue
		}
		if !isIngress[series.Labels["service"]] {
			continue
		}
		var first, last float64
		var haveFirst bool
		for _, sample := range series.Samples {
			value, err := strconv.ParseFloat(sample.Value, 64)
			if err != nil {
				continue
			}
			if !haveFirst {
				first, haveFirst = value, true
			}
			last = value
		}
		if !haveFirst {
			continue
		}
		found = true
		if delta := last - first; delta > 0 {
			total += delta
		}
	}
	if !found {
		return 0, false
	}

	return total / seconds, true
}

// recordTraceCapture keeps the evaluator-side reason for one window's trace
// completeness decision (DBLV-002). It is the same tracesink.Assess the
// plane used, so the record can never disagree with the plane.
func (e *Environment) recordTraceCapture(phase liveworld.EpisodeCapturePhase, document tracesink.Document, window brainview.Window, err error) {
	r := TraceCaptureReport{Phase: string(phase), WindowStart: window.Start, WindowEnd: window.End}
	if err != nil {
		r.Reason, r.CollectError = "collect_failed", err.Error()
	} else {
		a := tracesink.Assess(document, window.Start, window.End, e.opts.TraceSettle)
		r.Complete, r.Reason = a.Complete, a.Reason
		if r.Complete {
			r.Reason = "complete"
		}
		r.Received, r.Dropped, r.Rejected, r.EvictedThrough = document.Received, document.Dropped, document.Rejected, document.EvictedThrough
	}
	e.mu.Lock()
	e.traceCaptures = append(e.traceCaptures, r)
	e.mu.Unlock()
}
