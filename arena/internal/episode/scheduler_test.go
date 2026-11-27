package episode

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

// Every driver blocks until all N lifecycles have reached ACTIVE. With any
// serialization the first driver would wait forever and the test fails on
// timeout. Peak simultaneous in-flight drivers must equal N.
func TestSchedulerRunsLifecyclesConcurrently(
	t *testing.T,
) {
	const n = 16

	var faults []*FaultLifecycle

	for i := 0; i < n; i++ {
		faults = append(faults, mustFault(t, "f"+string(rune('A'+i)), ExpectedRequired))
	}

	ep := mustEpisode(t, "concurrent", faults...)

	var (
		inFlight atomic.Int32
		peak     atomic.Int32
	)

	b := newBarrier(n, nil)

	driver := func(ctx context.Context, f *FaultLifecycle) error {
		now := inFlight.Add(1)
		defer inFlight.Add(-1)

		for {
			old := peak.Load()
			if now <= old || peak.CompareAndSwap(old, now) {
				break
			}
		}

		if err := activate(f, ActuationApplied); err != nil {
			return err
		}

		if err := b.arrive(ctx, "all lifecycles active"); err != nil {
			return err
		}

		return recoverFully(f, EffectObserved, RecoveryRecovered)
	}

	runEpisode(t, ep, driver)

	if peak.Load() != n {
		t.Fatalf("peak concurrent drivers=%d want %d", peak.Load(), n)
	}

	assertCanonicalPath(t, ep)
}

// RECOVERY_OBSERVING is gated on every fault reaching its recovery phase.
// Faults are released one at a time while the episode stays OBSERVING.
func TestSchedulerRecoveryPhaseGatesRecoveryObserving(
	t *testing.T,
) {
	a := mustFault(t, "a", ExpectedRequired)
	b := mustFault(t, "b", ExpectedRequired)
	ep := mustEpisode(t, "gate", a, b)

	mustAdvance(t, ep, EpisodePath()[1:8]...)

	active := make(chan string, 2)
	release := map[string]chan struct{}{"a": make(chan struct{}), "b": make(chan struct{})}
	finish := make(chan struct{})

	driver := func(ctx context.Context, f *FaultLifecycle) error {
		if err := activate(f, ActuationApplied); err != nil {
			return err
		}

		active <- f.ID()

		if err := await(ctx, release[f.ID()], "release "+f.ID()); err != nil {
			return err
		}

		if err := steps(recEff(f, EffectObserved), adv(f, FaultRecoveryRequested), adv(f, FaultRemoved)); err != nil {
			return err
		}

		if err := await(ctx, finish, "finish"); err != nil {
			return err
		}

		return steps(recRec(f, RecoveryRecovered), adv(f, FaultRecoveryVerified))
	}

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	if err := ep.StartInterventions(ctx, driver); err != nil {
		t.Fatal(err)
	}

	<-active
	<-active

	sched := ep.Scheduler()

	if isClosed(sched.RecoveryPhaseReached()) {
		t.Fatalf("recovery phase reached with both faults ACTIVE")
	}

	assertGuard(t, ep.Advance(EpisodeRecoveryObserving), "interventions_in_recovery_phase")

	close(release["a"])

	for a.State() != FaultRemoved {
		if err := ctx.Err(); err != nil {
			t.Fatal("a never removed")
		}

		runtime.Gosched()
	}

	if isClosed(sched.RecoveryPhaseReached()) {
		t.Fatalf("recovery phase reached with b ACTIVE")
	}

	assertGuard(t, ep.Advance(EpisodeRecoveryObserving), "interventions_in_recovery_phase")

	close(release["b"])
	waitClosed(t, sched.RecoveryPhaseReached(), "recovery phase")

	// Lifecycles continue underneath RECOVERY_OBSERVING.
	mustAdvance(t, ep, EpisodeRecoveryObserving)

	if a.Terminal() || b.Terminal() {
		t.Fatalf("faults terminal before recovery verification")
	}

	assertGuard(t, ep.Advance(EpisodeValidating), "interventions_complete")

	close(finish)
	waitClosed(t, sched.Done(), "done")
	mustAdvance(t, ep, EpisodeValidating)
}

