package fault

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

func testWorld(t *testing.T, mode RecoveryMode, f flaw) *contractWorld {
	t.Helper()

	w, err := newContractWorld(refSubject("F-CONTROLLER-TEST", mode, f))
	if err != nil {
		t.Fatal(err)
	}

	return w
}

func testProcess(t *testing.T, w *contractWorld) *contractProcess {
	t.Helper()

	p, err := w.process()
	if err != nil {
		t.Fatal(err)
	}

	return p
}

func testCtx(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	t.Cleanup(cancel)

	return ctx
}

func mustReconcile(t *testing.T, ctx context.Context, c *Controller, key controlstate.Key, want episode.FaultState) controlstate.Record {
	t.Helper()

	rec, err := c.Reconcile(ctx, key)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if rec.State != want {
		t.Fatalf("state %s, want %s", rec.State, want)
	}

	return rec
}

// Crash after the write-ahead record but before Inject: nothing landed, so
// the fresh controller settles ACTUATION_FAILED and never mutates.
func TestResumeAfterCrashBeforeInject(t *testing.T) {
	ctx := testCtx(t)
	w := testWorld(t, ControllerReconcile, flawNone)

	p := testProcess(t, w)
	ph, _ := w.providerHandle(ctx)
	h, err := p.act.Prepare(ctx, w.spec, ph)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.journal.Create(ctx, journalRecord(h, "", w.clock.Now(), contractRecoveryGrace)); err != nil {
		t.Fatal(err)
	}

	fresh := testProcess(t, w)
	recs, err := fresh.ctrl.Resume(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].State != episode.FaultActuationFailed || recs[0].Actuation != episode.ActuationNotApplied {
		t.Fatalf("resume: %+v", recs)
	}
	if c := w.counters(); c.Created != 0 || c.ApplyCalls != 0 {
		t.Fatalf("resume mutated the target: %+v", c)
	}
}

// Crash after the mutation landed but before ACTIVE was journaled: the fresh
// controller must discover it from the target and recover it.
func TestResumeAfterCrashBetweenApplyAndJournal(t *testing.T) {
	ctx := testCtx(t)
	w := testWorld(t, ControllerReconcile, flawNone)

	p := testProcess(t, w)
	ph, _ := w.providerHandle(ctx)
	h, err := p.act.Prepare(ctx, w.spec, ph)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.journal.Create(ctx, journalRecord(h, "", w.clock.Now(), contractRecoveryGrace)); err != nil {
		t.Fatal(err)
	}
	if status, err := p.act.Inject(ctx, h); err != nil || status != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", status, err)
	}

	fresh := testProcess(t, w)
	recs, err := fresh.ctrl.Resume(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].State != episode.FaultRemoved || recs[0].Actuation != episode.ActuationApplied {
		t.Fatalf("resume: %+v", recs)
	}
	if c := w.counters(); c.Created != 1 || c.Reverted != 1 || c.Present != 0 {
		t.Fatalf("counters %+v", c)
	}
}

// An unreachable target at injection time may still have been mutated, so
// the fault enters ACTIVE (never ACTUATION_FAILED) and must be recovered.
func TestInjectUnverifiableEntersRecoveryPath(t *testing.T) {
	ctx := testCtx(t)
	w := testWorld(t, ControllerReconcile, flawNone)
	p := testProcess(t, w)

	ph, _ := w.providerHandle(ctx)
	w.target.SetReachable(contractTargetRef, false)
	rec, err := p.ctrl.Inject(ctx, p.res, w.spec, ph)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != episode.FaultActive || rec.Actuation != episode.ActuationUnverifiable {
		t.Fatalf("record %s/%s, want ACTIVE/UNVERIFIABLE", rec.State, rec.Actuation)
	}

	w.target.SetReachable(contractTargetRef, true)
	if _, err := p.ctrl.RequestRecovery(ctx, w.key()); err != nil {
		t.Fatal(err)
	}
	mustReconcile(t, ctx, p.ctrl, w.key(), episode.FaultRemoved)
}

// A TTL-mode fault is never removed by the controller. If its mechanism
// fails to clear it, the absolute RecoveryDeadline bounds the wait.
func TestTTLFaultThatNeverClearsFailsAtRecoveryDeadline(t *testing.T) {
	for _, mode := range []RecoveryMode{TargetNativeTTL, ExternalLeaseTTL} {
		mode := mode
		t.Run(string(mode), func(t *testing.T) {
			ctx := testCtx(t)
			w := testWorld(t, mode, flawIgnoresExpiry)
			if _, err := w.injectActive(ctx); err != nil {
				t.Fatal(err)
			}

			p := testProcess(t, w)
			w.clock.Set(w.spec.Deadline)
			w.target.ExpireLeases()
			if _, err := p.ctrl.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			mustReconcile(t, ctx, p.ctrl, w.key(), episode.FaultRecoveryRequested)

			w.clock.Set(w.spec.Deadline.Add(contractRecoveryGrace))
			rec := mustReconcile(t, ctx, p.ctrl, w.key(), episode.FaultRecoveryFailed)
			if rec.Recovery != episode.RecoveryUnverifiable {
				t.Fatalf("recovery %s, want RECOVERY_UNVERIFIABLE", rec.Recovery)
			}
			if c := w.counters(); c.Reverted != 0 {
				t.Fatalf("controller removed a %s fault: %+v", mode, c)
			}
		})
	}
}

