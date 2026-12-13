package episode

import (
	"context"
	"reflect"
	"sync/atomic"
	"testing"
)

var fullFaultPath = []FaultState{
	FaultPlanned,
	FaultPrepared,
	FaultActive,
	FaultRecoveryRequested,
	FaultRemoved,
	FaultRecoveryVerified,
}

func assertCanonicalPath(
	t *testing.T,
	ep *Episode,
) {
	t.Helper()

	if got := ep.History(); !reflect.DeepEqual(got, EpisodePath()) {
		t.Fatalf("episode path=%v want %v", got, EpisodePath())
	}

	for _, s := range ep.History() {
		if s == "EXECUTING" {
			t.Fatalf("episode entered EXECUTING")
		}
	}
}

func assertFaultPaths(
	t *testing.T,
	ep *Episode,
) {
	t.Helper()

	for _, f := range ep.Scheduler().Faults() {
		if got := f.History(); !reflect.DeepEqual(got, fullFaultPath) {
			t.Fatalf("fault %s path=%v want %v", f.ID(), got, fullFaultPath)
		}
	}
}

func TestTraversalHealthyEpisode(
	t *testing.T,
) {
	ep := mustEpisode(t, "healthy")

	var calls atomic.Int32

	driver := func(context.Context, *FaultLifecycle) error {
		calls.Add(1)

		return nil
	}

	verdict := runEpisode(t, ep, driver)

	assertCanonicalPath(t, ep)

	if verdict.Validity != Valid || len(verdict.Findings) != 0 || len(verdict.Reasons) != 0 {
		t.Fatalf("healthy verdict=%+v", verdict)
	}

	if calls.Load() != 0 {
		t.Fatalf("scheduler invoked driver %d times with empty fault set", calls.Load())
	}

	if !ep.Scheduler().Started() {
		t.Fatalf("healthy episode skipped OBSERVING intervention start")
	}
}

func TestTraversalSingleFaultEpisode(
	t *testing.T,
) {
	f := mustFault(t, "f1", ExpectedRequired)
	ep := mustEpisode(t, "single", f)

	verdict := runEpisode(t, ep, outcomeDriver(cleanOutcomes(f)))

	assertCanonicalPath(t, ep)
	assertFaultPaths(t, ep)

	if verdict.Validity != Valid {
		t.Fatalf("verdict=%+v", verdict)
	}
}

// Compound: several faults simultaneously ACTIVE. The barrier releases only
// when every lifecycle is ACTIVE at once, which serialized execution cannot
// reach.
func TestTraversalCompoundFaultEpisode(
	t *testing.T,
) {
	faults := []*FaultLifecycle{
		mustFault(t, "f1", ExpectedRequired),
		mustFault(t, "f2", ExpectedPermitted),
		mustFault(t, "f3", ExpectedRequired),
	}

	ep := mustEpisode(t, "compound", faults...)

	var allActive atomic.Bool

	b := newBarrier(len(faults), func() {
		ok := true

		for _, f := range faults {
			ok = ok && f.State() == FaultActive
		}

		allActive.Store(ok)
	})

	outcomes := cleanOutcomes(faults...)

	driver := func(ctx context.Context, f *FaultLifecycle) error {
		if err := activate(f, ActuationApplied); err != nil {
			return err
		}

		if err := b.arrive(ctx, "all faults active"); err != nil {
			return err
		}

		o := outcomes[f.ID()]

		return recoverFully(f, o.Effect, o.Recovery)
	}

	verdict := runEpisode(t, ep, driver)

	assertCanonicalPath(t, ep)
	assertFaultPaths(t, ep)

	if !allActive.Load() {
		t.Fatalf("compound faults were never simultaneously ACTIVE")
	}

	if verdict.Validity != Valid {
		t.Fatalf("verdict=%+v", verdict)
	}
}

// Overlapping: fault A is recovering while fault B becomes active. A cannot
// finish recovery until B is ACTIVE and B cannot activate until A is
// recovering, so only concurrent lifecycles complete.
func TestTraversalOverlappingFaultEpisode(
	t *testing.T,
) {
	a := mustFault(t, "a", ExpectedRequired)
	b := mustFault(t, "b", ExpectedPermitted)
	ep := mustEpisode(t, "overlap", a, b)

	aRecovering := make(chan struct{})
	bActive := make(chan struct{})

	var (
		aStateWhenBActive atomic.Value
		phaseWhenBActive  atomic.Bool
	)

	driver := func(ctx context.Context, f *FaultLifecycle) error {
		switch f.ID() {
		case "a":
			if err := activate(f, ActuationApplied); err != nil {
				return err
			}

			if err := steps(recEff(f, EffectObserved), adv(f, FaultRecoveryRequested)); err != nil {
				return err
			}

			close(aRecovering)

			if err := await(ctx, bActive, "b active"); err != nil {
				return err
			}

			return steps(adv(f, FaultRemoved), recRec(f, RecoveryRecovered), adv(f, FaultRecoveryVerified))
		default:
			if err := await(ctx, aRecovering, "a recovering"); err != nil {
				return err
			}

			if err := activate(f, ActuationApplied); err != nil {
				return err
			}

			aStateWhenBActive.Store(a.State())
			phaseWhenBActive.Store(isClosed(ep.Scheduler().RecoveryPhaseReached()))
			close(bActive)

			return recoverFully(f, EffectNotObserved, RecoveryRecovered)
		}
	}

	verdict := runEpisode(t, ep, driver)

	assertCanonicalPath(t, ep)
	assertFaultPaths(t, ep)

	if got := aStateWhenBActive.Load(); got != FaultRecoveryRequested {
		t.Fatalf("a state when b became ACTIVE=%v want RECOVERY_REQUESTED", got)
	}

	if phaseWhenBActive.Load() {
		t.Fatalf("recovery phase reached while b was ACTIVE")
	}

	want := []Finding{{FaultID: "b", Kind: FindingIsolatedFault}}
	if verdict.Validity != Valid || !reflect.DeepEqual(verdict.Findings, want) {
		t.Fatalf("verdict=%+v", verdict)
	}
}

