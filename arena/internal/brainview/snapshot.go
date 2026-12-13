package brainview

import (
	"errors"
	"fmt"
	"time"
)

// ErrSnapshotInadequate reports a Kubernetes plane that is not a usable
// snapshot of its window.
var ErrSnapshotInadequate = errors.New("brainview: kubernetes snapshot is not adequate")

// KubernetesSnapshotAdequate is the snapshot-plane rule. The Kubernetes
// plane is one sanitized point-in-time read, never a continuous capture,
// so it is never COMPLETE: it is ADEQUATE when it was observed (not
// MISSING), holds both pod and deployment state, and its latest read lies
// inside the window no more than maxAge before the window closes. It is the
// one rule both the runtime telemetry policy and dataset admission apply
// (F1-08); no other plane has an exception.
func (v BrainView) KubernetesSnapshotAdequate(maxAge time.Duration) error {
	if v.Completeness.Kubernetes.Status == PlaneMissing {
		return fmt.Errorf("%w: unavailable", ErrSnapshotInadequate)
	}
	k := v.Kubernetes
	if len(k.Pods) == 0 || len(k.Deployments) == 0 {
		return fmt.Errorf("%w: the projection holds %d pod(s) and %d deployment(s); both are required",
			ErrSnapshotInadequate, len(k.Pods), len(k.Deployments))
	}
	var latest time.Time
	for _, pod := range k.Pods {
		if pod.ObservedAt.After(latest) {
			latest = pod.ObservedAt
		}
	}
	for _, d := range k.Deployments {
		if d.ObservedAt.After(latest) {
			latest = d.ObservedAt
		}
	}
	if !v.Window.contains(latest) {
		return fmt.Errorf("%w: snapshot taken outside the window", ErrSnapshotInadequate)
	}
	if age := v.Window.End.Sub(latest); maxAge <= 0 || age > maxAge {
		return fmt.Errorf("%w: snapshot taken %s before the window closed", ErrSnapshotInadequate, age)
	}

	return nil
}

// HistogramFamily reports whether name is the base name of a projected
// histogram family, which the BrainView carries only as its _bucket, _sum
// and _count component series.
func HistogramFamily(name string) bool {
	fam, ok := metricFamilies[name]

	return ok && fam.histogram
}
