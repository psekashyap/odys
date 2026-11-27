package episode

import (
	"sync"
)

type FaultState string

const (
	FaultPlanned           FaultState = "PLANNED"
	FaultPrepared          FaultState = "PREPARED"
	FaultActive            FaultState = "ACTIVE"
	FaultRecoveryRequested FaultState = "RECOVERY_REQUESTED"
	FaultRemoved           FaultState = "REMOVED"
	FaultRecoveryVerified  FaultState = "RECOVERY_VERIFIED"

	FaultActuationFailed FaultState = "ACTUATION_FAILED"
	FaultRecoveryFailed  FaultState = "RECOVERY_FAILED"
)

// faultTransitions is the frozen per-fault legal-transition table.
//
// ACTUATION_FAILED is reachable only before ACTIVE: once an intervention may
// have touched its target, the only way out is through recovery.
// RECOVERY_VERIFIED means verification ran and produced a RecoveryOutcome of
// any value; RECOVERY_FAILED means removal or verification could not run.
var faultTransitions = transitionTable[FaultState]{
	FaultPlanned:           {FaultPrepared, FaultActuationFailed},
	FaultPrepared:          {FaultActive, FaultActuationFailed},
	FaultActive:            {FaultRecoveryRequested},
	FaultRecoveryRequested: {FaultRemoved, FaultRecoveryFailed},
	FaultRemoved:           {FaultRecoveryVerified, FaultRecoveryFailed},
	FaultRecoveryVerified:  {},
	FaultActuationFailed:   {},
	FaultRecoveryFailed:    {},
}

// faultRecoveryPhase lists the states in which a fault no longer holds an
// unrequested active intervention. RECOVERY_OBSERVING may begin only when
// every scheduled fault is in one of these states.
var faultRecoveryPhase = map[FaultState]bool{
	FaultRecoveryRequested: true,
	FaultRemoved:           true,
	FaultRecoveryVerified:  true,
	FaultActuationFailed:   true,
	FaultRecoveryFailed:    true,
}

type outcomeField string

const (
	fieldActuation outcomeField = "actuation"
	fieldEffect    outcomeField = "effect"
	fieldRecovery  outcomeField = "recovery"
)

// faultRecordWindows lists the states in which each outcome may be recorded.
var faultRecordWindows = map[outcomeField]map[FaultState]bool{
	fieldActuation: {
		FaultActive:            true,
		FaultRecoveryRequested: true,
		FaultRemoved:           true,
	},
	fieldEffect: {
		FaultActive:            true,
		FaultRecoveryRequested: true,
		FaultRemoved:           true,
	},
	fieldRecovery: {
		FaultRemoved: true,
	},
}

// faultEntryRule is checked (guard) and then applied (effect) atomically
// with entry into its state.
type faultEntryRule struct {
	guard string
	check func(f *FaultLifecycle) bool
	apply func(f *FaultLifecycle)
}

var faultEntryRules = map[FaultState]faultEntryRule{
	// Reachable only from PLANNED/PREPARED, where actuation cannot have been
	// recorded, so the intervention is known not to have been applied.
	FaultActuationFailed: {
		guard: "actuation_not_recorded",
		check: func(f *FaultLifecycle) bool { return f.actuation == "" },
		apply: func(f *FaultLifecycle) { f.actuation = ActuationNotApplied },
	},
	// Removal or verification did not complete: recovery evidence is
	// inadequate by definition.
	FaultRecoveryFailed: {
		guard: "recovery_not_recorded",
		check: func(f *FaultLifecycle) bool { return f.recovery == "" },
		apply: func(f *FaultLifecycle) { f.recovery = RecoveryUnverifiable },
	},
	FaultRecoveryVerified: {
		guard: "recovery_outcome_recorded",
		check: func(f *FaultLifecycle) bool { return f.recovery != "" },
		apply: func(*FaultLifecycle) {},
	},
}

// FaultLifecycle is one independent per-fault state machine. It is safe for
// concurrent use.
type FaultLifecycle struct {
	id       string
	expected ExpectedEffect

	scheduler *InterventionScheduler

	mu        sync.Mutex
	state     FaultState
	history   []FaultState
	actuation ActuationStatus
	effect    EffectStatus
	recovery  RecoveryOutcome
}

