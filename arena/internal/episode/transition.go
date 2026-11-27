// Package episode freezes the Day-5 episode lifecycle architecture: the
// episode state machine, the post-archive run envelope, the per-fault
// lifecycle, the outcome enumerations and the pure verdict derivation.
//
// Every legal transition is declared as data in a transitionTable. Code never
// decides legality with switch statements; it looks edges up in the tables.
package episode

import (
	"errors"
	"fmt"
)

type Machine string

const (
	MachineEpisode     Machine = "episode"
	MachineRunEnvelope Machine = "run_envelope"
	MachineFault       Machine = "fault"
)

var (
	ErrIllegalTransition = errors.New(
		"illegal state transition",
	)

	ErrGuardRejected = errors.New(
		"state transition guard rejected",
	)

	ErrOperationRejected = errors.New(
		"operation rejected in current state",
	)
)

// IllegalTransitionError reports an edge that is absent from a machine's
// legal-transition table, including any edge out of a terminal state.
type IllegalTransitionError struct {
	Machine Machine
	Subject string
	From    string
	To      string
}

func (e *IllegalTransitionError) Error() string {
	return fmt.Sprintf(
		"%s %q: illegal transition %s -> %s",
		e.Machine,
		e.Subject,
		e.From,
		e.To,
	)
}

func (e *IllegalTransitionError) Is(
	target error,
) bool {
	return target == ErrIllegalTransition
}

// GuardError reports a legal edge whose precondition is not satisfied.
type GuardError struct {
	Machine Machine
	Subject string
	From    string
	To      string
	Guard   string
}

func (e *GuardError) Error() string {
	return fmt.Sprintf(
		"%s %q: transition %s -> %s rejected by guard %s",
		e.Machine,
		e.Subject,
		e.From,
		e.To,
		e.Guard,
	)
}

func (e *GuardError) Is(
	target error,
) bool {
	return target == ErrGuardRejected
}

// OperationError reports a non-transition operation attempted in a state
// that does not permit it, or with an argument the machine refuses.
type OperationError struct {
	Machine   Machine
	Subject   string
	Operation string
	State     string
	Reason    string
}

func (e *OperationError) Error() string {
	return fmt.Sprintf(
		"%s %q: %s rejected in state %s: %s",
		e.Machine,
		e.Subject,
		e.Operation,
		e.State,
		e.Reason,
	)
}

func (e *OperationError) Is(
	target error,
) bool {
	return target == ErrOperationRejected
}

// transitionTable maps every known state to its legal successors. A state
// with an empty successor list is terminal. A state missing from the table
// is unknown and has no legal edges in either direction.
type transitionTable[S ~string] map[S][]S

func (t transitionTable[S]) known(
	s S,
) bool {
	_, ok := t[s]

	return ok
}

func (t transitionTable[S]) terminal(
	s S,
) bool {
	next, ok := t[s]

	return ok && len(next) == 0
}

func (t transitionTable[S]) allows(
	from S,
	to S,
) bool {
	if !t.known(to) {
		return false
	}

	for _, candidate := range t[from] {
		if candidate == to {
			return true
		}
	}

	return false
}

type edge[S ~string] struct {
	from S
	to   S
}
