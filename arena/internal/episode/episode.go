package episode

import (
	"context"
	"sync"
)

type EpisodeState string

const (
	EpisodeCreated           EpisodeState = "CREATED"
	EpisodeMaterialized      EpisodeState = "MATERIALIZED"
	EpisodeDeploying         EpisodeState = "DEPLOYING"
	EpisodeReady             EpisodeState = "READY"
	EpisodeWarming           EpisodeState = "WARMING"
	EpisodeBaselineCaptured  EpisodeState = "BASELINE_CAPTURED"
	EpisodeTruthSealed       EpisodeState = "TRUTH_SEALED"
	EpisodeObserving         EpisodeState = "OBSERVING"
	EpisodeRecoveryObserving EpisodeState = "RECOVERY_OBSERVING"
	EpisodeValidating        EpisodeState = "VALIDATING"
	EpisodeArchiving         EpisodeState = "ARCHIVING"
	EpisodeArchived          EpisodeState = "ARCHIVED"

	EpisodeInvalid EpisodeState = "INVALID"
	EpisodeFailed  EpisodeState = "FAILED"
	EpisodeAborted EpisodeState = "ABORTED"
)

// episodeTransitions is the frozen episode legal-transition table. There is
// no EXECUTING state: interventions run underneath OBSERVING. The episode
// ends at ARCHIVED; post-archive operations belong to RunEnvelope. INVALID is
// decided only by the verdict at VALIDATING.
var episodeTransitions = transitionTable[EpisodeState]{
	EpisodeCreated:           {EpisodeMaterialized, EpisodeFailed, EpisodeAborted},
	EpisodeMaterialized:      {EpisodeDeploying, EpisodeFailed, EpisodeAborted},
	EpisodeDeploying:         {EpisodeReady, EpisodeFailed, EpisodeAborted},
	EpisodeReady:             {EpisodeWarming, EpisodeFailed, EpisodeAborted},
	EpisodeWarming:           {EpisodeBaselineCaptured, EpisodeFailed, EpisodeAborted},
	EpisodeBaselineCaptured:  {EpisodeTruthSealed, EpisodeFailed, EpisodeAborted},
	EpisodeTruthSealed:       {EpisodeObserving, EpisodeFailed, EpisodeAborted},
	EpisodeObserving:         {EpisodeRecoveryObserving, EpisodeFailed, EpisodeAborted},
	EpisodeRecoveryObserving: {EpisodeValidating, EpisodeFailed, EpisodeAborted},
	EpisodeValidating:        {EpisodeArchiving, EpisodeInvalid, EpisodeFailed, EpisodeAborted},
	EpisodeArchiving:         {EpisodeArchived, EpisodeFailed, EpisodeAborted},
	EpisodeArchived:          {},
	EpisodeInvalid:           {},
	EpisodeFailed:            {},
	EpisodeAborted:           {},
}

// episodePath is the single happy path every episode, healthy or faulted,
// traverses.
var episodePath = []EpisodeState{
	EpisodeCreated,
	EpisodeMaterialized,
	EpisodeDeploying,
	EpisodeReady,
	EpisodeWarming,
	EpisodeBaselineCaptured,
	EpisodeTruthSealed,
	EpisodeObserving,
	EpisodeRecoveryObserving,
	EpisodeValidating,
	EpisodeArchiving,
	EpisodeArchived,
}

func EpisodePath() []EpisodeState {
	return append([]EpisodeState(nil), episodePath...)
}

type episodeGuard struct {
	name  string
	check func(e *Episode) bool
}

// episodeGuards are preconditions on specific legal edges. They never add
// edges; an edge absent from episodeTransitions is illegal regardless.
var episodeGuards = map[edge[EpisodeState]]episodeGuard{
	{EpisodeObserving, EpisodeRecoveryObserving}: {
		name: "interventions_in_recovery_phase",
		check: func(e *Episode) bool {
			return e.scheduler.Started() && e.scheduler.inRecoveryPhase()
		},
	},
	{EpisodeRecoveryObserving, EpisodeValidating}: {
		name:  "interventions_complete",
		check: func(e *Episode) bool { return e.scheduler.complete() },
	},
	{EpisodeValidating, EpisodeArchiving}: {
		name:  "verdict_valid",
		check: func(e *Episode) bool { return e.verdict != nil && e.verdict.Validity == Valid },
	},
	{EpisodeValidating, EpisodeInvalid}: {
		name:  "verdict_invalid",
		check: func(e *Episode) bool { return e.verdict != nil && e.verdict.Validity == Invalid },
	},
}

// Episode is the episode state machine. It is safe for concurrent use.
// Lock order: episode.mu, then scheduler.mu, then fault.mu.
type Episode struct {
	id        string
	scheduler *InterventionScheduler

	mu      sync.Mutex
	state   EpisodeState
	history []EpisodeState
	verdict *Verdict
}

