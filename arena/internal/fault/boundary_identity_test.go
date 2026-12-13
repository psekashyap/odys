package fault

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

// An Apply that lands on the target but whose answer is lost (an
// error, or a non-APPLIED status such as the base actuator's answer to
// ErrUnreachable) carries no trusted mutation-boundary identity. An earlier
// version settled
// it APPLIED with no identity and no known bit, the shape of a legacy
// record, so a replacement of the mutated instance came out as an ordinary
// removal and recovery.

var errV7ApplyResponseLost = errors.New("apply response lost")

// v7AmbiguousApply lets the mutation land, then answers with result/err
// instead of the actuator's own answer. unreachable, when set, makes the
// target unobservable for the rest of Inject.
type v7AmbiguousApply struct {
	Actuator
	result      InjectionResult
	err         error
	unreachable func()
}

func (a v7AmbiguousApply) InjectAtBoundary(ctx context.Context, h FaultHandle) (InjectionResult, error) {
	_, _ = a.Actuator.(BoundaryActuator).InjectAtBoundary(ctx, h)
	if a.unreachable != nil {
		a.unreachable()
	}

	return a.result, a.err
}

var v7AmbiguousApplies = map[string]v7AmbiguousApply{
	"error":              {err: errV7ApplyResponseLost},
	"unreachable":        {result: InjectionResult{Status: episode.ActuationUnverifiable}},
	"claims not applied": {result: InjectionResult{Status: episode.ActuationNotApplied}},
	// A non-APPLIED answer's identity is not a mutation-boundary identity,
	// even when it claims to be one.
	"unverifiable with a claimed identity": {result: InjectionResult{Status: episode.ActuationUnverifiable, TargetIdentity: "instance-0", TargetIdentityKnown: true}},
	"error with a claimed identity":        {result: InjectionResult{Status: episode.ActuationApplied, TargetIdentity: "instance-0", TargetIdentityKnown: true}, err: errV7ApplyResponseLost},
}

func injectAmbiguously(t *testing.T, w *contractWorld, p *contractProcess, amb v7AmbiguousApply) controlstate.Record {
	t.Helper()
	ctx := testCtx(t)
	resolved := p.res
	amb.Actuator = resolved.act
	resolved.act = amb
	ph, err := w.providerHandle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := p.ctrl.Inject(ctx, resolved, w.spec, ph)
	if !errors.Is(err, amb.err) {
		t.Fatalf("inject error %v, want the original Apply error %v", err, amb.err)
	}
	if got := w.counters().Present; got != 1 {
		t.Fatalf("setup: the mutation did not land (%d present)", got)
	}

	return rec
}

func requireUnverifiableActuation(t *testing.T, rec controlstate.Record) {
	t.Helper()
	if rec.State != episode.FaultActive {
		t.Fatalf("state %s, want ACTIVE: a mutation that may have landed is recovery's to remove", rec.State)
	}
	if rec.Actuation != episode.ActuationUnverifiable || rec.TargetIdentity != "" || rec.TargetIdentityKnown {
		t.Fatalf("ambiguous Apply settled actuation=%s identity=%q known=%v, want UNVERIFIABLE/\"\"/false",
			rec.Actuation, rec.TargetIdentity, rec.TargetIdentityKnown)
	}
}

func reconcileToTerminal(t *testing.T, w *contractWorld, p *contractProcess) controlstate.Record {
	t.Helper()
	ctx := testCtx(t)
	w.clock.Set(w.spec.Deadline.Add(time.Second))
	var rec controlstate.Record
	for i := 0; i < 4; i++ {
		var err error
		if rec, err = p.ctrl.Reconcile(ctx, w.key()); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		w.clock.Set(w.clock.Now().Add(time.Minute))
		w.target.Exercise(contractTargetRef, 10)
	}

	return rec
}

func requireFailedClosed(t *testing.T, rec controlstate.Record) {
	t.Helper()
	if rec.State != episode.FaultRecoveryFailed || rec.Recovery != episode.RecoveryUnverifiable {
		t.Fatalf("state=%s recovery=%s failure=%s actuation=%s: identity continuity was never established, want RECOVERY_FAILED/UNVERIFIABLE",
			rec.State, rec.Recovery, rec.RecoveryFailure, rec.Actuation)
	}
	if rec.RecoveryFailure != controlstate.RecoveryFailureTargetReplaced {
		t.Fatalf("recovery failure %s, want %s", rec.RecoveryFailure, controlstate.RecoveryFailureTargetReplaced)
	}
}