// Before its deadline a TTL fault in RECOVERY_REQUESTED simply waits.
func TestTTLRecoveryWaitsForAbsoluteDeadline(t *testing.T) {
	ctx := testCtx(t)
	w := testWorld(t, TargetNativeTTL, flawNone)
	if _, err := w.injectActive(ctx); err != nil {
		t.Fatal(err)
	}

	p := testProcess(t, w)
	if _, err := p.ctrl.RequestRecovery(ctx, w.key()); err != nil {
		t.Fatal(err)
	}
	w.clock.Set(w.spec.Deadline.Add(-time.Nanosecond))
	mustReconcile(t, ctx, p.ctrl, w.key(), episode.FaultRecoveryRequested)
	w.clock.Set(w.spec.Deadline)
	mustReconcile(t, ctx, p.ctrl, w.key(), episode.FaultRemoved)
}

// ACTIVE faults move to recovery by themselves once their deadline passes.
func TestActiveFaultRequestsRecoveryAtDeadline(t *testing.T) {
	ctx := testCtx(t)
	w := testWorld(t, ControllerReconcile, flawNone)
	if _, err := w.injectActive(ctx); err != nil {
		t.Fatal(err)
	}

	p := testProcess(t, w)
	mustReconcile(t, ctx, p.ctrl, w.key(), episode.FaultActive)
	w.clock.Set(w.spec.Deadline)
	mustReconcile(t, ctx, p.ctrl, w.key(), episode.FaultRemoved)
}

func TestControllerRecoverFailureIsBounded(t *testing.T) {
	ctx := testCtx(t)
	w := testWorld(t, ControllerReconcile, flawNone)
	if _, err := w.injectActive(ctx); err != nil {
		t.Fatal(err)
	}

	p := testProcess(t, w)
	if _, err := p.ctrl.RequestRecovery(ctx, w.key()); err != nil {
		t.Fatal(err)
	}
	w.target.SetReachable(contractTargetRef, false)
	rec, err := p.ctrl.Reconcile(ctx, w.key())
	if !errors.Is(err, provider.ErrUnreachable) || rec.State != episode.FaultRecoveryRequested {
		t.Fatalf("before recovery deadline: %s, %v", rec.State, err)
	}

	w.clock.Set(w.spec.Deadline.Add(contractRecoveryGrace))
	rec = mustReconcile(t, ctx, p.ctrl, w.key(), episode.FaultRecoveryFailed)
	if rec.Recovery != episode.RecoveryUnverifiable {
		t.Fatalf("recovery %s", rec.Recovery)
	}
}

// Two fresh controllers resuming the same journal concurrently: CAS lets
// exactly one advance each step, the target is mutated once and removed once.
func TestConcurrentResumeNoDoubleMutation(t *testing.T) {
	ctx := testCtx(t)
	w := testWorld(t, ControllerReconcile, flawNone)
	if _, err := w.injectActive(ctx); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		p := testProcess(t, w)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := p.ctrl.Resume(ctx); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if !errors.Is(err, controlstate.ErrVersionConflict) {
			t.Fatalf("resume error other than a CAS conflict: %v", err)
		}
	}

	rec := mustReconcile(t, ctx, testProcess(t, w).ctrl, w.key(), episode.FaultRemoved)
	if rec.RemovedAt.IsZero() {
		t.Fatal("no removal instant")
	}
	if c := w.counters(); c.Created != 1 || c.Reverted != 1 || c.Present != 0 {
		t.Fatalf("counters %+v", c)
	}
}

// Records are isolated per fault: many faults, many episodes, concurrently.
func TestPerFaultRecordIsolation(t *testing.T) {
	ctx := testCtx(t)
	w := testWorld(t, ControllerReconcile, flawNone)

	const n = 16
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		spec := w.spec
		spec.EpisodeID = fmt.Sprintf("ep-%02d", i)
		spec.IdempotencyKey = IdempotencyKeyFor(spec.EpisodeID, spec.FaultID)
		p := testProcess(t, w)
		ph, _ := w.providerHandle(ctx)
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec, err := p.ctrl.Inject(ctx, p.res, spec, ph)
			if err == nil && (rec.State != episode.FaultActive || rec.Version != 2) {
				err = fmt.Errorf("%s: %s v%d", spec.EpisodeID, rec.State, rec.Version)
			}
			if err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	recs, err := w.store.List(ctx)
	if err != nil || len(recs) != n {
		t.Fatalf("list: %d records, %v", len(recs), err)
	}
	if c := w.counters(); c.Created != n || c.Present != n {
		t.Fatalf("counters %+v", c)
	}
}

