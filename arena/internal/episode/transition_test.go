package episode

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

// Independent copies of the frozen contract. The production tables must
// match these exactly; the tests below then exercise every pair of states.
var (
	specEpisodeEdges = map[EpisodeState][]EpisodeState{
		"CREATED":            {"MATERIALIZED", "FAILED", "ABORTED"},
		"MATERIALIZED":       {"DEPLOYING", "FAILED", "ABORTED"},
		"DEPLOYING":          {"READY", "FAILED", "ABORTED"},
		"READY":              {"WARMING", "FAILED", "ABORTED"},
		"WARMING":            {"BASELINE_CAPTURED", "FAILED", "ABORTED"},
		"BASELINE_CAPTURED":  {"TRUTH_SEALED", "FAILED", "ABORTED"},
		"TRUTH_SEALED":       {"OBSERVING", "FAILED", "ABORTED"},
		"OBSERVING":          {"RECOVERY_OBSERVING", "FAILED", "ABORTED"},
		"RECOVERY_OBSERVING": {"VALIDATING", "FAILED", "ABORTED"},
		"VALIDATING":         {"ARCHIVING", "INVALID", "FAILED", "ABORTED"},
		"ARCHIVING":          {"ARCHIVED", "FAILED", "ABORTED"},
		"ARCHIVED":           {},
		"INVALID":            {},
		"FAILED":             {},
		"ABORTED":            {},
	}

	specFaultEdges = map[FaultState][]FaultState{
		"PLANNED":            {"PREPARED", "ACTUATION_FAILED"},
		"PREPARED":           {"ACTIVE", "ACTUATION_FAILED"},
		"ACTIVE":             {"RECOVERY_REQUESTED"},
		"RECOVERY_REQUESTED": {"REMOVED", "RECOVERY_FAILED"},
		"REMOVED":            {"RECOVERY_VERIFIED", "RECOVERY_FAILED"},
		"RECOVERY_VERIFIED":  {},
		"ACTUATION_FAILED":   {},
		"RECOVERY_FAILED":    {},
	}

	specEnvelopeEdges = map[EnvelopeState][]EnvelopeState{
		"ARCHIVED":       {"DESTROYING", "FAILED_CLEANUP"},
		"DESTROYING":     {"DESTROYED", "FAILED_CLEANUP"},
		"DESTROYED":      {"COMPLETE"},
		"COMPLETE":       {},
		"FAILED_CLEANUP": {},
	}
)

func contains[S comparable](list []S, s S) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}

	return false
}

func TestTransitionTablesMatchFrozenContract(
	t *testing.T,
) {
	if !reflect.DeepEqual(map[EpisodeState][]EpisodeState(episodeTransitions), specEpisodeEdges) {
		t.Fatalf("episode table diverges from frozen contract:\n%v", episodeTransitions)
	}

	if !reflect.DeepEqual(map[FaultState][]FaultState(faultTransitions), specFaultEdges) {
		t.Fatalf("fault table diverges from frozen contract:\n%v", faultTransitions)
	}

	if !reflect.DeepEqual(map[EnvelopeState][]EnvelopeState(envelopeTransitions), specEnvelopeEdges) {
		t.Fatalf("envelope table diverges from frozen contract:\n%v", envelopeTransitions)
	}

	for _, forbidden := range []EpisodeState{"EXECUTING", "DESTROYING", "DESTROYED", "COMPLETE", "FAILED_CLEANUP"} {
		if episodeTransitions.known(forbidden) {
			t.Errorf("episode machine must not contain %s", forbidden)
		}
	}

	path := EpisodePath()

	for i := 0; i+1 < len(path); i++ {
		if !episodeTransitions.allows(path[i], path[i+1]) {
			t.Errorf("canonical path edge %s -> %s not in table", path[i], path[i+1])
		}
	}

	if path[len(path)-1] != EpisodeArchived || !episodeTransitions.terminal(EpisodeArchived) {
		t.Fatalf("episode must end at terminal ARCHIVED")
	}
}