// 1. The control: a trusted boundary identity keeps the ordinary lifecycle.
func TestR3TrustedBoundaryIdentityRecoversNormally(t *testing.T) {
	w, p := replacementWorld(t)
	rec := injectForReplacement(t, w, p)
	if rec.Actuation != episode.ActuationApplied || !rec.TargetIdentityKnown {
		t.Fatalf("trusted Apply settled %+v", rec)
	}
	rec = reconcileToTerminal(t, w, p)
	if rec.State != episode.FaultRecoveryVerified {
		t.Fatalf("state %s, want RECOVERY_VERIFIED on a stable target", rec.State)
	}
}

// 2, 3, 4. A lost or non-APPLIED answer after a mutation that landed is
// UNVERIFIABLE, and a replacement of the mutated instance is never a
// recovery.
func TestR3AmbiguousApplyThenReplacementFailsClosed(t *testing.T) {
	for name, amb := range v7AmbiguousApplies {
		amb := amb
		t.Run(name, func(t *testing.T) {
			w, p := replacementWorld(t)
			requireUnverifiableActuation(t, injectAmbiguously(t, w, p, amb))

			w.target.ReplaceInstance(contractTargetRef)
			w.target.Exercise(contractTargetRef, 10)
			requireFailedClosed(t, reconcileToTerminal(t, w, p))
		})
	}
}

// Without a boundary identity even a stable target cannot prove continuity:
// no ordinary recovery conclusion is drawn, and the controller still asks
// the target to remove the mutation.
func TestR3AmbiguousApplyOnStableTargetStillFailsClosedAndRemoves(t *testing.T) {
	for name, amb := range v7AmbiguousApplies {
		amb := amb
		t.Run(name, func(t *testing.T) {
			w, p := replacementWorld(t)
			requireUnverifiableActuation(t, injectAmbiguously(t, w, p, amb))

			requireFailedClosed(t, reconcileToTerminal(t, w, p))
			if c := w.counters(); c.Present != 0 || c.Reverted != 1 {
				t.Fatalf("recovery did not remove the mutation: %+v", c)
			}
		})
	}
}

// 5. Operational cleanup of a terminal ambiguous record still attempts the
// removal, is idempotent, reports that absence on the mutated instance is
// unverifiable, and never rewrites the scientific verdict.
func TestR3AmbiguousApplyCleanupRemovesWithoutRewritingVerdict(t *testing.T) {
	w, p := replacementWorld(t)
	ctx := testCtx(t)
	requireUnverifiableActuation(t, injectAmbiguously(t, w, p, v7AmbiguousApply{err: errV7ApplyResponseLost}))

	// Recovery cannot remove the mutation, so it is still there when the
	// record goes terminal.
	original := p.ctrl.resolve
	p.ctrl.resolve = func(id string) (Resolved, error) {
		resolved, err := original(id)
		resolved.act = v7FailRecovery{Actuator: resolved.act}
		return resolved, err
	}
	verdict := reconcileToTerminal(t, w, p)
	requireFailedClosed(t, verdict)
	if got := w.counters().Present; got != 1 {
		t.Fatalf("setup: %d mutation(s) present", got)
	}

	p.ctrl.resolve = original
	for i := 0; i < 2; i++ {
		if err := p.ctrl.Cleanup(ctx); err == nil {
			t.Fatal("cleanup claimed a verified absence on an instance whose identity was never known")
		}
		if got := w.counters().Present; got != 0 {
			t.Fatalf("cleanup did not remove the mutation: %d present", got)
		}
		after, err := w.store.Get(ctx, w.key())
		if err != nil {
			t.Fatal(err)
		}
		if after.State != verdict.State || after.Recovery != verdict.Recovery || after.RecoveryFailure != verdict.RecoveryFailure {
			t.Fatalf("cleanup rewrote the scientific verdict: %+v", after)
		}
	}
}