func TestSchedulerFaultsCannotMoveBeforeObserving(
	t *testing.T,
) {
	f := mustFault(t, "f", ExpectedRequired)
	ep := mustEpisode(t, "early", f)

	mustAdvance(t, ep, EpisodePath()[1:7]...)

	assertGuard(t, f.Advance(FaultPrepared), "interventions_started")
	assertOperation(t, ep.StartInterventions(context.Background(), outcomeDriver(cleanOutcomes(f))))

	if f.State() != FaultPlanned {
		t.Fatalf("fault moved before OBSERVING: %s", f.State())
	}
}

func TestSchedulerStartRules(
	t *testing.T,
) {
	t.Run("double start rejected", func(t *testing.T) {
		ep := episodeAt(t, EpisodeObserving)
		assertOperation(t, ep.StartInterventions(context.Background(), nil))
	})

	t.Run("nil driver rejected with faults", func(t *testing.T) {
		f := mustFault(t, "f", ExpectedRequired)
		ep := mustEpisode(t, "ep", f)
		mustAdvance(t, ep, EpisodePath()[1:8]...)
		assertOperation(t, ep.StartInterventions(context.Background(), nil))

		if ep.Scheduler().Started() {
			t.Fatalf("scheduler started with nil driver")
		}
	})

	t.Run("fault owned by one scheduler", func(t *testing.T) {
		f := mustFault(t, "f", ExpectedRequired)
		g := mustFault(t, "g", ExpectedRequired)

		if _, err := NewInterventionScheduler(f); err != nil {
			t.Fatal(err)
		}

		_, err := NewInterventionScheduler(g, f)
		assertOperation(t, err)

		if _, err := NewInterventionScheduler(g); err != nil {
			t.Fatalf("rolled-back fault g not reusable: %v", err)
		}
	})

	t.Run("duplicate and nil faults rejected", func(t *testing.T) {
		f := mustFault(t, "f", ExpectedRequired)
		f2 := mustFault(t, "f", ExpectedRequired)

		_, err := NewInterventionScheduler(f, f2)
		assertOperation(t, err)

		_, err = NewInterventionScheduler(nil)
		assertOperation(t, err)
	})

	t.Run("scheduler bound to one episode", func(t *testing.T) {
		s, err := NewInterventionScheduler()
		if err != nil {
			t.Fatal(err)
		}

		if _, err := NewEpisode("one", s); err != nil {
			t.Fatal(err)
		}

		_, err = NewEpisode("two", s)
		assertOperation(t, err)

		_, err = NewEpisode("three", nil)
		assertOperation(t, err)
	})

	t.Run("driver error and panic recorded", func(t *testing.T) {
		f := mustFault(t, "f", ExpectedRequired)
		g := mustFault(t, "g", ExpectedRequired)
		ep := mustEpisode(t, "ep", f, g)
		mustAdvance(t, ep, EpisodePath()[1:8]...)

		boom := errors.New("boom")

		driver := func(_ context.Context, f *FaultLifecycle) error {
			if f.ID() == "g" {
				panic("driver exploded")
			}

			return boom
		}

		if err := ep.StartInterventions(context.Background(), driver); err != nil {
			t.Fatal(err)
		}

		waitClosed(t, ep.Scheduler().Done(), "done")

		errs := ep.Scheduler().DriverErrors()

		if !errors.Is(errs["f"], boom) || errs["g"] == nil {
			t.Fatalf("driver errors=%v", errs)
		}

		// Lifecycles left non-terminal block VALIDATING; operator must FAIL.
		assertGuard(t, ep.Advance(EpisodeRecoveryObserving), "interventions_in_recovery_phase")
		mustAdvance(t, ep, EpisodeFailed)
	})
}

// Concurrent readers of episode and fault state while lifecycles run; the
// race detector is the assertion.
func TestSchedulerConcurrentObservationIsRaceFree(
	t *testing.T,
) {
	var faults []*FaultLifecycle

	for i := 0; i < 8; i++ {
		faults = append(faults, mustFault(t, "f"+string(rune('a'+i)), ExpectedPermitted))
	}

	ep := mustEpisode(t, "race", faults...)

	stop := make(chan struct{})

	var wg sync.WaitGroup

	for i := 0; i < 4; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for {
				select {
				case <-stop:
					return
				default:
				}

				_ = ep.State()
				_ = ep.History()
				_ = ep.Scheduler().DriverErrors()

				for _, f := range faults {
					_ = f.State()
					_ = f.History()
					_ = f.Outcome()
				}
			}
		}()
	}

	runEpisode(t, ep, outcomeDriver(cleanOutcomes(faults...)))

	close(stop)
	wg.Wait()

	assertCanonicalPath(t, ep)
}