// A fresh controller re-resolves through its configured gate. A journaled
// fault whose actuator no longer passes that gate is left untouched.
func TestResumeHonoursRegistryGate(t *testing.T) {
	ctx := testCtx(t)
	w := testWorld(t, ControllerReconcile, flawNone)
	if _, err := w.injectActive(ctx); err != nil {
		t.Fatal(err)
	}

	r := NewRegistry()
	d := w.s.Descriptor
	d.Qualification = ContractVerified
	if err := r.Register(d, w.s.NewActuator(ContractEnv{Resolver: w.target, Now: w.clock.Now})); err != nil {
		t.Fatal(err)
	}
	ctrl, err := NewController(ControllerConfig{Store: w.store, Resolve: r.SelectForEpisode, Now: w.clock.Now, RecoveryGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	w.clock.Set(w.spec.Deadline)
	// ACTIVE -> RECOVERY_REQUESTED needs no actuator; removal does.
	rec, err := ctrl.Reconcile(ctx, w.key())
	if !errors.Is(err, ErrQualificationRejected) || rec.State != episode.FaultRecoveryRequested {
		t.Fatalf("reconcile through EPISODE_PLAN gate: %s %v", rec.State, err)
	}
	if c := w.counters(); c.Reverted != 0 || c.Created != 1 {
		t.Fatalf("ungated actuator was used: %+v", c)
	}
}

func TestControllerContractErrorsAreTyped(t *testing.T) {
	ctx := testCtx(t)
	w := testWorld(t, ControllerReconcile, flawNone)
	p := testProcess(t, w)
	ph, _ := w.providerHandle(ctx)

	if _, err := p.ctrl.Inject(ctx, Resolved{}, w.spec, ph); !errors.Is(err, ErrNotResolved) {
		t.Fatalf("unresolved actuator: %v", err)
	}
	other := w.spec
	other.FaultID = "F-SOMETHING-ELSE"
	other.IdempotencyKey = IdempotencyKeyFor(other.EpisodeID, other.FaultID)
	if _, err := p.ctrl.Inject(ctx, p.res, other, ph); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("foreign spec: %v", err)
	}
	if _, err := p.ctrl.Inject(ctx, p.res, w.spec, nil); !errors.Is(err, ErrProviderMismatch) {
		t.Fatalf("nil provider handle: %v", err)
	}
	pg := provider.NewFake(w.clock.Now)
	_ = pg.AddTarget("pg/main", provider.KindPostgreSQL)
	pgHandle, _ := pg.Resolve(ctx, "pg/main")
	if _, err := p.ctrl.Inject(ctx, p.res, w.spec, pgHandle); !errors.Is(err, ErrProviderMismatch) {
		t.Fatalf("wrong provider kind: %v", err)
	}
	if _, err := NewController(ControllerConfig{}); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("empty controller config: %v", err)
	}

	liar := testWorld(t, ControllerReconcile, flawLiesAboutMode)
	lp := testProcess(t, liar)
	lph, _ := liar.providerHandle(ctx)
	if _, err := lp.ctrl.Inject(ctx, lp.res, liar.spec, lph); !errors.Is(err, ErrModeMismatch) {
		t.Fatalf("mode lie: %v", err)
	}
	if recs, _ := liar.store.List(ctx); len(recs) != 0 {
		t.Fatal("a mode-mismatched fault was journaled")
	}

	if _, err := p.ctrl.RequestRecovery(ctx, w.key()); !errors.Is(err, controlstate.ErrNotFound) {
		t.Fatalf("recovery of unknown fault: %v", err)
	}
	h, _ := p.act.Prepare(ctx, w.spec, ph)
	if _, err := w.journal.Create(ctx, journalRecord(h, "", w.clock.Now(), contractRecoveryGrace)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ctrl.RequestRecovery(ctx, w.key()); !errors.Is(err, controlstate.ErrIllegalTransition) {
		t.Fatalf("recovery before activation settled: %v", err)
	}
}

// gatedActuator holds Inject until released, so a test can act while an
// Inject is in flight.
type gatedActuator struct {
	Actuator
	entered chan struct{}
	release chan struct{}
}

func (g *gatedActuator) Inject(ctx context.Context, h FaultHandle) (episode.ActuationStatus, error) {
	close(g.entered)
	<-g.release

	return g.Actuator.Inject(ctx, h)
}

// CP7 regression: a request duplicated in the same controller while the
// original Inject is in flight must not settle the write-ahead record. Before
// the fix a duplicate Inject, Reconcile or Resume read NOT_APPLIED from the
// target, settled ACTUATION_FAILED, and the in-flight Apply then landed under
// a terminal record (removed only by a compensating Recover the crashing
// process might never run).
func TestDuplicateWhileInjectInFlightDoesNotSettle(t *testing.T) {
	for _, name := range []string{"inject", "reconcile", "resume"} {
		name := name
		t.Run(name, func(t *testing.T) {
			ctx := testCtx(t)
			w := testWorld(t, ControllerReconcile, flawNone)
			gated := &gatedActuator{
				Actuator: newRef(w.s.Descriptor.ID, w.s.Descriptor.Provider, ControllerReconcile,
					ContractEnv{Resolver: w.target, Now: w.clock.Now}, flawNone),
				entered: make(chan struct{}),
				release: make(chan struct{}),
			}
			reg := NewRegistry()
			if err := reg.Register(w.s.Descriptor, gated); err != nil {
				t.Fatal(err)
			}
			res, err := reg.ResolveForQualification(w.s.Descriptor.ID)
			if err != nil {
				t.Fatal(err)
			}
			ctrl, err := NewController(ControllerConfig{
				Store: w.journal, Resolve: reg.ResolveForQualification, Now: w.clock.Now, RecoveryGrace: contractRecoveryGrace,
			})
			if err != nil {
				t.Fatal(err)
			}
			ph, _ := w.providerHandle(ctx)

			done := make(chan error, 1)
			go func() {
				rec, err := ctrl.Inject(ctx, res, w.spec, ph)
				if err == nil && rec.State != episode.FaultActive {
					err = fmt.Errorf("original inject settled %s", rec.State)
				}
				done <- err
			}()
			<-gated.entered

			var dupErr error
			switch name {
			case "inject":
				_, dupErr = ctrl.Inject(ctx, res, w.spec, ph)
				if !errors.Is(dupErr, ErrInFlight) {
					t.Fatalf("duplicate inject: %v, want ErrInFlight", dupErr)
				}
			case "reconcile":
				_, dupErr = ctrl.Reconcile(ctx, w.key())
			case "resume":
				_, dupErr = ctrl.Resume(ctx)
			}
			if name != "inject" && dupErr != nil {
				t.Fatalf("%s: %v", name, dupErr)
			}
			if rec, _ := w.store.Get(ctx, w.key()); rec.State != episode.FaultPrepared || rec.Version != 1 {
				t.Fatalf("record %s v%d while the Inject was in flight", rec.State, rec.Version)
			}

			close(gated.release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if c := w.counters(); c.Created != 1 || c.Reverted != 0 || c.Present != 1 {
				t.Fatalf("counters %+v", c)
			}
		})
	}
}

// CP7 D7-3: a controller over the durable journal owns it. A second
// controller, whether over another store instance or the same one, is
// refused at construction, before it can touch target or journal; Close hands
// the journal to a fresh controller.
func TestControllerOwnsItsJournal(t *testing.T) {
	ctx := testCtx(t)
	w := testWorld(t, ControllerReconcile, flawNone)
	dir := t.TempDir()
	newCtrl := func(st controlstate.Store) (*Controller, error) {
		p := testProcess(t, w)
		reg := NewRegistry()
		if err := reg.Register(w.s.Descriptor, p.act); err != nil {
			t.Fatal(err)
		}

		return NewController(ControllerConfig{Store: st, Resolve: reg.ResolveForQualification, Now: w.clock.Now, RecoveryGrace: contractRecoveryGrace})
	}
	storeA, err := controlstate.NewFSStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := newCtrl(storeA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newCtrl(storeA); !errors.Is(err, controlstate.ErrJournalOwned) {
		t.Fatalf("second controller over the same store: %v", err)
	}
	storeB, err := controlstate.NewFSStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newCtrl(storeB); !errors.Is(err, controlstate.ErrJournalOwned) {
		t.Fatalf("second controller over the same journal: %v", err)
	}
	other, err := controlstate.NewFSStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	unrelated, err := newCtrl(other)
	if err != nil {
		t.Fatalf("unrelated journal: %v", err)
	}
	defer unrelated.Close()

	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Resume(ctx); !errors.Is(err, controlstate.ErrNotOwner) {
		t.Fatalf("closed controller still operates: %v", err)
	}
	c, err := newCtrl(storeB)
	if err != nil {
		t.Fatalf("fresh controller after close: %v", err)
	}
	defer c.Close()
	if _, err := c.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if got := w.counters(); got.ApplyCalls != 0 {
		t.Fatalf("target touched: %+v", got)
	}
}