// NewEpisode binds an episode to its InterventionScheduler. Healthy episodes
// pass a scheduler with no faults; there is no separate healthy path.
func NewEpisode(
	id string,
	scheduler *InterventionScheduler,
) (*Episode, error) {
	if id == "" {
		return nil, &OperationError{
			Machine:   MachineEpisode,
			Operation: "create",
			Reason:    "empty episode id",
		}
	}

	if scheduler == nil {
		return nil, &OperationError{
			Machine:   MachineEpisode,
			Subject:   id,
			Operation: "create",
			Reason:    "nil intervention scheduler",
		}
	}

	if !scheduler.bound.CompareAndSwap(false, true) {
		return nil, &OperationError{
			Machine:   MachineEpisode,
			Subject:   id,
			Operation: "create",
			Reason:    "intervention scheduler already bound to an episode",
		}
	}

	return &Episode{
		id:        id,
		scheduler: scheduler,
		state:     EpisodeCreated,
		history:   []EpisodeState{EpisodeCreated},
	}, nil
}

func (e *Episode) ID() string { return e.id }

func (e *Episode) Scheduler() *InterventionScheduler { return e.scheduler }

func (e *Episode) State() EpisodeState {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.state
}

func (e *Episode) History() []EpisodeState {
	e.mu.Lock()
	defer e.mu.Unlock()

	return append([]EpisodeState(nil), e.history...)
}

func (e *Episode) Verdict() (Verdict, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.verdict == nil {
		return Verdict{}, false
	}

	return e.verdict.clone(), true
}

func (e *Episode) Advance(
	to EpisodeState,
) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	from := e.state

	if !episodeTransitions.allows(from, to) {
		return &IllegalTransitionError{
			Machine: MachineEpisode,
			Subject: e.id,
			From:    string(from),
			To:      string(to),
		}
	}

	if guard, ok := episodeGuards[edge[EpisodeState]{from, to}]; ok && !guard.check(e) {
		return &GuardError{
			Machine: MachineEpisode,
			Subject: e.id,
			From:    string(from),
			To:      string(to),
			Guard:   guard.name,
		}
	}

	e.state = to
	e.history = append(e.history, to)

	return nil
}

// StartInterventions starts the scheduler. It is legal only in OBSERVING and
// is required for every episode, including healthy ones with no faults.
func (e *Episode) StartInterventions(
	ctx context.Context,
	driver FaultDriver,
) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.state != EpisodeObserving {
		return e.operationError("start_interventions", "requires OBSERVING")
	}

	return e.scheduler.start(ctx, driver)
}

// Validate derives the verdict from the recorded fault outcomes using the
// pure DeriveVerdict function. It is legal once, in VALIDATING.
func (e *Episode) Validate() (Verdict, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.state != EpisodeValidating {
		return Verdict{}, e.operationError("validate", "requires VALIDATING")
	}

	if e.verdict != nil {
		return Verdict{}, e.operationError("validate", "verdict already recorded")
	}

	verdict := DeriveVerdict(e.scheduler.outcomes())
	e.verdict = &verdict

	return verdict.clone(), nil
}

// Seal returns an immutable snapshot of an ARCHIVED episode.
func (e *Episode) Seal() (SealedEpisode, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.state != EpisodeArchived {
		return SealedEpisode{}, e.operationError("seal", "requires ARCHIVED")
	}

	return SealedEpisode{
		sealed:   true,
		id:       e.id,
		state:    e.state,
		history:  append([]EpisodeState(nil), e.history...),
		verdict:  e.verdict.clone(),
		outcomes: e.scheduler.outcomes(),
	}, nil
}

func (e *Episode) operationError(
	operation string,
	reason string,
) error {
	return &OperationError{
		Machine:   MachineEpisode,
		Subject:   e.id,
		Operation: operation,
		State:     string(e.state),
		Reason:    reason,
	}
}

// SealedEpisode is a value snapshot of an ARCHIVED episode. It holds no
// reference to the live Episode, and every accessor returns a copy, so no
// post-archive operation can mutate it.
type SealedEpisode struct {
	sealed   bool
	id       string
	state    EpisodeState
	history  []EpisodeState
	verdict  Verdict
	outcomes []FaultOutcome
}

func (s SealedEpisode) ID() string { return s.id }

func (s SealedEpisode) State() EpisodeState { return s.state }

func (s SealedEpisode) History() []EpisodeState {
	return append([]EpisodeState(nil), s.history...)
}

func (s SealedEpisode) Verdict() Verdict { return s.verdict.clone() }

func (s SealedEpisode) Outcomes() []FaultOutcome {
	return append([]FaultOutcome(nil), s.outcomes...)
}
