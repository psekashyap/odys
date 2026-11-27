package fault

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

// CP6: a fresh controller process opens the durable filesystem journal,
// discovers the fault the previous process left ACTIVE with its exact
// recovery intent and absolute deadline, and drives it through the unchanged
// CP3 reconciliation to RECOVERY_VERIFIED.
func TestFilesystemJournalRestartContinuesThroughReconciliation(t *testing.T) {
	ctx := testCtx(t)
	w := testWorld(t, ControllerReconcile, flawNone)
	dir := t.TempDir()

	first, err := controlstate.NewFSStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The contract suite's historyStore decorator does not expose the
	// store's ownership, so this test process owns the journal itself (CP7).
	firstOwner, err := first.AcquireOwnership()
	if err != nil {
		t.Fatal(err)
	}
	w.journal = &historyStore{Store: first}
	p := testProcess(t, w)
	ph, err := w.providerHandle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	active, err := p.ctrl.Inject(ctx, p.res, w.spec, ph)
	if err != nil || active.State != episode.FaultActive {
		t.Fatalf("inject: %+v, %v", active, err)
	}

	// The injecting process is gone (its journal ownership with it): a new
	// store instance, a new controller, a new actuator.
	if err := firstOwner.Release(); err != nil {
		t.Fatal(err)
	}
	second, err := controlstate.NewFSStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	secondOwner, err := second.AcquireOwnership()
	if err != nil {
		t.Fatal(err)
	}
	defer secondOwner.Release()
	w.journal = &historyStore{Store: second}
	found, err := second.List(ctx)
	if err != nil || len(found) != 1 {
		t.Fatalf("discovery: %+v, %v", found, err)
	}
	rec := found[0]
	if rec.State != episode.FaultActive || rec.RecoveryIntent != controlstate.IntentControllerRecover ||
		!rec.Deadline.Equal(active.Deadline) || !rec.RecoveryDeadline.Equal(active.RecoveryDeadline) {
		t.Fatalf("discovered %+v, injected %+v", rec, active)
	}

	fresh := testProcess(t, w)
	w.clock.Advance(contractFaultTTL)
	if _, err := fresh.ctrl.Resume(ctx); err != nil {
		t.Fatalf("resume: %v", err)
	}
	final, err := w.verifyToCompletion(ctx, fresh.ctrl)
	if err != nil {
		t.Fatal(err)
	}
	if final.Version <= active.Version || !final.Deadline.Equal(active.Deadline) {
		t.Fatalf("final %+v", final)
	}
	if err := w.expectPresent(0); err != nil {
		t.Fatal(err)
	}
}
