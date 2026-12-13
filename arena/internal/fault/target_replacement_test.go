package fault

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

type v7ReplaceAfterInject struct {
	Actuator
	replace func()
}

func (a v7ReplaceAfterInject) Inject(ctx context.Context, h FaultHandle) (episode.ActuationStatus, error) {
	status, err := a.Actuator.Inject(ctx, h)
	a.replace()

	return status, err
}

type v7MissingBoundaryIdentity struct{ Actuator }

func (a v7MissingBoundaryIdentity) InjectAtBoundary(ctx context.Context, h FaultHandle) (InjectionResult, error) {
	boundary := a.Actuator.(BoundaryActuator)
	result, err := boundary.InjectAtBoundary(ctx, h)
	result.TargetIdentity = ""
	result.TargetIdentityKnown = false

	return result, err
}

type v7FailRecovery struct{ Actuator }

func (a v7FailRecovery) Recover(context.Context, FaultHandle) error {
	return context.DeadlineExceeded
}

// A runtime intervention lives inside one target process. When
// that process is replaced, the mutation goes with it and the replacement
// knows nothing about it. An earlier version read the replacement's "no such mutation" as a
// removal and its healthy traffic as a recovery, so a fault whose target was
// replaced under it came out NOT_OBSERVED/RECOVERED. Lost target identity is
// an absence of evidence, and must be reported as UNVERIFIABLE.

func replacementWorld(t *testing.T) (*contractWorld, *contractProcess) {
	t.Helper()
	w := testWorld(t, ControllerReconcile, flaw(""))
	w.target.SetInstance(contractTargetRef, "instance-0")
	p := testProcess(t, w)

	return w, p
}

func injectForReplacement(t *testing.T, w *contractWorld, p *contractProcess) controlstate.Record {
	t.Helper()
	ctx := testCtx(t)
	ph, err := w.providerHandle(ctx)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	rec, err := p.ctrl.Inject(ctx, p.res, w.spec, ph)
	if err != nil {
		t.Fatalf("inject: %v", err)
	}
	if rec.State != episode.FaultActive {
		t.Fatalf("record state %s, want ACTIVE", rec.State)
	}
	if rec.TargetIdentity != "instance-0" {
		t.Fatalf("the journal did not record the target instance: %q", rec.TargetIdentity)
	}

	return rec
}

func TestReplacedTargetIsUnverifiableNotRecovered(t *testing.T) {
	w, p := replacementWorld(t)
	ctx := testCtx(t)
	injectForReplacement(t, w, p)

	// The target's process is replaced: its mutation is gone with it, and
	// the new instance serves happily.
	w.target.ReplaceInstance(contractTargetRef)
	w.target.Exercise(contractTargetRef, 10)
	w.clock.Set(w.spec.Deadline.Add(time.Second))

	rec, err := p.ctrl.Reconcile(ctx, w.key())
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if rec.State != episode.FaultRecoveryFailed {
		t.Fatalf("state %s, want RECOVERY_FAILED after the target was replaced", rec.State)
	}
	if rec.Recovery != episode.RecoveryUnverifiable {
		t.Fatalf("recovery %s, want UNVERIFIABLE (V6 reported RECOVERED here)", rec.Recovery)
	}
	if !rec.RemovedAt.IsZero() {
		t.Fatalf("a removal instant was recorded for a fault nobody removed: %s", rec.RemovedAt)
	}
}

func TestInjectionBoundaryReplacementCannotBeRecordedAsTheMutatedInstance(t *testing.T) {
	w, p := replacementWorld(t)
	ctx := testCtx(t)
	resolved := p.res
	resolved.act = v7ReplaceAfterInject{Actuator: resolved.act, replace: func() { w.target.ReplaceInstance(contractTargetRef) }}
	ph, err := w.providerHandle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := p.ctrl.Inject(ctx, resolved, w.spec, ph)
	if err != nil {
		t.Fatal(err)
	}
	if rec.TargetIdentity == "instance-1" || rec.TargetIdentityKnown {
		t.Fatalf("post-injection replacement was recorded as mutation-boundary identity: %+v", rec)
	}
	w.clock.Set(w.spec.Deadline.Add(time.Second))
	rec, err = p.ctrl.Reconcile(ctx, w.key())
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != episode.FaultRecoveryFailed || rec.Recovery != episode.RecoveryUnverifiable {
		t.Fatalf("replacement accepted as ordinary recovery: %+v", rec)
	}
}

func TestMissingMutationBoundaryIdentityFailsClosed(t *testing.T) {
	w, p := replacementWorld(t)
	ctx := testCtx(t)
	resolved := p.res
	resolved.act = v7MissingBoundaryIdentity{Actuator: resolved.act}
	ph, err := w.providerHandle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := p.ctrl.Inject(ctx, resolved, w.spec, ph)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Actuation != episode.ActuationUnverifiable || rec.TargetIdentityKnown {
		t.Fatalf("missing Apply identity was accepted: %+v", rec)
	}
	w.clock.Set(w.spec.Deadline.Add(time.Second))
	rec, err = p.ctrl.Reconcile(ctx, w.key())
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != episode.FaultRecoveryFailed {
		t.Fatalf("state=%s want RECOVERY_FAILED", rec.State)
	}
}