// When the target cannot even be observed after an ambiguous Apply, nobody
// knows whether it is instance-bound: the actuation is UNVERIFIABLE with no
// known identity rather than a known-empty (durable) one.
func TestR3AmbiguousApplyWithUnobservableTargetFailsClosed(t *testing.T) {
	w, p := replacementWorld(t)
	amb := v7AmbiguousApply{err: errV7ApplyResponseLost, unreachable: func() { w.target.SetReachable(contractTargetRef, false) }}
	requireUnverifiableActuation(t, injectAmbiguously(t, w, p, amb))
	w.target.SetReachable(contractTargetRef, true)

	w.target.ReplaceInstance(contractTargetRef)
	requireFailedClosed(t, reconcileToTerminal(t, w, p))
}

// The same rule on the restart path: a controller that finds a PREPARED
// record and cannot observe the target must not settle a known-empty
// identity, which would disable replacement detection for good.
func TestR3RestartWithUnobservableTargetFailsClosed(t *testing.T) {
	w, p := replacementWorld(t)
	ctx := testCtx(t)
	ph, err := w.providerHandle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h, err := p.act.Prepare(ctx, w.spec, ph)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.journal.Create(ctx, journalRecord(h, "", w.clock.Now(), contractRecoveryGrace)); err != nil {
		t.Fatal(err)
	}
	// The vanished process's Apply landed after it journaled PREPARED.
	if _, err := p.act.(BoundaryActuator).InjectAtBoundary(ctx, h); err != nil {
		t.Fatal(err)
	}

	w.target.SetReachable(contractTargetRef, false)
	restarted := testProcess(t, w)
	rec, err := restarted.ctrl.Reconcile(ctx, w.key())
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	requireUnverifiableActuation(t, rec)
	w.target.SetReachable(contractTargetRef, true)

	w.target.ReplaceInstance(contractTargetRef)
	requireFailedClosed(t, reconcileToTerminal(t, w, restarted))
}

// The rule is not over-generalized: a target that names no instance (its
// mutation outlives any one, such as a Deployment annotation) proves that by
// answering, and an ambiguous Apply on it keeps the ordinary lifecycle.
func TestR3AmbiguousApplyOnDurableTargetIsUnaffected(t *testing.T) {
	w := testWorld(t, ControllerReconcile, flaw(""))
	p := testProcess(t, w)
	rec := injectAmbiguously(t, w, p, v7AmbiguousApply{err: errV7ApplyResponseLost})
	if rec.State != episode.FaultActive || rec.Actuation != episode.ActuationApplied || rec.TargetIdentity != "" || !rec.TargetIdentityKnown {
		t.Fatalf("durable target settled actuation=%s identity=%q known=%v, want APPLIED/\"\"/true",
			rec.Actuation, rec.TargetIdentity, rec.TargetIdentityKnown)
	}
	rec = reconcileToTerminal(t, w, p)
	if rec.State != episode.FaultRecoveryVerified {
		t.Fatalf("state %s, want RECOVERY_VERIFIED for a durable target", rec.State)
	}
}

func TestR3WithoutBoundaryIdentity(t *testing.T) {
	const (
		applied      = episode.ActuationApplied
		notApplied   = episode.ActuationNotApplied
		unverifiable = episode.ActuationUnverifiable
	)
	for name, tc := range map[string]struct {
		claimed, observed episode.ActuationStatus
		identity          string
		want              episode.ActuationStatus
		known             bool
	}{
		"durable target answers":         {applied, applied, "", applied, true},
		"durable target, not applied":    {notApplied, notApplied, "", notApplied, true},
		"instance-bound target answers":  {applied, applied, "instance-0", unverifiable, false},
		"instance-bound, not applied":    {notApplied, notApplied, "instance-0", notApplied, false},
		"target cannot be observed":      {applied, unverifiable, "", unverifiable, false},
		"unobserved, claimed unverified": {unverifiable, unverifiable, "", unverifiable, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, known := withoutBoundaryIdentity(tc.claimed, tc.observed, tc.identity)
			if got != tc.want || known != tc.known {
				t.Fatalf("got %s/%v, want %s/%v", got, known, tc.want, tc.known)
			}
		})
	}
}
