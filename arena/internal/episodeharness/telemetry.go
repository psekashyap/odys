package episodeharness

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// Plane names one observation plane a scenario may require.
type Plane string

const (
	PlaneMetrics    Plane = "metrics"
	PlaneLogs       Plane = "logs"
	PlaneTraces     Plane = "traces"
	PlaneKubernetes Plane = "kubernetes"
)

var knownPlanes = map[Plane]bool{PlaneMetrics: true, PlaneLogs: true, PlaneTraces: true, PlaneKubernetes: true}

// TelemetryPolicy is a scenario's required-observation policy: which planes
// a scientifically usable episode must have, and what "covers the window"
// means for each. A plane that is not required may be missing or partial;
// BrainView then reports it as such and the episode stays usable.
//
// A required plane must be, for the observation window:
//
//   - available (never UNAVAILABLE / MISSING);
//   - structurally valid (the BrainView projection validates);
//   - non-empty after projection;
//   - covering the window: metrics, logs and traces are continuous planes
//     and must be captured COMPLETE with records within EdgeTolerance of
//     both window edges; the Kubernetes plane is one sanitized snapshot and
//     must hold both pod and deployment state observed inside the window, no
//     more than SnapshotMaxAge before it closes.
//
// An episode that fails its policy is not a dataset: the runner fails it
// before VALIDATING, so nothing is archived.
type TelemetryPolicy struct {
	// Required is the set of required planes, in canonical (sorted) order.
	Required       []Plane
	EdgeTolerance  time.Duration
	SnapshotMaxAge time.Duration
}

// GateBTelemetry is the policy of every built-in scenario: Gate B needs all
// four planes, because each is part of what the future Brain observes.
func GateBTelemetry() TelemetryPolicy {
	return TelemetryPolicy{
		Required:       []Plane{PlaneKubernetes, PlaneLogs, PlaneMetrics, PlaneTraces},
		EdgeTolerance:  time.Minute,
		SnapshotMaxAge: 2 * time.Minute,
	}
}

// ErrRequiredTelemetry reports an episode whose required observation planes
// are not usable. Such an episode is never archived.
var ErrRequiredTelemetry = errors.New("episodeharness: required telemetry is not usable")

func (p TelemetryPolicy) clone() TelemetryPolicy {
	p.Required = append([]Plane(nil), p.Required...)

	return p
}

// requires reports whether the plane is required.
func (p TelemetryPolicy) requires(plane Plane) bool {
	for _, r := range p.Required {
		if r == plane {
			return true
		}
	}

	return false
}

func (p TelemetryPolicy) validate(window time.Duration) error {
	for i, plane := range p.Required {
		if !knownPlanes[plane] {
			return invalid("telemetry policy names unknown plane %q", plane)
		}
		if i > 0 && p.Required[i-1] >= plane {
			return invalid("telemetry policy planes must be sorted and unique")
		}
	}
	continuous := p.requires(PlaneMetrics) || p.requires(PlaneLogs) || p.requires(PlaneTraces)
	if continuous && (p.EdgeTolerance <= 0 || 2*p.EdgeTolerance >= window) {
		return invalid("telemetry edge tolerance must be positive and well inside the window")
	}
	if p.requires(PlaneKubernetes) && (p.SnapshotMaxAge <= 0 || p.SnapshotMaxAge >= window) {
		return invalid("telemetry snapshot age must be positive and inside the window")
	}

	return nil
}

// Check applies the policy to one window's raw collector material and its
// BrainView projection. It never changes either: it only decides whether the
// episode can be a dataset. Every failing plane is reported.
func (p TelemetryPolicy) Check(raw brainview.Input, view brainview.BrainView) error {
	if len(p.Required) == 0 {
		return nil
	}
	if err := view.Validate(); err != nil {
		return fmt.Errorf("%w: the projection is not structurally valid: %v", ErrRequiredTelemetry, err)
	}

	w := view.Window
	var defects []string
	bad := func(plane Plane, format string, args ...any) {
		defects = append(defects, string(plane)+": "+fmt.Sprintf(format, args...))
	}
	edges := func(plane Plane, status brainview.PlaneStatus, instants []time.Time) {
		if status != brainview.PlaneComplete {
			bad(plane, "captured %s, not COMPLETE", status)

			return
		}
		if len(instants) == 0 {
			bad(plane, "no records in the window")

			return
		}
		sort.Slice(instants, func(i, j int) bool { return instants[i].Before(instants[j]) })
		if instants[0].Sub(w.Start) > p.EdgeTolerance {
			bad(plane, "first record %s after the window opened", instants[0].Sub(w.Start))
		}
		if w.End.Sub(instants[len(instants)-1]) > p.EdgeTolerance {
			bad(plane, "last record %s before the window closed", w.End.Sub(instants[len(instants)-1]))
		}
	}

	if p.requires(PlaneMetrics) {
		var at []time.Time
		for _, s := range view.Metrics {
			for _, smp := range s.Samples {
				at = append(at, smp.At)
			}
		}
		edges(PlaneMetrics, view.Completeness.Metrics.Status, at)
	}
	if p.requires(PlaneLogs) {
		at := make([]time.Time, 0, len(view.Logs))
		for _, r := range view.Logs {
			at = append(at, r.At)
		}
		edges(PlaneLogs, view.Completeness.Logs.Status, at)
	}
	if p.requires(PlaneTraces) {
		at := make([]time.Time, 0, len(view.Traces))
		for _, s := range view.Traces {
			at = append(at, s.Start)
		}
		edges(PlaneTraces, view.Completeness.Traces.Status, at)
	}
	if p.requires(PlaneKubernetes) {
		p.checkSnapshot(raw, view, bad)
	}

	if len(defects) > 0 {
		return fmt.Errorf("%w: %s", ErrRequiredTelemetry, strings.Join(defects, "; "))
	}

	return nil
}

// checkSnapshot applies the snapshot rule to the sanitized Kubernetes
// projection: brainview's KubernetesSnapshotAdequate, the same rule dataset
// admission applies to the archived view (F1-08).
func (p TelemetryPolicy) checkSnapshot(raw brainview.Input, view brainview.BrainView, bad func(Plane, string, ...any)) {
	if raw.Kubernetes.Capture.Status == brainview.CaptureUnavailable {
		bad(PlaneKubernetes, "unavailable")

		return
	}
	if err := view.KubernetesSnapshotAdequate(p.SnapshotMaxAge); err != nil {
		bad(PlaneKubernetes, "%v", err)
	}
}
