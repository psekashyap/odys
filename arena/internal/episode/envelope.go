package episode

import (
	"sync"
)

type EnvelopeState string

const (
	EnvelopeArchived      EnvelopeState = "ARCHIVED"
	EnvelopeDestroying    EnvelopeState = "DESTROYING"
	EnvelopeDestroyed     EnvelopeState = "DESTROYED"
	EnvelopeComplete      EnvelopeState = "COMPLETE"
	EnvelopeFailedCleanup EnvelopeState = "FAILED_CLEANUP"
)

// envelopeTransitions is the frozen post-archive run-envelope table. It is a
// separate machine from the episode: nothing here can reach the episode.
var envelopeTransitions = transitionTable[EnvelopeState]{
	EnvelopeArchived:      {EnvelopeDestroying, EnvelopeFailedCleanup},
	EnvelopeDestroying:    {EnvelopeDestroyed, EnvelopeFailedCleanup},
	EnvelopeDestroyed:     {EnvelopeComplete},
	EnvelopeComplete:      {},
	EnvelopeFailedCleanup: {},
}

// envelopeCleanupOutcomes maps terminal envelope states to CleanupOutcome.
var envelopeCleanupOutcomes = map[EnvelopeState]CleanupOutcome{
	EnvelopeComplete:      CleanupClean,
	EnvelopeFailedCleanup: CleanupFailed,
}

// RunEnvelope carries post-archive operational state for one sealed episode.
// Episode validity lives in the sealed snapshot and never depends on the
// envelope reaching COMPLETE.
type RunEnvelope struct {
	episode SealedEpisode

	mu      sync.Mutex
	state   EnvelopeState
	history []EnvelopeState
}

func NewRunEnvelope(
	sealed SealedEpisode,
) (*RunEnvelope, error) {
	if !sealed.sealed || sealed.state != EpisodeArchived {
		return nil, &OperationError{
			Machine:   MachineRunEnvelope,
			Subject:   sealed.id,
			Operation: "create",
			State:     string(sealed.state),
			Reason:    "requires a sealed ARCHIVED episode",
		}
	}

	return &RunEnvelope{
		episode: sealed,
		state:   EnvelopeArchived,
		history: []EnvelopeState{EnvelopeArchived},
	}, nil
}

func (r *RunEnvelope) Episode() SealedEpisode {
	return SealedEpisode{
		sealed:   r.episode.sealed,
		id:       r.episode.id,
		state:    r.episode.state,
		history:  r.episode.History(),
		verdict:  r.episode.Verdict(),
		outcomes: r.episode.Outcomes(),
	}
}

func (r *RunEnvelope) State() EnvelopeState {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.state
}

func (r *RunEnvelope) History() []EnvelopeState {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]EnvelopeState(nil), r.history...)
}

// Cleanup returns the CleanupOutcome once the envelope is terminal.
func (r *RunEnvelope) Cleanup() (CleanupOutcome, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	outcome, ok := envelopeCleanupOutcomes[r.state]

	return outcome, ok
}

func (r *RunEnvelope) Advance(
	to EnvelopeState,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !envelopeTransitions.allows(r.state, to) {
		return &IllegalTransitionError{
			Machine: MachineRunEnvelope,
			Subject: r.episode.id,
			From:    string(r.state),
			To:      string(to),
		}
	}

	r.state = to
	r.history = append(r.history, to)

	return nil
}

// EnvelopeTransitionAllowed reports whether from -> to is an edge of the
// frozen post-archive run-envelope table. It is a read-only view of that
// table for durable projections; it adds no edge.
func EnvelopeTransitionAllowed(from, to EnvelopeState) bool {
	return envelopeTransitions.allows(from, to)
}

// Valid reports whether s is a declared envelope state.
func (s EnvelopeState) Valid() bool {
	_, ok := envelopeTransitions[s]

	return ok
}
