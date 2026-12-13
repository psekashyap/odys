package liveenv

import (
	"context"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// TestPrimedLiveKubernetesLiesInsideTheViewWindow: live smoke F03
// (2026-12-07) built every live view after its window end, so every
// Kubernetes object was stamped after it and the causal view dropped them all
// (no pod, deployment or event). A read primed just before the end is kept;
// without it the after-the-end read is still dropped, never re-stamped.
func TestPrimedLiveKubernetesLiesInsideTheViewWindow(t *testing.T) {
	start := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	end := start.Add(5 * time.Minute)
	now := end.Add(-5 * time.Second)
	s := &fakeSession{now: func() time.Time { return now }}
	env := newEnv(t, s)
	w := brainview.Window{Start: start, End: end}

	env.PrimeLiveKubernetes(context.Background())
	now = end.Add(2 * time.Second) // the view is built after its end
	in, err := env.LiveObservation(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Kubernetes.Objects) == 0 {
		t.Fatal("the primed read was not used")
	}
	for _, o := range in.Kubernetes.Objects {
		if o.ObservedAt.After(end) {
			t.Fatalf("object observed at %s, after the window end %s", o.ObservedAt, end)
		}
	}
	if in.Kubernetes.Capture.CoveredFrom.IsZero() {
		t.Fatalf("capture %+v covers nothing of the window", in.Kubernetes.Capture)
	}

	// The next view without a fresh prime reads now (after its end): those
	// objects are outside the window and so not covered.
	in2, err := env.LiveObservation(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range in2.Kubernetes.Objects {
		if !o.ObservedAt.After(end) {
			t.Fatalf("an unprimed read reused the primed snapshot: %s", o.ObservedAt)
		}
	}
	if !in2.Kubernetes.Capture.CoveredFrom.IsZero() {
		t.Fatalf("an after-the-end read claims coverage %+v", in2.Kubernetes.Capture)
	}
}