// episodeAt returns a fresh episode legitimately driven into state s.
func episodeAt(
	t *testing.T,
	s EpisodeState,
) *Episode {
	t.Helper()

	switch s {
	case EpisodeFailed, EpisodeAborted:
		ep := mustEpisode(t, "ep")
		mustAdvance(t, ep, s)

		return ep
	case EpisodeInvalid:
		f := mustFault(t, "f", ExpectedRequired)
		ep := mustEpisode(t, "ep", f)
		o := cleanOutcomes(f)
		o["f"] = FaultOutcome{Actuation: ActuationNotApplied, Effect: EffectNotObserved, Recovery: RecoveryRecovered}
		runEpisode(t, ep, outcomeDriver(o))

		return ep
	}

	ep := mustEpisode(t, "ep")

	for _, next := range EpisodePath()[1:] {
		if ep.State() == s {
			break
		}

		mustAdvance(t, ep, next)

		if next == EpisodeObserving {
			if err := ep.StartInterventions(context.Background(), nil); err != nil {
				t.Fatalf("StartInterventions: %v", err)
			}

			waitClosed(t, ep.Scheduler().Done(), "empty scheduler")
		}

		if next == EpisodeValidating {
			if _, err := ep.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
		}
	}

	if ep.State() != s {
		t.Fatalf("could not reach %s", s)
	}

	return ep
}

func TestEpisodeEveryStatePairLegalOrTypedIllegal(
	t *testing.T,
) {
	targets := []EpisodeState{"EXECUTING", "", "DESTROYED"}

	for s := range specEpisodeEdges {
		targets = append(targets, s)
	}

	for from, legal := range specEpisodeEdges {
		for _, to := range targets {
			ep := episodeAt(t, from)
			before := ep.History()

			err := ep.Advance(to)

			if contains(legal, to) {
				var illegal *IllegalTransitionError
				if errors.As(err, &illegal) {
					t.Fatalf("legal edge %s -> %s rejected as illegal", from, to)
				}

				continue
			}

			assertIllegal(t, err, MachineEpisode, string(from), string(to))

			if ep.State() != from || !reflect.DeepEqual(ep.History(), before) {
				t.Fatalf("illegal %s -> %s mutated episode", from, to)
			}
		}
	}
}

func faultAt(
	t *testing.T,
	s FaultState,
) *FaultLifecycle {
	t.Helper()

	f := mustFault(t, "f", ExpectedRequired)

	paths := map[FaultState][]func() error{
		FaultPlanned:           nil,
		FaultPrepared:          {adv(f, FaultPrepared)},
		FaultActive:            {adv(f, FaultPrepared), adv(f, FaultActive)},
		FaultRecoveryRequested: {adv(f, FaultPrepared), adv(f, FaultActive), adv(f, FaultRecoveryRequested)},
		FaultRemoved:           {adv(f, FaultPrepared), adv(f, FaultActive), adv(f, FaultRecoveryRequested), adv(f, FaultRemoved)},
		FaultRecoveryVerified: {
			adv(f, FaultPrepared), adv(f, FaultActive), adv(f, FaultRecoveryRequested), adv(f, FaultRemoved),
			recRec(f, RecoveryRecovered), adv(f, FaultRecoveryVerified),
		},
		FaultActuationFailed: {adv(f, FaultActuationFailed)},
		FaultRecoveryFailed:  {adv(f, FaultPrepared), adv(f, FaultActive), adv(f, FaultRecoveryRequested), adv(f, FaultRecoveryFailed)},
	}

	ops, ok := paths[s]
	if !ok {
		t.Fatalf("no path to %s", s)
	}

	if err := steps(ops...); err != nil {
		t.Fatalf("driving fault to %s: %v", s, err)
	}

	return f
}

func TestFaultEveryStatePairLegalOrTypedIllegal(
	t *testing.T,
) {
	targets := []FaultState{"", "EXECUTING", "INJECTED"}

	for s := range specFaultEdges {
		targets = append(targets, s)
	}

	for from, legal := range specFaultEdges {
		for _, to := range targets {
			f := faultAt(t, from)
			before := f.History()

			err := f.Advance(to)

			if contains(legal, to) {
				var illegal *IllegalTransitionError
				if errors.As(err, &illegal) {
					t.Fatalf("legal fault edge %s -> %s rejected as illegal", from, to)
				}

				continue
			}

			assertIllegal(t, err, MachineFault, string(from), string(to))

			if f.State() != from || !reflect.DeepEqual(f.History(), before) {
				t.Fatalf("illegal %s -> %s mutated fault", from, to)
			}
		}
	}
}

func envelopeAt(
	t *testing.T,
	s EnvelopeState,
) *RunEnvelope {
	t.Helper()

	ep := mustEpisode(t, "ep")
	runEpisode(t, ep, nil)

	sealed, err := ep.Seal()
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	env, err := NewRunEnvelope(sealed)
	if err != nil {
		t.Fatalf("NewRunEnvelope: %v", err)
	}

	paths := map[EnvelopeState][]EnvelopeState{
		EnvelopeArchived:      nil,
		EnvelopeDestroying:    {EnvelopeDestroying},
		EnvelopeDestroyed:     {EnvelopeDestroying, EnvelopeDestroyed},
		EnvelopeComplete:      {EnvelopeDestroying, EnvelopeDestroyed, EnvelopeComplete},
		EnvelopeFailedCleanup: {EnvelopeDestroying, EnvelopeFailedCleanup},
	}

	for _, next := range paths[s] {
		if err := env.Advance(next); err != nil {
			t.Fatalf("envelope advance %s: %v", next, err)
		}
	}

	return env
}

