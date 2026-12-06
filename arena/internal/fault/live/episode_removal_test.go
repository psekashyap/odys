package live

import (
	"context"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// Rollout completion is the start of an observation period. The episode's
// natural callers, not a qualification Drive probe, establish the clean tail.
func TestV7GateBF6WaitsForNaturalWorkloadToSettle(t *testing.T) {
	clk := newClock()
	reconciled := clk.now()
	failure := reconciled.Add(2 * time.Second)
	h := &kubeHandle{
		ref:  "kubernetes/episode-service",
		t:    Target{ReplacementTimeoutSec: 12},
		deps: Deps{Now: clk.now, Sleep: clk.sleep},
		workloadSample: func(_ context.Context, from, to time.Time) (provider.Sample, error) {
			s := provider.Sample{Exercised: 1}
			if !failure.Before(from) && failure.Before(to) {
				s.Affected = 1
			}
			return s, nil
		},
	}
	removed, err := h.awaitWorkloadSettled(context.Background(), reconciled)
	if err != nil {
		t.Fatal(err)
	}
	if removed.Before(reconciled.Add(7 * time.Second)) {
		t.Fatalf("recovery opened at %s while the 2s caller failure could still be in its settle window", removed.Sub(reconciled))
	}
	clean, err := h.workloadSample(context.Background(), removed, removed.Add(2*time.Second))
	if err != nil || clean.Affected != 0 {
		t.Fatalf("formal recovery window still has caller failures: %+v %v", clean, err)
	}
}

func TestV7GateBF6PersistentCallerFailureFailsClosed(t *testing.T) {
	clk := newClock()
	h := &kubeHandle{ref: "kubernetes/episode-service", t: Target{ReplacementTimeoutSec: 8},
		deps: Deps{Now: clk.now, Sleep: clk.sleep},
		workloadSample: func(context.Context, time.Time, time.Time) (provider.Sample, error) {
			return provider.Sample{Exercised: 1, Affected: 1}, nil
		},
	}
	if removed, err := h.awaitWorkloadSettled(context.Background(), clk.now()); err == nil || !removed.IsZero() {
		t.Fatalf("persistent failure claimed removal %s: %v", removed, err)
	}
}

func TestV7F1RemovalUsesReplacementReadyTransition(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	h, err := w.resolver().Resolve(ctx, refKube)
	if err != nil {
		t.Fatal(err)
	}
	m := podCrashMutation("ep-v7/F-POD-CRASH")
	if _, err := h.Apply(ctx, m); err != nil {
		t.Fatal(err)
	}
	w.clk.advance(3 * time.Second)
	w.k.makeReplacementsReady()
	want := w.clk.now()
	w.clk.advance(4 * time.Minute)
	// Even in an episode, F1 is dated by the replacement, not a later
	// natural-workload settle sample at the recovery request.
	kh := h.(*kubeHandle)
	kh.workloadSample = func(context.Context, time.Time, time.Time) (provider.Sample, error) {
		t.Fatal("F1 attempted the F6 settle gate")
		return provider.Sample{}, nil
	}
	before, err := h.Inspect(ctx, m.Key)
	if err != nil || !before.ClearedAt.Equal(want) {
		t.Fatalf("pre-recovery clearing=%s err=%v want %s", before.ClearedAt, err, want)
	}
	if _, err := h.Revert(ctx, m.Key); err != nil {
		t.Fatal(err)
	}
	after, err := h.Inspect(ctx, m.Key)
	if err != nil || !after.ClearedAt.Equal(want) {
		t.Fatalf("removal=%s err=%v want ReadyAt %s", after.ClearedAt, err, want)
	}
}

func TestV7F1PreexistingReadySiblingIsNotReplacementCapacity(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	// This sibling already satisfied desired capacity before the crash.
	w.k.addPod("svc-a-sibling", true)
	w.clk.advance(time.Minute)
	h, err := w.resolver().Resolve(ctx, refKube)
	if err != nil {
		t.Fatal(err)
	}
	m := podCrashMutation("ep-v7-sibling/F-POD-CRASH")
	appliedAt := w.clk.now()
	if _, err := h.Apply(ctx, m); err != nil {
		t.Fatal(err)
	}
	in, err := h.Inspect(ctx, m.Key)
	if err != nil {
		t.Fatal(err)
	}
	if !in.ClearedAt.IsZero() {
		t.Fatalf("preexisting sibling produced clearing %s before fault start %s", in.ClearedAt, appliedAt)
	}

	w.clk.advance(3 * time.Second)
	w.k.makeReplacementsReady()
	want := w.clk.now()
	in, err = h.Inspect(ctx, m.Key)
	if err != nil {
		t.Fatal(err)
	}
	if !in.ClearedAt.Equal(want) || in.ClearedAt.Before(appliedAt) {
		t.Fatalf("clearing=%s want post-crash replacement ReadyAt %s", in.ClearedAt, want)
	}
	if _, err := h.Revert(ctx, m.Key); err != nil {
		t.Fatal(err)
	}
	after, err := h.Inspect(ctx, m.Key)
	if err != nil || after.Presence != provider.Absent || !after.ClearedAt.Equal(want) {
		t.Fatalf("recovery did not retain actual restoration time: %+v err=%v", after, err)
	}
}