func TestTerminalRecoveryFailureRetainsOperationalCleanup(t *testing.T) {
	w, p := replacementWorld(t)
	ctx := testCtx(t)
	injectForReplacement(t, w, p)
	original := p.ctrl.resolve
	p.ctrl.resolve = func(id string) (Resolved, error) {
		resolved, err := original(id)
		resolved.act = v7FailRecovery{Actuator: resolved.act}
		return resolved, err
	}
	w.clock.Set(w.spec.Deadline.Add(10 * time.Minute))
	rec, err := p.ctrl.Reconcile(ctx, w.key())
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != episode.FaultRecoveryFailed {
		t.Fatalf("setup state=%s", rec.State)
	}
	originalFailure := rec.RecoveryFailure

	p.ctrl.resolve = original
	if err := p.ctrl.Cleanup(ctx); err != nil {
		t.Fatalf("terminal cleanup: %v", err)
	}
	if got := w.counters().Present; got != 0 {
		t.Fatalf("cleanup left %d mutation(s)", got)
	}
	after, err := w.store.Get(ctx, w.key())
	if err != nil {
		t.Fatal(err)
	}
	if after.State != episode.FaultRecoveryFailed || after.Recovery != episode.RecoveryUnverifiable || after.RecoveryFailure != originalFailure {
		t.Fatalf("operational cleanup rewrote scientific verdict: %+v", after)
	}
}

func TestTerminalCleanupFailurePreservesBothDiagnoses(t *testing.T) {
	w, p := replacementWorld(t)
	ctx := testCtx(t)
	injectForReplacement(t, w, p)
	original := p.ctrl.resolve
	p.ctrl.resolve = func(id string) (Resolved, error) {
		resolved, err := original(id)
		resolved.act = v7FailRecovery{Actuator: resolved.act}
		return resolved, err
	}
	w.clock.Set(w.spec.Deadline.Add(10 * time.Minute))
	rec, err := p.ctrl.Reconcile(ctx, w.key())
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != episode.FaultRecoveryFailed {
		t.Fatalf("setup state=%s", rec.State)
	}
	originalFailure := rec.RecoveryFailure
	if originalFailure == "" {
		t.Fatal("terminal recovery failure has no retained diagnosis")
	}
	cleanupErr := p.ctrl.Cleanup(ctx)
	if cleanupErr == nil || !errors.Is(cleanupErr, context.DeadlineExceeded) {
		t.Fatalf("cleanup failure not surfaced: %v", cleanupErr)
	}
	after, err := w.store.Get(ctx, w.key())
	if err != nil {
		t.Fatal(err)
	}
	if after.State != episode.FaultRecoveryFailed || after.Recovery != episode.RecoveryUnverifiable || after.RecoveryFailure != originalFailure {
		t.Fatalf("original recovery failure was erased: %+v", after)
	}
	if got := w.counters().Present; got != 1 {
		t.Fatalf("failed cleanup unexpectedly changed mutation count to %d", got)
	}
}

func TestStableTargetStillRecoversNormally(t *testing.T) {
	// The control for the test above: the same world, no replacement.
	w, p := replacementWorld(t)
	ctx := testCtx(t)
	injectForReplacement(t, w, p)

	w.target.Exercise(contractTargetRef, 10)
	w.clock.Set(w.spec.Deadline.Add(time.Second))

	rec, err := p.ctrl.Reconcile(ctx, w.key())
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if rec.State != episode.FaultRemoved && rec.State != episode.FaultRecoveryVerified {
		t.Fatalf("state %s, want the fault removed on a stable target", rec.State)
	}
	if rec.RemovedAt.IsZero() {
		t.Fatal("a removed fault has no removal instant")
	}
}

// TestTargetsWithoutAnIdentityAreUnaffected keeps the rule narrow: a target
// whose mutation outlives any one instance (a Deployment annotation) reports
// no identity, and nothing about its lifecycle changes.
func TestTargetsWithoutAnIdentityAreUnaffected(t *testing.T) {
	w := testWorld(t, ControllerReconcile, flaw(""))
	p := testProcess(t, w)
	ctx := testCtx(t)

	ph, err := w.providerHandle(ctx)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	rec, err := p.ctrl.Inject(ctx, p.res, w.spec, ph)
	if err != nil {
		t.Fatalf("inject: %v", err)
	}
	if rec.TargetIdentity != "" {
		t.Fatalf("identity %q recorded for a target that reports none", rec.TargetIdentity)
	}
	w.target.Exercise(contractTargetRef, 10)
	w.clock.Set(w.spec.Deadline.Add(time.Second))

	rec, err = p.ctrl.Reconcile(ctx, w.key())
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if rec.State == episode.FaultRecoveryFailed {
		t.Fatal("a target that reports no identity was treated as replaced")
	}
}

func TestReplacedFlagDistinguishesMissingIdentities(t *testing.T) {
	for name, tc := range map[string]struct {
		journaled, observed string
		want                bool
	}{
		"same instance":         {"a", "a", false},
		"different instance":    {"a", "b", true},
		"target reports none":   {"a", "", false},
		"nothing was journaled": {"", "b", false},
		"neither":               {"", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			got := replaced(controlstate.Record{TargetIdentity: tc.journaled}, tc.observed)
			if got != tc.want {
				t.Fatalf("replaced=%v want %v", got, tc.want)
			}
		})
	}
}