func TestEnvelopeEveryStatePairLegalOrTypedIllegal(
	t *testing.T,
) {
	targets := []EnvelopeState{"", "VALIDATING", "INVALID"}

	for s := range specEnvelopeEdges {
		targets = append(targets, s)
	}

	for from, legal := range specEnvelopeEdges {
		for _, to := range targets {
			env := envelopeAt(t, from)
			before := env.History()

			err := env.Advance(to)

			if contains(legal, to) {
				if err != nil {
					t.Fatalf("legal envelope edge %s -> %s: %v", from, to, err)
				}

				continue
			}

			assertIllegal(t, err, MachineRunEnvelope, string(from), string(to))

			if env.State() != from || !reflect.DeepEqual(env.History(), before) {
				t.Fatalf("illegal %s -> %s mutated envelope", from, to)
			}
		}
	}
}

func TestEpisodeGuards(
	t *testing.T,
) {
	t.Run("recovery observing requires interventions started", func(t *testing.T) {
		ep := episodeAt(t, EpisodeTruthSealed)
		mustAdvance(t, ep, EpisodeObserving)

		assertGuard(t, ep.Advance(EpisodeRecoveryObserving), "interventions_in_recovery_phase")
	})

	t.Run("validating requires interventions complete", func(t *testing.T) {
		f := mustFault(t, "f", ExpectedRequired)
		ep := mustEpisode(t, "ep", f)
		mustAdvance(t, ep, EpisodePath()[1:8]...)

		release := make(chan struct{})
		driver := func(ctx context.Context, f *FaultLifecycle) error {
			if err := activate(f, ActuationApplied); err != nil {
				return err
			}

			if err := steps(recEff(f, EffectObserved), adv(f, FaultRecoveryRequested)); err != nil {
				return err
			}

			if err := await(ctx, release, "release"); err != nil {
				return err
			}

			return steps(adv(f, FaultRemoved), recRec(f, RecoveryRecovered), adv(f, FaultRecoveryVerified))
		}

		if err := ep.StartInterventions(context.Background(), driver); err != nil {
			t.Fatal(err)
		}

		waitClosed(t, ep.Scheduler().RecoveryPhaseReached(), "recovery phase")
		mustAdvance(t, ep, EpisodeRecoveryObserving)

		assertGuard(t, ep.Advance(EpisodeValidating), "interventions_complete")

		close(release)
		waitClosed(t, ep.Scheduler().Done(), "done")
		mustAdvance(t, ep, EpisodeValidating)
	})

	t.Run("archiving requires a recorded valid verdict", func(t *testing.T) {
		ep := mustEpisode(t, "ep")
		mustAdvance(t, ep, EpisodePath()[1:8]...)

		if err := ep.StartInterventions(context.Background(), nil); err != nil {
			t.Fatal(err)
		}

		waitClosed(t, ep.Scheduler().Done(), "done")
		mustAdvance(t, ep, EpisodeRecoveryObserving, EpisodeValidating)

		assertGuard(t, ep.Advance(EpisodeArchiving), "verdict_valid")
		assertGuard(t, ep.Advance(EpisodeInvalid), "verdict_invalid")

		if _, err := ep.Validate(); err != nil {
			t.Fatal(err)
		}

		assertGuard(t, ep.Advance(EpisodeInvalid), "verdict_invalid")

		_, err := ep.Validate()
		assertOperation(t, err)

		mustAdvance(t, ep, EpisodeArchiving)
	})

	t.Run("invalid verdict cannot archive", func(t *testing.T) {
		f := mustFault(t, "f", ExpectedRequired)
		ep := mustEpisode(t, "ep", f)
		mustAdvance(t, ep, EpisodePath()[1:8]...)

		o := cleanOutcomes(f)
		o["f"] = FaultOutcome{Actuation: ActuationApplied, Effect: EffectNotObserved, Recovery: RecoveryRecovered}

		if err := ep.StartInterventions(context.Background(), outcomeDriver(o)); err != nil {
			t.Fatal(err)
		}

		waitClosed(t, ep.Scheduler().Done(), "done")
		mustAdvance(t, ep, EpisodeRecoveryObserving, EpisodeValidating)

		if _, err := ep.Validate(); err != nil {
			t.Fatal(err)
		}

		assertGuard(t, ep.Advance(EpisodeArchiving), "verdict_valid")
		mustAdvance(t, ep, EpisodeInvalid)
	})

	t.Run("operations outside their state are rejected", func(t *testing.T) {
		ep := mustEpisode(t, "ep")

		assertOperation(t, ep.StartInterventions(context.Background(), nil))

		_, err := ep.Validate()
		assertOperation(t, err)

		_, err = ep.Seal()
		assertOperation(t, err)
	})
}