func TestTraversalIdenticalEpisodePathAcrossShapes(
	t *testing.T,
) {
	shapes := map[string]int{"healthy": 0, "single": 1, "compound": 3, "many": 8}

	for name, n := range shapes {
		var faults []*FaultLifecycle

		for i := 0; i < n; i++ {
			faults = append(faults, mustFault(t, name+string(rune('a'+i)), ExpectedRequired))
		}

		ep := mustEpisode(t, name, faults...)
		runEpisode(t, ep, outcomeDriver(cleanOutcomes(faults...)))

		assertCanonicalPath(t, ep)
	}
}

// Invalid and finding-bearing outcomes still traverse the same path up to
// VALIDATING; only the verdict chooses ARCHIVING or INVALID.
func TestTraversalVerdictSelectsTerminal(
	t *testing.T,
) {
	cases := []struct {
		name     string
		outcome  FaultOutcome
		expected ExpectedEffect
		want     EpisodeState
	}{
		{"required effect missing", FaultOutcome{Actuation: aA, Effect: eN, Recovery: rR}, xR, EpisodeInvalid},
		{"permitted isolated", FaultOutcome{Actuation: aA, Effect: eN, Recovery: rR}, xP, EpisodeArchived},
		{"recovery not observed", FaultOutcome{Actuation: aA, Effect: eO, Recovery: rN}, xR, EpisodeArchived},
		{"recovery unverifiable", FaultOutcome{Actuation: aA, Effect: eO, Recovery: rU}, xR, EpisodeInvalid},
		{"actuation unverifiable", FaultOutcome{Actuation: aU, Effect: eO, Recovery: rR}, xR, EpisodeInvalid},
	}

	for _, tc := range cases {
		tc := tc

		t.Run(tc.name, func(t *testing.T) {
			f := mustFault(t, "f", tc.expected)
			ep := mustEpisode(t, "ep", f)

			runEpisode(t, ep, outcomeDriver(map[string]FaultOutcome{"f": tc.outcome}))

			history := ep.History()
			prefix := EpisodePath()[:10]

			if !reflect.DeepEqual(history[:10], prefix) {
				t.Fatalf("path prefix=%v want %v", history[:10], prefix)
			}

			if ep.State() != tc.want {
				t.Fatalf("terminal=%s want %s", ep.State(), tc.want)
			}
		})
	}
}

// A fault that fails before ACTIVE and one that fails recovery run alongside
// a clean fault; the lifecycle failure states feed the verdict.
func TestTraversalFaultFailureStates(
	t *testing.T,
) {
	good := mustFault(t, "good", ExpectedRequired)
	noInject := mustFault(t, "no-inject", ExpectedRequired)
	stuck := mustFault(t, "stuck", ExpectedRequired)
	ep := mustEpisode(t, "failures", good, noInject, stuck)

	driver := func(_ context.Context, f *FaultLifecycle) error {
		switch f.ID() {
		case "no-inject":
			return steps(adv(f, FaultPrepared), adv(f, FaultActuationFailed))
		case "stuck":
			if err := activate(f, ActuationApplied); err != nil {
				return err
			}

			return steps(recEff(f, EffectObserved), adv(f, FaultRecoveryRequested), adv(f, FaultRecoveryFailed))
		default:
			if err := activate(f, ActuationApplied); err != nil {
				return err
			}

			return recoverFully(f, EffectObserved, RecoveryRecovered)
		}
	}

	verdict := runEpisode(t, ep, driver)

	if ep.State() != EpisodeInvalid {
		t.Fatalf("state=%s want INVALID", ep.State())
	}

	want := []InvalidReason{
		{FaultID: "no-inject", Code: ReasonActuationNotApplied},
		{FaultID: "stuck", Code: ReasonRecoveryUnverifiable},
	}

	if !reflect.DeepEqual(verdict.Reasons, want) {
		t.Fatalf("reasons=%v want %v", verdict.Reasons, want)
	}

	if got := noInject.History(); !reflect.DeepEqual(got, []FaultState{FaultPlanned, FaultPrepared, FaultActuationFailed}) {
		t.Fatalf("no-inject path=%v", got)
	}

	if got := stuck.History(); got[len(got)-1] != FaultRecoveryFailed {
		t.Fatalf("stuck path=%v", got)
	}
}
