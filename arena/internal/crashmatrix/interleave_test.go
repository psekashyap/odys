package crashmatrix

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

type injectResult struct {
	rec controlstate.Record
	err error
}

// injectHeld starts an Inject on p whose provider Apply is held at the
// gate. When it returns, the PREPARED write-ahead record is durable and the
// Apply has not happened yet.
func injectHeld(ctx context.Context, t *testing.T, p *process, fc faultCase) (*gate, <-chan injectResult) {
	t.Helper()
	g := p.h.world.holdNext("APPLY", fc.ref)
	done := make(chan injectResult, 1)
	go func() {
		rec, err := p.inject(ctx, fc)
		done <- injectResult{rec, err}
	}()
	select {
	case <-g.entered:
	case r := <-done:
		t.Fatalf("inject returned before its Apply: %+v", r)
	}

	return g, done
}

func (h *harness) mustRecord(ctx context.Context, fc faultCase) controlstate.Record {
	h.t.Helper()
	recs, err := h.journalRecords(ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	rec, ok := recs[fc.key()]
	if !ok {
		h.t.Fatalf("no record for %s", fc.key())
	}

	return rec
}

// requests is every duplicate a driver may issue for one fault while its
// Inject is still in flight in the same controller process.
var requests = []struct {
	name string
	do   func(ctx context.Context, p *process, fc faultCase) (controlstate.Record, error)
}{
	{"duplicate-inject", func(ctx context.Context, p *process, fc faultCase) (controlstate.Record, error) {
		return p.inject(ctx, fc)
	}},
	{"reconcile", func(ctx context.Context, p *process, fc faultCase) (controlstate.Record, error) {
		return p.ctrl.Reconcile(ctx, fc.key())
	}},
	{"resume", func(ctx context.Context, p *process, fc faultCase) (controlstate.Record, error) {
		recs, err := p.ctrl.Resume(ctx)
		for _, r := range recs {
			if r.Key() == fc.key() {
				return r, err
			}
		}

		return controlstate.Record{}, err
	}},
	{"request-recovery", func(ctx context.Context, p *process, fc faultCase) (controlstate.Record, error) {
		return p.ctrl.RequestRecovery(ctx, fc.key())
	}},
}

// A request duplicated while the original Inject is in flight in the same
// controller must not change the outcome: it performs no effect, never
// settles the write-ahead record, and the original Inject lands exactly one
// mutation and settles ACTIVE/APPLIED.
func TestDuplicateRequestWhileInjectInFlight(t *testing.T) {
	for _, id := range []string{actuator.ActuatorPodCrash, actuator.ActuatorRedisLatency, leaseActuatorID} {
		for _, req := range requests {
			id, req := id, req
			t.Run(id+"/"+req.name, func(t *testing.T) {
				ctx := ctxT(t)
				h := newHarness(t, "ep-cp7-dup", ownTarget(subjectByID(t, id)))
				fc := h.faults[0]
				p := h.mustOpen(newPlan(0))

				g, done := injectHeld(ctx, t, p, fc)
				before := p.plan.effects()
				dup, dupErr := req.do(ctx, p, fc)
				if n := p.plan.effects() - before; n != 0 {
					t.Fatalf("duplicate performed %d effects while the Inject was in flight:\n  %s", n, p.plan)
				}
				if dupErr != nil && !errors.Is(dupErr, fault.ErrInFlight) && !errors.Is(dupErr, controlstate.ErrIllegalTransition) {
					t.Fatalf("duplicate error %v", dupErr)
				}
				if dup.State != "" && dup.State != episode.FaultPrepared {
					t.Fatalf("duplicate saw %s while the Inject was in flight", dup.State)
				}
				if rec := h.mustRecord(ctx, fc); rec.State != episode.FaultPrepared || rec.Version != 1 {
					t.Fatalf("record %s v%d while the Inject was in flight", rec.State, rec.Version)
				}

				close(g.release)
				r := <-done
				if r.err != nil || r.rec.State != episode.FaultActive || r.rec.Actuation != episode.ActuationApplied {
					t.Fatalf("original inject: %+v %v", r.rec, r.err)
				}
				if err := p.complete(ctx, false); err != nil {
					t.Fatal(err)
				}
				if err := h.checkFinal(ctx, scenario{}); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// The deterministic crash form of the same interleaving: a request arrives
// while the Inject is in flight, the Apply lands, and the process dies at its
// very next effect. The next process must find a journal that still owns the
// landed mutation and recover it; nothing may leak.
func TestDuplicateThenCrashAfterApplyLeaksNothing(t *testing.T) {
	for _, id := range []string{actuator.ActuatorPodCrash, actuator.ActuatorBadDeploy, actuator.ActuatorKafkaConsumerSlowdown, actuator.ActuatorRedisLatency} {
		for _, req := range requests {
			for _, sc := range []scenario{{}, {powerLoss: true}} {
				id, req, sc := id, req, sc
				t.Run(fmt.Sprintf("%s/%s/%s", id, req.name, sc), func(t *testing.T) {
					ctx := ctxT(t)
					h := newHarness(t, "ep-cp7-dup", ownTarget(subjectByID(t, id)))
					fc := h.faults[0]
					p := h.mustOpen(crashAfter("APPLY"))

					g, done := injectHeld(ctx, t, p, fc)
					_, _ = req.do(ctx, p, fc)
					close(g.release)
					<-done
					if !p.plan.isDead() {
						t.Fatalf("process survived; trace:\n  %s", p.plan)
					}
					p.exit()

					h.restart(sc)
					if err := h.checkDurable(ctx, p); err != nil {
						t.Fatal(err)
					}
					q := h.mustOpen(newPlan(0))
					if err := q.resumeAndComplete(ctx, false); err != nil {
						t.Fatal(err)
					}
					if err := h.checkFinal(ctx, sc); err != nil {
						t.Fatalf("%v\n  crashed trace:\n  %s", err, p.plan)
					}
				})
			}
		}
	}
}

// D7-3, permanent invariant (replaces the CP7 "documented limit"): one live
// controller owns one journal. With A's Inject in flight, controller B is
// refused at construction before it can touch target or journal. A's Apply
// lands and A dies before journaling further progress; its ownership dies
// with it. A fresh controller C owns the journal, discovers the durable
// recovery-required record, recovers per mode, and nothing is left live
// under a terminal record. Stale writers still get typed conflicts.
func TestSecondControllerRejectedAndCrashedOwnerRecovered(t *testing.T) {
	for _, id := range []string{actuator.ActuatorPodCrash, actuator.ActuatorBadDeploy, actuator.ActuatorKafkaConsumerSlowdown,
		actuator.ActuatorRedisLatency, leaseActuatorID} {
		id := id
		t.Run(id, func(t *testing.T) {
			ctx := ctxT(t)
			h := newHarness(t, "ep-cp7-owner", ownTarget(subjectByID(t, id)))
			fc := h.faults[0]

			// 1. A owns the journal.
			a := h.mustOpen(crashAfter("APPLY"))
			g, done := injectHeld(ctx, t, a, fc)

			// 2-3. B, a second live controller process, is refused before any
			// effect on target or shared record.
			bPlan := newPlan(0)
			b, err := h.open(bPlan)
			if !errors.Is(err, controlstate.ErrJournalOwned) || b != nil {
				t.Fatalf("second live controller: %v", err)
			}
			for _, e := range strings.Split(bPlan.String(), "\n  ") {
				if strings.HasPrefix(e, "APPLY") || strings.HasPrefix(e, "REVERT") || strings.HasPrefix(e, "CREATE_TEMP") || strings.HasPrefix(e, "RENAME") {
					t.Fatalf("rejected controller performed %s", e)
				}
			}
			if rec := h.mustRecord(ctx, fc); rec.State != episode.FaultPrepared || rec.Version != 1 {
				t.Fatalf("shared record touched: %s v%d", rec.State, rec.Version)
			}

			// 4-5. A's Apply lands; A dies before journaling ACTIVE, and its
			// ownership dies with the process.
			close(g.release)
			<-done
			if !a.plan.isDead() {
				t.Fatalf("A survived:\n  %s", a.plan)
			}
			a.exit()
			if landed, _ := h.world.counts(fc.spec.IdempotencyKey); landed != 1 || !h.world.present(t, fc.ref, fc.spec.IdempotencyKey) {
				t.Fatalf("A's Apply did not land: %d", landed)
			}

			// 6-8. A fresh controller C owns the journal, discovers the
			// PREPARED record, settles it from the target and recovers.
			cPlan := newPlan(0)
			c := h.mustOpen(cPlan)
			if err := c.resumeAndComplete(ctx, false); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(cPlan.String(), "APPLY") {
				t.Fatalf("recovery re-applied:\n  %s", cPlan)
			}

			// 9-10. Nothing live under a terminal record; exactly one landed
			// mutation; B never acted (it never existed).
			if err := h.checkFinal(ctx, scenario{}); err != nil {
				t.Fatal(err)
			}
			rec := h.mustRecord(ctx, fc)
			stale := rec
			stale.Version--
			if _, err := c.store.CompareAndSwap(ctx, stale); !errors.Is(err, controlstate.ErrVersionConflict) &&
				!errors.Is(err, controlstate.ErrIllegalTransition) {
				t.Fatalf("stale writer: %v", err)
			}
		})
	}
}

// Many controller processes started together against one journal: exactly
// one becomes the owner; every other one is refused. A journal is not
// global: two controllers over two journals run concurrently.
func TestControllerOwnershipPerJournal(t *testing.T) {
	ctx := ctxT(t)
	h := newHarness(t, "ep-cp7-own", ownTarget(subjectByID(t, actuator.ActuatorPodCrash)))
	const n = 12
	start := make(chan struct{})
	type opened struct {
		p   *process
		err error
	}
	outs := make(chan opened, n)
	for i := 0; i < n; i++ {
		go func() {
			<-start
			p, err := h.open(newPlan(0))
			outs <- opened{p, err}
		}()
	}
	close(start)
	var owner *process
	for i := 0; i < n; i++ {
		o := <-outs
		switch {
		case o.err == nil && owner == nil:
			owner = o.p
		case o.err == nil:
			t.Fatal("two live owners of one journal")
		case !errors.Is(o.err, controlstate.ErrJournalOwned):
			t.Fatalf("open: %v", o.err)
		}
	}
	if owner == nil {
		t.Fatal("no owner")
	}

	other := newHarness(t, "ep-cp7-own", ownTarget(subjectByID(t, actuator.ActuatorPodCrash)))
	q := other.mustOpen(newPlan(0))
	if _, err := owner.inject(ctx, h.faults[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := q.inject(ctx, other.faults[0]); err != nil {
		t.Fatal(err)
	}

	// Normal close hands the journal over.
	owner.exit()
	next := h.mustOpen(newPlan(0))
	if err := next.resumeAndComplete(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := h.checkFinal(ctx, scenario{}); err != nil {
		t.Fatal(err)
	}
}

// Duplicates after the fact are no-ops: repeated Inject, RequestRecovery and
// Reconcile at every stage perform no provider effect beyond the lifecycle's
// own single Apply and single Revert.
func TestRepeatedRequestsAtEveryStageAreIdempotent(t *testing.T) {
	ctx := ctxT(t)
	h := newHarness(t, "ep-cp7-rep", ownTarget(subjectByID(t, actuator.ActuatorPodCrash)))
	fc := h.faults[0]
	p := h.mustOpen(newPlan(0))
	repeat := func(stage string) {
		t.Helper()
		for i := 0; i < 3; i++ {
			if _, err := p.inject(ctx, fc); err != nil {
				t.Fatalf("%s: duplicate inject %v", stage, err)
			}
			if _, err := p.ctrl.RequestRecovery(ctx, fc.key()); err != nil {
				t.Fatalf("%s: request recovery %v", stage, err)
			}
			if _, err := p.ctrl.Reconcile(ctx, fc.key()); err != nil {
				t.Fatalf("%s: reconcile %v", stage, err)
			}
		}
	}

	if _, err := p.inject(ctx, fc); err != nil {
		t.Fatal(err)
	}
	repeat("after inject")
	if rec := h.mustRecord(ctx, fc); rec.State != episode.FaultRemoved {
		t.Fatalf("after repeats: %s", rec.State)
	}
	h.world.exercise(fc.ref, 5)
	h.clock.Advance(time.Second)
	repeat("after removal")
	repeat("terminal")
	landed, reverted := h.world.counts(fc.spec.IdempotencyKey)
	if landed != 1 || reverted != 1 {
		t.Fatalf("landed %d reverted %d", landed, reverted)
	}
	if err := h.checkFinal(ctx, scenario{}); err != nil {
		t.Fatal(err)
	}
}

var errReplyLost = errors.New("crashmatrix: reply lost after the target acted")

// Partial mutation: the target acts and the reply is lost (a timeout, or an
// unreachable error after the fact). The controller must settle from the
// target's own report and must neither re-apply nor lose the removal.
func TestLostRepliesSettleFromTheTarget(t *testing.T) {
	unreach := &provider.Error{Kind: provider.ErrorUnreachable, Detail: "reply lost"}
	for _, tc := range []struct {
		name      string
		id        string
		op        string
		err       error
		injectErr bool
	}{
		{"apply-timeout", actuator.ActuatorPodCrash, "APPLY", errReplyLost, true},
		{"apply-unreachable", actuator.ActuatorRedisLatency, "APPLY", unreach, false},
		{"revert-timeout", actuator.ActuatorPodCrash, "REVERT", errReplyLost, false},
		{"revert-unreachable", actuator.ActuatorBadDeploy, "REVERT", unreach, false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			ctx := ctxT(t)
			h := newHarness(t, "ep-cp7-lost", ownTarget(subjectByID(t, tc.id)))
			fc := h.faults[0]
			p := h.mustOpen(newPlan(0))
			h.world.loseNextResult(tc.op, fc.ref, tc.err)

			rec, err := p.inject(ctx, fc)
			if (err != nil) != tc.injectErr {
				t.Fatalf("inject error %v", err)
			}
			if rec.State != episode.FaultActive || rec.Actuation != episode.ActuationApplied {
				t.Fatalf("inject settled %s/%s", rec.State, rec.Actuation)
			}
			if err := p.complete(ctx, true); err != nil {
				t.Fatal(err)
			}
			if err := h.checkFinal(ctx, scenario{}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Concurrent CAS writers inside the owning process, released together
// against one record version: exactly one wins; every other writer gets a
// typed version conflict and changes nothing; the record stays decodable.
func TestConcurrentCASWritersOneWinner(t *testing.T) {
	ctx := ctxT(t)
	h := newHarness(t, "ep-cp7-cas", ownTarget(subjectByID(t, actuator.ActuatorPodCrash)))
	fc := h.faults[0]
	p := h.mustOpen(newPlan(0))
	if _, err := p.inject(ctx, fc); err != nil {
		t.Fatal(err)
	}
	cur := h.mustRecord(ctx, fc)

	const writers = 16
	start := make(chan struct{})
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		next := cur
		next.State = episode.FaultRecoveryRequested
		next.LastProgressAt = cur.LastProgressAt.Add(time.Duration(i+1) * time.Millisecond)
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = p.store.CompareAndSwap(ctx, next)
		}(i)
	}
	close(start)
	wg.Wait()

	wins := 0
	for _, err := range errs {
		switch {
		case err == nil:
			wins++
		case !errors.Is(err, controlstate.ErrVersionConflict):
			t.Fatalf("writer error %v", err)
		}
	}
	after := h.mustRecord(ctx, fc)
	if wins != 1 || after.Version != cur.Version+1 || after.State != episode.FaultRecoveryRequested {
		t.Fatalf("%d winners, record v%d %s", wins, after.Version, after.State)
	}
	h.disk.checkMirror(t)
}

// Concurrent reconcilers of one fault inside the owning controller, released
// together on a recovery-requested controller-reconciled fault: one proceeds,
// the others return the current record untouched; the mutation is removed
// exactly once and the removal journaled once.
func TestConcurrentReconcilersRemoveOnce(t *testing.T) {
	ctx := ctxT(t)
	h := newHarness(t, "ep-cp7-rec", ownTarget(subjectByID(t, actuator.ActuatorPodCrash)))
	fc := h.faults[0]
	p := h.mustOpen(newPlan(0))
	if _, err := p.inject(ctx, fc); err != nil {
		t.Fatal(err)
	}
	h.clock.SetAtLeast(fc.spec.Deadline)
	if _, err := p.ctrl.RequestRecovery(ctx, fc.key()); err != nil {
		t.Fatal(err)
	}

	const n = 12
	start := make(chan struct{})
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := p.ctrl.Reconcile(ctx, fc.key()); err != nil {
				errs <- err
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("reconciler error %v", err)
	}
	rec := h.mustRecord(ctx, fc)
	landed, reverted := h.world.counts(fc.spec.IdempotencyKey)
	if rec.State != episode.FaultRemoved || rec.Version != 4 || landed != 1 || reverted != 1 {
		t.Fatalf("record %s v%d landed %d reverted %d", rec.State, rec.Version, landed, reverted)
	}
	if err := p.complete(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := h.checkFinal(ctx, scenario{}); err != nil {
		t.Fatal(err)
	}
}

// Overlapping faults driven concurrently by one controller, one goroutine per
// fault, while another goroutine keeps resuming the journal: the invariants
// hold for every schedule (run under -race).
func TestConcurrentOverlappingLifecyclesWithResume(t *testing.T) {
	ctx := ctxT(t)
	shared := provider.Ref("target/arena-node")
	h := newHarness(t, "ep-cp7-conc",
		ownTarget(subjectByID(t, actuator.ActuatorPodCrash)),
		ownTarget(subjectByID(t, actuator.ActuatorBadDeploy)),
		ownTarget(subjectByID(t, actuator.ActuatorRedisLatency)),
		ownTarget(subjectByID(t, actuator.ActuatorPostgresLock)),
		ownTarget(subjectByID(t, leaseActuatorID)),
		on(subjectByID(t, actuator.ActuatorServiceLatency), shared),
		on(subjectByID(t, actuator.ActuatorErrorRate), shared),
	)
	p := h.mustOpen(newPlan(0))

	stop := make(chan struct{})
	resumed := make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				resumed <- nil

				return
			default:
			}
			if _, err := p.ctrl.Resume(ctx); err != nil && !errors.Is(err, controlstate.ErrVersionConflict) {
				resumed <- err

				return
			}
		}
	}()

	var wg sync.WaitGroup
	errs := make(chan error, len(h.faults))
	for _, fc := range h.faults {
		fc := fc
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := p.inject(ctx, fc); err != nil && !errors.Is(err, controlstate.ErrVersionConflict) {
				errs <- fmt.Errorf("%s inject: %w", fc.s.id, err)

				return
			}
			for i := 0; i < 200; i++ {
				rec, err := p.step(ctx, fc)
				if err != nil && !errors.Is(err, controlstate.ErrVersionConflict) {
					errs <- fmt.Errorf("%s step: %w", fc.s.id, err)

					return
				}
				if rec.State.Terminal() {
					return
				}
				h.world.exercise(fc.ref, 5)
				h.clock.Advance(100 * time.Millisecond)
			}
			errs <- fmt.Errorf("%s did not terminate", fc.s.id)
		}()
	}
	wg.Wait()
	close(stop)
	if err := <-resumed; err != nil {
		t.Fatal(err)
	}
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if err := h.checkFinal(ctx, scenario{sparseTraffic: true}); err != nil {
		t.Fatal(err)
	}
}