func TestFaultEntryRulesAndRecordWindows(
	t *testing.T,
) {
	t.Run("actuation failed records not applied", func(t *testing.T) {
		for _, from := range []FaultState{FaultPlanned, FaultPrepared} {
			f := faultAt(t, from)

			if err := f.Advance(FaultActuationFailed); err != nil {
				t.Fatal(err)
			}

			if got := f.Outcome().Actuation; got != ActuationNotApplied {
				t.Fatalf("from %s actuation=%s want NOT_APPLIED", from, got)
			}
		}
	})

	t.Run("active can never fail actuation directly", func(t *testing.T) {
		f := faultAt(t, FaultActive)
		assertIllegal(t, f.Advance(FaultActuationFailed), MachineFault, "ACTIVE", "ACTUATION_FAILED")
	})

	t.Run("recovery failed records recovery unverifiable", func(t *testing.T) {
		for _, from := range []FaultState{FaultRecoveryRequested, FaultRemoved} {
			f := faultAt(t, from)

			if err := f.Advance(FaultRecoveryFailed); err != nil {
				t.Fatal(err)
			}

			if got := f.Outcome().Recovery; got != RecoveryUnverifiable {
				t.Fatalf("from %s recovery=%s want RECOVERY_UNVERIFIABLE", from, got)
			}
		}
	})

	t.Run("recovery failed after recovery recorded is rejected", func(t *testing.T) {
		f := faultAt(t, FaultRemoved)

		if err := f.RecordRecovery(RecoveryRecovered); err != nil {
			t.Fatal(err)
		}

		assertGuard(t, f.Advance(FaultRecoveryFailed), "recovery_not_recorded")
	})

	t.Run("recovery verified requires a recovery outcome", func(t *testing.T) {
		f := faultAt(t, FaultRemoved)
		assertGuard(t, f.Advance(FaultRecoveryVerified), "recovery_outcome_recorded")
	})

	t.Run("record windows", func(t *testing.T) {
		windows := map[string]map[FaultState]bool{
			"actuation": {FaultActive: true, FaultRecoveryRequested: true, FaultRemoved: true},
			"effect":    {FaultActive: true, FaultRecoveryRequested: true, FaultRemoved: true},
			"recovery":  {FaultRemoved: true},
		}

		for field, allowed := range windows {
			for state := range specFaultEdges {
				f := faultAt(t, state)

				var err error

				switch field {
				case "actuation":
					if f.Outcome().Actuation != "" {
						continue
					}

					err = f.RecordActuation(ActuationApplied)
				case "effect":
					err = f.RecordEffect(EffectObserved)
				case "recovery":
					if f.Outcome().Recovery != "" {
						continue
					}

					err = f.RecordRecovery(RecoveryRecovered)
				}

				if allowed[state] && err != nil {
					t.Fatalf("%s in %s rejected: %v", field, state, err)
				}

				if !allowed[state] {
					assertOperation(t, err)
				}
			}
		}
	})

	t.Run("record once and known values only", func(t *testing.T) {
		f := faultAt(t, FaultRemoved)

		assertOperation(t, f.RecordActuation("PARTIAL"))
		assertOperation(t, f.RecordEffect(""))
		assertOperation(t, f.RecordRecovery("SORT_OF"))

		if err := steps(recAct(f, ActuationApplied), recEff(f, EffectObserved), recRec(f, RecoveryRecovered)); err != nil {
			t.Fatal(err)
		}

		assertOperation(t, f.RecordActuation(ActuationNotApplied))
		assertOperation(t, f.RecordEffect(EffectNotObserved))
		assertOperation(t, f.RecordRecovery(RecoveryNotObserved))

		want := FaultOutcome{"f", ExpectedRequired, ActuationApplied, EffectObserved, RecoveryRecovered}
		if got := f.Outcome(); got != want {
			t.Fatalf("outcome=%+v want %+v", got, want)
		}
	})

	t.Run("constructor rejects bad input", func(t *testing.T) {
		_, err := NewFaultLifecycle("", ExpectedRequired)
		assertOperation(t, err)

		_, err = NewFaultLifecycle("f", "")
		assertOperation(t, err)
	})
}
