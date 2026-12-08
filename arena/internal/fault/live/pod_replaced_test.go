package live

import (
	"context"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// A pod crash's plane evidence: the crashed pod terminated and a new pod (a
// new UID) Ready inside the window, read from Kubernetes with no traffic.
func TestF1SampleReportsPlaneReplacementInsideTheWindow(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	h, err := w.resolver().Resolve(ctx, refKube)
	if err != nil {
		t.Fatal(err)
	}
	m := podCrashMutation("ep-plane/F-POD-CRASH")
	applied := w.clk.now()
	if _, err := h.Apply(ctx, m); err != nil {
		t.Fatal(err)
	}
	sample := func(from, to time.Time) provider.Sample {
		t.Helper()
		s, err := h.Sample(ctx, m.Key, from, to)
		if err != nil {
			t.Fatal(err)
		}

		return s
	}

	// Deleted, replacement not Ready yet: not replaced.
	w.clk.advance(time.Second)
	if s := sample(applied, w.clk.now()); s.TargetReplaced {
		t.Fatal("replacement reported before a new pod was Ready")
	}

	w.clk.advance(2 * time.Second)
	w.k.makeReplacementsReady()
	readyAt := w.clk.now()
	// The harness's effect window ends at the clearance, the replacement's
	// own Ready instant: that is inside.
	if s := sample(applied, readyAt); !s.TargetReplaced || s.Exercised != 0 || s.Affected != 0 {
		t.Fatalf("[applied, ready]: %+v, want replaced with no traffic", s)
	}
	w.clk.advance(time.Minute)
	if s := sample(applied, w.clk.now()); !s.TargetReplaced {
		t.Fatalf("[applied, later]: %+v, want replaced", s)
	}
	// A window that closes before the replacement was Ready, or that opens
	// after the crash, does not contain it.
	if s := sample(applied, readyAt.Add(-time.Second)); s.TargetReplaced {
		t.Fatal("window closing before the replacement was Ready reported it")
	}
	if s := sample(applied.Add(10*time.Second), w.clk.now()); s.TargetReplaced {
		t.Fatal("window opening after the crash reported it")
	}
}

// A pod that keeps its UID was never replaced, and a pre-crash sibling is
// never the replacement.
func TestF1SampleNoReplacementWithoutANewReadyPod(t *testing.T) {
	w := newWorld()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	w.k.addPod("svc-a-sibling", true)
	w.clk.advance(time.Minute)
	r := w.resolver()
	h, err := r.Resolve(ctx, refKube)
	if err != nil {
		t.Fatal(err)
	}
	m := podCrashMutation("ep-plane-sibling/F-POD-CRASH")
	applied := w.clk.now()
	if _, err := h.Apply(ctx, m); err != nil {
		t.Fatal(err)
	}
	w.clk.advance(5 * time.Second)
	s, err := h.Sample(ctx, m.Key, applied, w.clk.now())
	if err != nil {
		t.Fatal(err)
	}
	if s.TargetReplaced {
		t.Fatal("a Ready sibling that predates the crash was taken for its replacement")
	}

	// No pod crash under this key: nothing to report.
	other := provider.MutationKey("ep-plane-sibling/none")
	if s, err := h.Sample(ctx, other, applied, w.clk.now()); err != nil || s.TargetReplaced {
		t.Fatalf("unknown key: %+v %v", s, err)
	}
}
