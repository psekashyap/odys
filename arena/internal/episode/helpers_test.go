package episode

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

const testTimeout = 10 * time.Second

func mustFault(
	t *testing.T,
	id string,
	expected ExpectedEffect,
) *FaultLifecycle {
	t.Helper()

	f, err := NewFaultLifecycle(id, expected)
	if err != nil {
		t.Fatalf("NewFaultLifecycle(%q): %v", id, err)
	}

	return f
}

func mustEpisode(
	t *testing.T,
	id string,
	faults ...*FaultLifecycle,
) *Episode {
	t.Helper()

	scheduler, err := NewInterventionScheduler(faults...)
	if err != nil {
		t.Fatalf("NewInterventionScheduler: %v", err)
	}

	ep, err := NewEpisode(id, scheduler)
	if err != nil {
		t.Fatalf("NewEpisode: %v", err)
	}

	return ep
}

func mustAdvance(
	t *testing.T,
	ep *Episode,
	states ...EpisodeState,
) {
	t.Helper()

	for _, s := range states {
		if err := ep.Advance(s); err != nil {
			t.Fatalf("episode advance to %s: %v", s, err)
		}
	}
}

func waitClosed(
	t *testing.T,
	ch <-chan struct{},
	what string,
) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(testTimeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func isClosed(
	ch <-chan struct{},
) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// await blocks a driver goroutine on ch, failing the driver (never the test
// goroutine) on timeout. A timeout here means lifecycles were serialized.
func await(
	ctx context.Context,
	ch <-chan struct{},
	what string,
) error {
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(testTimeout):
		return fmt.Errorf("timed out waiting for %s: lifecycles did not run concurrently", what)
	}
}

// steps runs lifecycle operations in order, stopping at the first error.
func steps(
	ops ...func() error,
) error {
	for _, op := range ops {
		if err := op(); err != nil {
			return err
		}
	}

	return nil
}

func adv(f *FaultLifecycle, s FaultState) func() error {
	return func() error { return f.Advance(s) }
}

func recAct(f *FaultLifecycle, s ActuationStatus) func() error {
	return func() error { return f.RecordActuation(s) }
}

func recEff(f *FaultLifecycle, s EffectStatus) func() error {
	return func() error { return f.RecordEffect(s) }
}

func recRec(f *FaultLifecycle, o RecoveryOutcome) func() error {
	return func() error { return f.RecordRecovery(o) }
}

// activate drives PLANNED -> PREPARED -> ACTIVE and records actuation.
func activate(f *FaultLifecycle, act ActuationStatus) error {
	return steps(adv(f, FaultPrepared), adv(f, FaultActive), recAct(f, act))
}

// recoverFully drives ACTIVE -> ... -> RECOVERY_VERIFIED recording outcomes.
func recoverFully(f *FaultLifecycle, eff EffectStatus, rec RecoveryOutcome) error {
	return steps(
		recEff(f, eff),
		adv(f, FaultRecoveryRequested),
		adv(f, FaultRemoved),
		recRec(f, rec),
		adv(f, FaultRecoveryVerified),
	)
}

// outcomeDriver runs every fault through its full lifecycle, recording the
// outcome configured for its id.
func outcomeDriver(
	outcomes map[string]FaultOutcome,
) FaultDriver {
	return func(_ context.Context, f *FaultLifecycle) error {
		o, ok := outcomes[f.ID()]
		if !ok {
			return fmt.Errorf("no outcome configured for %s", f.ID())
		}

		if err := activate(f, o.Actuation); err != nil {
			return err
		}

		return recoverFully(f, o.Effect, o.Recovery)
	}
}

func cleanOutcomes(
	faults ...*FaultLifecycle,
) map[string]FaultOutcome {
	out := map[string]FaultOutcome{}

	for _, f := range faults {
		out[f.ID()] = FaultOutcome{
			FaultID:   f.ID(),
			Expected:  f.expected,
			Actuation: ActuationApplied,
			Effect:    EffectObserved,
			Recovery:  RecoveryRecovered,
		}
	}

	return out
}

// runEpisode drives one episode through the single frozen path. Healthy and
// faulted episodes use this same function; nothing branches on fault count.
func runEpisode(
	t *testing.T,
	ep *Episode,
	driver FaultDriver,
) Verdict {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	mustAdvance(t, ep,
		EpisodeMaterialized,
		EpisodeDeploying,
		EpisodeReady,
		EpisodeWarming,
		EpisodeBaselineCaptured,
		EpisodeTruthSealed,
		EpisodeObserving,
	)

	if err := ep.StartInterventions(ctx, driver); err != nil {
		t.Fatalf("StartInterventions: %v", err)
	}

	scheduler := ep.Scheduler()

	waitClosed(t, scheduler.RecoveryPhaseReached(), "recovery phase")
	mustAdvance(t, ep, EpisodeRecoveryObserving)

	waitClosed(t, scheduler.Done(), "scheduler done")

	if errs := scheduler.DriverErrors(); len(errs) > 0 {
		t.Fatalf("driver errors: %v", errs)
	}

	mustAdvance(t, ep, EpisodeValidating)

	verdict, err := ep.Validate()
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}

	if verdict.Validity == Valid {
		mustAdvance(t, ep, EpisodeArchiving, EpisodeArchived)
	} else {
		mustAdvance(t, ep, EpisodeInvalid)
	}

	return verdict
}

// barrier releases all parties only once n have arrived.
type barrier struct {
	mu      sync.Mutex
	n       int
	arrived int
	release chan struct{}
	onFull  func()
}

func newBarrier(n int, onFull func()) *barrier {
	return &barrier{n: n, release: make(chan struct{}), onFull: onFull}
}

func (b *barrier) arrive(ctx context.Context, what string) error {
	b.mu.Lock()
	b.arrived++

	if b.arrived == b.n {
		if b.onFull != nil {
			b.onFull()
		}

		close(b.release)
	}

	b.mu.Unlock()

	return await(ctx, b.release, what)
}

func assertIllegal(
	t *testing.T,
	err error,
	machine Machine,
	from string,
	to string,
) {
	t.Helper()

	var illegal *IllegalTransitionError

	if !errors.As(err, &illegal) {
		t.Fatalf("%s %s -> %s: err=%v want *IllegalTransitionError", machine, from, to, err)
	}

	if !errors.Is(err, ErrIllegalTransition) {
		t.Fatalf("errors.Is(ErrIllegalTransition) false for %v", err)
	}

	if illegal.Machine != machine || illegal.From != from || illegal.To != to {
		t.Fatalf("error fields %+v want %s %s -> %s", illegal, machine, from, to)
	}
}

func assertGuard(
	t *testing.T,
	err error,
	guard string,
) {
	t.Helper()

	var ge *GuardError

	if !errors.As(err, &ge) || !errors.Is(err, ErrGuardRejected) {
		t.Fatalf("err=%v want *GuardError(%s)", err, guard)
	}

	if ge.Guard != guard {
		t.Fatalf("guard=%s want %s", ge.Guard, guard)
	}
}

func assertOperation(
	t *testing.T,
	err error,
) {
	t.Helper()

	var oe *OperationError

	if !errors.As(err, &oe) || !errors.Is(err, ErrOperationRejected) {
		t.Fatalf("err=%v want *OperationError", err)
	}
}
