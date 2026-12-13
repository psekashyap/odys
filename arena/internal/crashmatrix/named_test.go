package crashmatrix

import (
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// One actuator per frozen RecoveryMode.
var modeSubjects = []string{actuator.ActuatorPodCrash, actuator.ActuatorRedisLatency, leaseActuatorID}

func countOps(plan *crashPlan, op string) int {
	n := 0
	for _, e := range strings.Split(plan.String(), "\n  ") {
		if strings.HasPrefix(e, op+" ") {
			n++
		}
	}

	return n
}

// Crash points named by journal progress, for all three modes, with process
// crash and power loss: the target acted and the journal did not advance.
//   - ACTIVE:              Apply landed, PREPARED is all the journal has.
//   - REMOVED:             Recover landed (CONTROLLER_RECONCILE) or the target
//     / lease cleared it (TTL modes), RECOVERY_REQUESTED is all it has.
//   - RECOVERY_VERIFIED:   removal journaled, verification not.
//
// A fresh owning controller never applies again, repeats recovery only where
// idempotent, verifies, and reaches RECOVERY_VERIFIED/RECOVERED.
func TestCrashWhereTargetActedButJournalDidNot(t *testing.T) {
	for _, state := range []episode.FaultState{episode.FaultActive, episode.FaultRemoved, episode.FaultRecoveryVerified} {
		for _, id := range modeSubjects {
			for _, sc := range []scenario{{}, {powerLoss: true}} {
				state, id, sc := state, id, sc
				t.Run(string(state)+"/"+id+"/"+sc.String(), func(t *testing.T) {
					ctx := ctxT(t)
					s := subjectByID(t, id)
					h := newHarness(t, "ep-cp7-named", ownTarget(s))
					fc := h.faults[0]
					a := h.mustOpen(newPlan(0))
					a.store.crashBefore = state
					_ = a.runOriginal(ctx)
					if !a.plan.isDead() {
						t.Fatalf("no crash before %s:\n  %s", state, a.plan)
					}
					a.exit()
					landed, reverted := h.world.counts(fc.spec.IdempotencyKey)
					if landed != 1 {
						t.Fatalf("landed %d before the crash", landed)
					}
					wantReverts := 0
					if s.mode == fault.ControllerReconcile && state != episode.FaultActive {
						wantReverts = 1 // Recover landed before the crash
					}
					if reverted != wantReverts {
						t.Fatalf("reverted %d before the crash, want %d", reverted, wantReverts)
					}

					h.restart(sc)
					if err := h.checkDurable(ctx, a); err != nil {
						t.Fatal(err)
					}
					cPlan := newPlan(0)
					c := h.mustOpen(cPlan)
					if err := c.resumeAndComplete(ctx, false); err != nil {
						t.Fatal(err)
					}
					if n := countOps(cPlan, "APPLY"); n != 0 {
						t.Fatalf("fresh controller applied %d times", n)
					}
					if s.mode != fault.ControllerReconcile && countOps(cPlan, "REVERT") != 0 {
						t.Fatalf("fresh controller removed a %s fault", s.mode)
					}
					if _, reverted := h.world.counts(fc.spec.IdempotencyKey); s.mode == fault.ControllerReconcile && reverted != 1 {
						t.Fatalf("mutation removed %d times", reverted)
					}
					if err := h.checkFinal(ctx, sc); err != nil {
						t.Fatal(err)
					}
				})
			}
		}
	}
}

// The three frozen recovery modes when the controller disappears while the
// fault is ACTIVE:
//   - TARGET_NATIVE_TTL: the target clears itself at the deadline;
//   - EXTERNAL_LEASE_TTL: lease expiry clears it;
//   - CONTROLLER_RECONCILE: the mutation stays until a controller acts.
//
// A fresh controller reads the durable intent, never applies again, and
// removes the fault itself only in CONTROLLER_RECONCILE.
func TestRecoveryModesWhenControllerDisappears(t *testing.T) {
	for _, id := range modeSubjects {
		id := id
		t.Run(id, func(t *testing.T) {
			ctx := ctxT(t)
			s := subjectByID(t, id)
			h := newHarness(t, "ep-cp7-modes", ownTarget(s))
			fc := h.faults[0]
			a := h.mustOpen(newPlan(0))
			rec, err := a.inject(ctx, fc)
			if err != nil || rec.State != episode.FaultActive {
				t.Fatalf("inject: %+v %v", rec, err)
			}
			a.exit() // the controller disappears

			h.clock.SetAtLeast(fc.spec.Deadline)
			h.world.expireLeases() // the external lease holder keeps running
			present := h.world.present(t, fc.ref, fc.spec.IdempotencyKey)
			if present != (s.mode == fault.ControllerReconcile) {
				t.Fatalf("%s: present=%v at the deadline with no controller", s.mode, present)
			}
			intent, _ := controlstate.IntentFor(s.mode)
			if got := h.mustRecord(ctx, fc); got.RecoveryIntent != intent || got.State != episode.FaultActive {
				t.Fatalf("durable intent %s state %s", got.RecoveryIntent, got.State)
			}

			cPlan := newPlan(0)
			c := h.mustOpen(cPlan)
			if err := c.resumeAndComplete(ctx, false); err != nil {
				t.Fatal(err)
			}
			wantReverts := 0
			if s.mode == fault.ControllerReconcile {
				wantReverts = 1
			}
			if countOps(cPlan, "APPLY") != 0 || countOps(cPlan, "REVERT") != wantReverts {
				t.Fatalf("fresh controller effects:\n  %s", cPlan)
			}
			if err := h.checkFinal(ctx, scenario{}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Overlapping faults are independent: each has its own record and its own
// idempotency key (two share one target); while fault A's recovery is held in
// flight, unrelated faults inject, recover and verify; a duplicate on A and a
// stale CAS on A are refused without touching any other record. Nothing
// serialises the episode globally.
func TestOverlappingFaultsAreIndependent(t *testing.T) {
	ctx := ctxT(t)
	shared := provider.Ref("target/arena-node")
	h := newHarness(t, "ep-cp7-overlap",
		ownTarget(subjectByID(t, actuator.ActuatorPodCrash)), // A: CONTROLLER_RECONCILE
		ownTarget(subjectByID(t, actuator.ActuatorRedisLatency)),
		ownTarget(subjectByID(t, leaseActuatorID)),
		on(subjectByID(t, actuator.ActuatorServiceLatency), shared),
		on(subjectByID(t, actuator.ActuatorErrorRate), shared),
	)
	p := h.mustOpen(newPlan(0))
	for _, fc := range h.faults {
		rec, err := p.inject(ctx, fc)
		if err != nil || rec.State != episode.FaultActive || rec.Version != 2 {
			t.Fatalf("%s: %+v %v", fc.s.id, rec, err)
		}
	}
	a, others := h.faults[0], h.faults[1:]
	h.clock.SetAtLeast(a.spec.Deadline)
	h.world.expireLeases()
	if _, err := p.ctrl.RequestRecovery(ctx, a.key()); err != nil {
		t.Fatal(err)
	}

	// Hold A's Recover in flight.
	g := h.world.holdNext("REVERT", a.ref)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = p.ctrl.Reconcile(ctx, a.key())
	}()
	<-g.entered
	aHeld := h.mustRecord(ctx, a)

	// A duplicate on A is refused and touches nothing.
	if _, err := p.inject(ctx, a); !errors.Is(err, fault.ErrInFlight) {
		t.Fatalf("duplicate inject on A: %v", err)
	}
	// A stale CAS on A fails typed and corrupts nothing.
	stale := aHeld
	stale.Version--
	if _, err := p.store.CompareAndSwap(ctx, stale); !errors.Is(err, controlstate.ErrVersionConflict) {
		t.Fatalf("stale CAS on A: %v", err)
	}
	// Meanwhile every unrelated fault recovers and verifies. Traffic keeps
	// reaching every target, A's included (A's mutation is still in place).
	for round := 0; round < 20; round++ {
		for _, fc := range others {
			if _, err := p.step(ctx, fc); err != nil {
				t.Fatalf("%s while A is held: %v", fc.s.id, err)
			}
		}
		for _, fc := range h.faults {
			h.world.exercise(fc.ref, 5)
		}
		h.clock.Advance(time.Second)
	}
	for _, fc := range others {
		if rec := h.mustRecord(ctx, fc); rec.State != episode.FaultRecoveryVerified {
			t.Fatalf("%s is %s while A was held: overlap was serialised", fc.s.id, rec.State)
		}
		if landed, _ := h.world.counts(fc.spec.IdempotencyKey); landed != 1 {
			t.Fatalf("%s landed %d", fc.s.id, landed)
		}
	}
	if rec := h.mustRecord(ctx, a); rec.Version != aHeld.Version || rec.State != episode.FaultRecoveryRequested {
		t.Fatalf("A changed while held: %s v%d", rec.State, rec.Version)
	}

	close(g.release)
	wg.Wait()
	if err := p.complete(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := h.checkFinal(ctx, scenario{}); err != nil {
		t.Fatal(err)
	}
}

// In-flight blocking is per fault, not a global controller mutex: while fault A's Inject is
// held in flight, fault B injects and settles ACTIVE in the same controller.
func TestInFlightFaultDoesNotBlockUnrelatedFaults(t *testing.T) {
	ctx := ctxT(t)
	h := newHarness(t, "ep-cp7-free",
		ownTarget(subjectByID(t, actuator.ActuatorPodCrash)),
		ownTarget(subjectByID(t, actuator.ActuatorRedisLatency)),
	)
	p := h.mustOpen(newPlan(0))
	a, b := h.faults[0], h.faults[1]
	g, done := injectHeld(ctx, t, p, a)
	if _, err := p.inject(ctx, a); !errors.Is(err, fault.ErrInFlight) {
		t.Fatalf("duplicate: %v", err)
	}
	rec, err := p.inject(ctx, b)
	if err != nil || rec.State != episode.FaultActive {
		t.Fatalf("unrelated fault blocked: %+v %v", rec, err)
	}
	if _, err := p.ctrl.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if rec := h.mustRecord(ctx, a); rec.State != episode.FaultPrepared {
		t.Fatalf("resume stole the in-flight record: %s", rec.State)
	}
	close(g.release)
	if r := <-done; r.err != nil || r.rec.State != episode.FaultActive {
		t.Fatalf("A: %+v %v", r.rec, r.err)
	}
	if err := p.complete(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := h.checkFinal(ctx, scenario{}); err != nil {
		t.Fatal(err)
	}
}

// Pinned directly: every acknowledged directory or record survives a
// power loss — the journal root, the first record of an episode, the store
// root and its subdirectories, and a finalized archive.
func TestAcknowledgedDirectoriesSurvivePowerLoss(t *testing.T) {
	ctx := ctxT(t)

	h := newHarness(t, "ep-cp7-dirs", ownTarget(subjectByID(t, actuator.ActuatorPodCrash)))
	p := h.mustOpen(newPlan(0))
	p.exit()
	h.disk.PowerLoss(t)
	if info, err := os.Stat(h.journal); err != nil || !info.IsDir() {
		t.Fatalf("journal root lost: %v", err)
	}
	p = h.mustOpen(newPlan(0))
	fc := h.faults[0]
	ph, err := p.resolver.Resolve(ctx, fc.ref)
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.resolve(fc.s.id)
	if err != nil {
		t.Fatal(err)
	}
	h.world.setReachable(fc.ref, false) // Inject cannot land; only the PREPARED write matters
	if _, err := p.ctrl.Inject(ctx, res, fc.spec, ph); err != nil {
		t.Fatal(err)
	}
	p.exit()
	h.disk.PowerLoss(t)
	if rec := h.mustRecord(ctx, fc); rec.Version < 1 {
		t.Fatal("acknowledged record lost")
	}

	d := newDisk(t)
	if _, err := episodestore.NewLocalStore(d.path("store"), d.view(newPlan(0))); err != nil {
		t.Fatal(err)
	}
	d.PowerLoss(t)
	for _, sub := range []string{"staging", "episodes", "envelopes"} {
		if info, err := os.Stat(d.path("store", sub)); err != nil || !info.IsDir() {
			t.Fatalf("store/%s lost: %v", sub, err)
		}
	}
	in := archiveInput(t, "a")
	fin, err := finalizeOnce(ctx, d, newPlan(0), in)
	if err != nil {
		t.Fatal(err)
	}
	d.PowerLoss(t)
	if st, err := observeArchive(ctx, d, in.Sealed, fin.ArchiveSHA256); err != nil || !st.finalized {
		t.Fatalf("finalized archive lost: %+v %v", st, err)
	}
}

// The archive matrix interrupts every effect of Finalize; this pins that the
// effect sequence contains every step of the episode-store commit protocol, so each
// named step is one of the interrupted points.
func TestArchiveMatrixCoversEveryFinalizationStep(t *testing.T) {
	d := newDisk(t)
	plan := newPlan(0)
	if _, err := finalizeOnce(ctxT(t), d, plan, archiveInput(t, "a")); err != nil {
		t.Fatal(err)
	}
	trace := strings.Split(plan.String(), "\n  ")
	idx := func(from int, prefix, sub string) int {
		for i := from; i < len(trace); i++ {
			if strings.HasPrefix(trace[i], prefix) && strings.Contains(trace[i], sub) {
				return i
			}
		}
		t.Fatalf("missing step %s %s after %d:\n  %s", prefix, sub, from, plan)

		return -1
	}
	i := idx(0, "SYNC_DIR", "store/episodes")                           // episodes/<id> entry
	i = idx(i, "RENAME", "FINALIZING")                                  // guard visible
	i = idx(i, "SYNC_DIR", "episodes/"+archiveEpisode)                  // guard durable
	i = idx(i, "WRITE", "archive.tar.zst.")                             // archive publication
	i = idx(i, "SYNC", "archive.tar.zst.")                              // archive fsync
	i = idx(i, "RENAME", "archive.tar.zst")                             // archive rename
	i = idx(i, "SYNC_DIR", "episodes/"+archiveEpisode)                  // archive durable
	i = idx(i, "RENAME", "archive.sha256")                              // sidecar
	i = idx(i, "SYNC_DIR", "episodes/"+archiveEpisode)                  // sidecar durable
	i = idx(i, "RENAME", "COMPLETE")                                    // marker
	i = idx(i, "SYNC_DIR", "episodes/"+archiveEpisode)                  // marker durable
	i = idx(i, "REMOVE", "FINALIZING")                                  // commit
	if idx(i, "SYNC_DIR", "episodes/"+archiveEpisode) != len(trace)-1 { // commit durable
		t.Fatalf("commit fsync is not the last effect:\n  %s", plan)
	}
}

// Regression: the removal instant is taken once the mutation is
// observed absent, not when the recovery step began. A Recover held in
// flight while affected traffic keeps flowing must not pull that traffic
// into the recovery-verification window (a false recovery_not_observed on a
// VALID episode).
func TestRemovalInstantFollowsTheSlowRecover(t *testing.T) {
	ctx := ctxT(t)
	h := newHarness(t, "ep-cp7-slow", ownTarget(subjectByID(t, actuator.ActuatorBadDeploy)))
	fc := h.faults[0]
	p := h.mustOpen(newPlan(0))
	if _, err := p.inject(ctx, fc); err != nil {
		t.Fatal(err)
	}
	h.clock.SetAtLeast(fc.spec.Deadline)
	begin := h.clock.Now()
	g := h.world.holdNext("REVERT", fc.ref)
	done := make(chan error, 1)
	go func() {
		_, err := p.ctrl.Reconcile(ctx, fc.key())
		done <- err
	}()
	<-g.entered
	for i := 0; i < 5; i++ { // affected traffic while the Recover is slow
		h.world.exercise(fc.ref, 5)
		h.clock.Advance(time.Second)
	}
	close(g.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	rec := h.mustRecord(ctx, fc)
	if rec.State != episode.FaultRemoved || !rec.RemovedAt.After(begin) {
		t.Fatalf("removed_at %v, recovery step began %v", rec.RemovedAt, begin)
	}
	if err := p.complete(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := h.checkFinal(ctx, scenario{}); err != nil {
		t.Fatal(err)
	}
}