func NewFaultLifecycle(
	id string,
	expected ExpectedEffect,
) (*FaultLifecycle, error) {
	if id == "" {
		return nil, &OperationError{
			Machine:   MachineFault,
			Operation: "create",
			Reason:    "empty fault id",
		}
	}

	if !expected.Valid() {
		return nil, &OperationError{
			Machine:   MachineFault,
			Subject:   id,
			Operation: "create",
			Reason:    "unknown expected effect " + string(expected),
		}
	}

	return &FaultLifecycle{
		id:       id,
		expected: expected,
		state:    FaultPlanned,
		history:  []FaultState{FaultPlanned},
	}, nil
}

func (f *FaultLifecycle) ID() string { return f.id }

func (f *FaultLifecycle) State() FaultState {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.state
}

func (f *FaultLifecycle) History() []FaultState {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]FaultState(nil), f.history...)
}

func (f *FaultLifecycle) Terminal() bool {
	return faultTransitions.terminal(f.State())
}

func (f *FaultLifecycle) Outcome() FaultOutcome {
	f.mu.Lock()
	defer f.mu.Unlock()

	return FaultOutcome{
		FaultID:   f.id,
		Expected:  f.expected,
		Actuation: f.actuation,
		Effect:    f.effect,
		Recovery:  f.recovery,
	}
}

// Advance moves the fault along one legal edge. A fault attached to an
// InterventionScheduler cannot move until that scheduler has started, which
// only happens while the episode is OBSERVING.
func (f *FaultLifecycle) Advance(
	to FaultState,
) error {
	f.mu.Lock()

	from := f.state
	scheduler := f.scheduler

	// started is atomic, so reading it under the fault lock cannot invert
	// the scheduler -> fault lock order used by notify.
	if scheduler != nil && !scheduler.started.Load() {
		f.mu.Unlock()

		return &GuardError{
			Machine: MachineFault,
			Subject: f.id,
			From:    string(from),
			To:      string(to),
			Guard:   "interventions_started",
		}
	}

	if !faultTransitions.allows(from, to) {
		f.mu.Unlock()

		return &IllegalTransitionError{
			Machine: MachineFault,
			Subject: f.id,
			From:    string(from),
			To:      string(to),
		}
	}

	if rule, ok := faultEntryRules[to]; ok {
		if !rule.check(f) {
			f.mu.Unlock()

			return &GuardError{
				Machine: MachineFault,
				Subject: f.id,
				From:    string(from),
				To:      string(to),
				Guard:   rule.guard,
			}
		}

		rule.apply(f)
	}

	f.state = to
	f.history = append(f.history, to)

	f.mu.Unlock()

	// Notify outside the fault lock: the scheduler reads every fault.
	if scheduler != nil {
		scheduler.notify()
	}

	return nil
}

func (f *FaultLifecycle) RecordActuation(
	status ActuationStatus,
) error {
	return f.record(fieldActuation, status.Valid(), func() bool {
		if f.actuation != "" {
			return false
		}

		f.actuation = status

		return true
	})
}

func (f *FaultLifecycle) RecordEffect(
	status EffectStatus,
) error {
	return f.record(fieldEffect, status.Valid(), func() bool {
		if f.effect != "" {
			return false
		}

		f.effect = status

		return true
	})
}

func (f *FaultLifecycle) RecordRecovery(
	outcome RecoveryOutcome,
) error {
	return f.record(fieldRecovery, outcome.Valid(), func() bool {
		if f.recovery != "" {
			return false
		}

		f.recovery = outcome

		return true
	})
}

func (f *FaultLifecycle) record(
	field outcomeField,
	valid bool,
	set func() bool,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	reject := func(reason string) error {
		return &OperationError{
			Machine:   MachineFault,
			Subject:   f.id,
			Operation: "record_" + string(field),
			State:     string(f.state),
			Reason:    reason,
		}
	}

	if !valid {
		return reject("unknown value")
	}

	if !faultRecordWindows[field][f.state] {
		return reject("outside record window")
	}

	if !set() {
		return reject("already recorded")
	}

	return nil
}
