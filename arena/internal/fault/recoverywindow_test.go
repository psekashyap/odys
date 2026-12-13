package fault

import (
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

// Regression test. With a clock that moves while the controller works (a
// wall clock across journal writes), the Reconcile pass that records REMOVED
// used to continue straight into VerifyRecovery over [removed, now): a window
// as long as the journal write. Recovery traffic that had not yet arrived
// made that a false RECOVERY_NOT_OBSERVED. The pass must stop at REMOVED and
// verification must cover the window the caller actually waited.
func TestRecoveryIsNotVerifiedInTheRemovalPass(t *testing.T) {
	for _, mode := range []RecoveryMode{ControllerReconcile, TargetNativeTTL, ExternalLeaseTTL} {
		mode := mode
		t.Run(string(mode), func(t *testing.T) {
			ctx := testCtx(t)
			w := testWorld(t, mode, flawNone)
			if _, err := w.injectActive(ctx); err != nil {
				t.Fatal(err)
			}

			p := testProcess(t, w)
			ticking := func() time.Time {
				w.clock.Advance(time.Millisecond)

				return w.clock.Now()
			}
			reg := NewRegistry()
			desc := w.s.Descriptor
			desc.Qualification = ContractVerified
			if err := reg.Register(desc, p.act); err != nil {
				t.Fatal(err)
			}
			ctrl, err := NewController(ControllerConfig{
				Store: w.journal, Resolve: reg.ResolveForQualification, Now: ticking, RecoveryGrace: contractRecoveryGrace,
			})
			if err != nil {
				t.Fatal(err)
			}

			if _, err := ctrl.RequestRecovery(ctx, w.key()); err != nil {
				t.Fatal(err)
			}
			w.clock.Set(w.spec.Deadline)
			w.target.ExpireLeases()
			removed := mustReconcile(t, ctx, ctrl, w.key(), episode.FaultRemoved)

			w.target.Exercise(contractTargetRef, 5)
			w.clock.Advance(time.Second)
			verified := mustReconcile(t, ctx, ctrl, w.key(), episode.FaultRecoveryVerified)
			if verified.Recovery != episode.RecoveryRecovered {
				t.Fatalf("recovery %s, want RECOVERED", verified.Recovery)
			}
			if got := verified.LastProgressAt.Sub(removed.RemovedAt); got < time.Second {
				t.Fatalf("verified %v after removal, want the full 1s window", got)
			}
		})
	}
}

// The same over the durable journal: the REMOVED record is on disk (read back by
// an independent observer) when the removal pass returns; verification only
// happens on a later pass, over the window that actually elapsed.
func TestRemovedIsDurableBeforeVerificationOverTheFSJournal(t *testing.T) {
	for _, mode := range []RecoveryMode{ControllerReconcile, TargetNativeTTL, ExternalLeaseTTL} {
		mode := mode
		t.Run(string(mode), func(t *testing.T) {
			ctx := testCtx(t)
			w := testWorld(t, mode, flawNone)
			root := t.TempDir()
			journal, err := controlstate.NewFSStore(root, nil)
			if err != nil {
				t.Fatal(err)
			}
			act := w.s.NewActuator(ContractEnv{Resolver: w.target, Now: w.clock.Now})
			reg := NewRegistry()
			desc := w.s.Descriptor
			desc.Qualification = ContractVerified
			if err := reg.Register(desc, act); err != nil {
				t.Fatal(err)
			}
			res, err := reg.ResolveForQualification(desc.ID)
			if err != nil {
				t.Fatal(err)
			}
			ticking := func() time.Time {
				w.clock.Advance(time.Millisecond)

				return w.clock.Now()
			}
			ctrl, err := NewController(ControllerConfig{Store: journal, Resolve: reg.ResolveForQualification, Now: ticking, RecoveryGrace: contractRecoveryGrace})
			if err != nil {
				t.Fatal(err)
			}
			defer ctrl.Close()
			ph, err := w.target.Resolve(ctx, contractTargetRef)
			if err != nil {
				t.Fatal(err)
			}
			if rec, err := ctrl.Inject(ctx, res, w.spec, ph); err != nil || rec.State != episode.FaultActive {
				t.Fatalf("inject: %v %s", err, rec.State)
			}
			if _, err := ctrl.RequestRecovery(ctx, w.key()); err != nil {
				t.Fatal(err)
			}
			w.clock.Set(w.spec.Deadline)
			w.target.ExpireLeases()
			removed := mustReconcile(t, ctx, ctrl, w.key(), episode.FaultRemoved)

			onDisk, err := controlstate.ReadFSJournal(ctx, root, nil)
			if err != nil || len(onDisk) != 1 || onDisk[0].State != episode.FaultRemoved || !onDisk[0].RemovedAt.Equal(removed.RemovedAt) {
				t.Fatalf("durable journal after the removal pass: %+v %v", onDisk, err)
			}
			if onDisk[0].Recovery != "" {
				t.Fatalf("a recovery outcome was recorded in the removal pass: %s", onDisk[0].Recovery)
			}

			w.target.Exercise(contractTargetRef, 5)
			w.clock.Advance(time.Second)
			verified := mustReconcile(t, ctx, ctrl, w.key(), episode.FaultRecoveryVerified)
			if verified.Recovery != episode.RecoveryRecovered {
				t.Fatalf("recovery %s, want RECOVERED (no premature RECOVERY_NOT_OBSERVED)", verified.Recovery)
			}
			if got := verified.LastProgressAt.Sub(removed.RemovedAt); got < time.Second {
				t.Fatalf("verified %v after removal, want the full 1s window", got)
			}
		})
	}
}
