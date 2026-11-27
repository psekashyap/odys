package episode

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
)

// FaultDriver advances one fault lifecycle. The scheduler runs one driver per
// fault, each on its own goroutine, so lifecycles progress independently and
// may overlap: one fault may be recovering while another becomes active.
type FaultDriver func(
	ctx context.Context,
	fault *FaultLifecycle,
) error

// InterventionScheduler runs the independent fault lifecycles of one episode
// underneath OBSERVING. A healthy episode has a scheduler with no faults.
type InterventionScheduler struct {
	faults  []*FaultLifecycle
	bound   atomic.Bool
	started atomic.Bool

	recoveryPhase chan struct{}
	done          chan struct{}

	mu             sync.Mutex
	recoveryClosed bool
	driverErrors   map[string]error
}

func NewInterventionScheduler(
	faults ...*FaultLifecycle,
) (*InterventionScheduler, error) {
	s := &InterventionScheduler{
		faults:        append([]*FaultLifecycle(nil), faults...),
		recoveryPhase: make(chan struct{}),
		done:          make(chan struct{}),
		driverErrors:  map[string]error{},
	}

	seen := make(map[string]bool, len(faults))

	for _, f := range faults {
		if f == nil {
			return nil, schedulerError("create", "nil fault lifecycle")
		}

		if seen[f.id] {
			return nil, schedulerError("create", "duplicate fault id "+f.id)
		}

		seen[f.id] = true
	}

	// Check and attach under each fault's lock so a lifecycle can never be
	// owned by two schedulers. Roll back on the first refusal.
	for i, f := range s.faults {
		f.mu.Lock()

		reason := ""

		if f.scheduler != nil {
			reason = "fault " + f.id + " already scheduled"
		} else if f.state != FaultPlanned {
			reason = "fault " + f.id + " is not PLANNED"
		} else {
			f.scheduler = s
		}

		f.mu.Unlock()

		if reason != "" {
			for _, attached := range s.faults[:i] {
				attached.mu.Lock()
				attached.scheduler = nil
				attached.mu.Unlock()
			}

			return nil, schedulerError("create", reason)
		}
	}

	return s, nil
}

func schedulerError(
	operation string,
	reason string,
) error {
	return &OperationError{
		Machine:   MachineEpisode,
		Subject:   "intervention_scheduler",
		Operation: operation,
		Reason:    reason,
	}
}

func (s *InterventionScheduler) Faults() []*FaultLifecycle {
	return append([]*FaultLifecycle(nil), s.faults...)
}

func (s *InterventionScheduler) Started() bool { return s.started.Load() }

// RecoveryPhaseReached is closed once the scheduler has started and every
// fault is in a recovery-phase state. With no faults it closes on start.
func (s *InterventionScheduler) RecoveryPhaseReached() <-chan struct{} {
	return s.recoveryPhase
}

// Done is closed once every driver goroutine has returned.
func (s *InterventionScheduler) Done() <-chan struct{} {
	return s.done
}

func (s *InterventionScheduler) DriverErrors() map[string]error {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make(map[string]error, len(s.driverErrors))

	for id, err := range s.driverErrors {
		out[id] = err
	}

	return out
}

func (s *InterventionScheduler) inRecoveryPhase() bool {
	select {
	case <-s.recoveryPhase:
		return true
	default:
		return false
	}
}

// complete reports whether all drivers returned and all lifecycles are
// terminal.
func (s *InterventionScheduler) complete() bool {
	select {
	case <-s.done:
	default:
		return false
	}

	for _, f := range s.faults {
		if !f.Terminal() {
			return false
		}
	}

	return true
}

func (s *InterventionScheduler) outcomes() []FaultOutcome {
	out := make([]FaultOutcome, 0, len(s.faults))

	for _, f := range s.faults {
		out = append(out, f.Outcome())
	}

	return out
}

// start is reachable only through Episode.StartInterventions, which requires
// the episode to be OBSERVING.
func (s *InterventionScheduler) start(
	ctx context.Context,
	driver FaultDriver,
) error {
	if len(s.faults) > 0 && driver == nil {
		return schedulerError("start", "nil fault driver")
	}

	if !s.started.CompareAndSwap(false, true) {
		return schedulerError("start", "already started")
	}

	var wg sync.WaitGroup

	for _, f := range s.faults {
		wg.Add(1)

		go func(f *FaultLifecycle) {
			defer wg.Done()

			defer func() {
				if r := recover(); r != nil {
					s.recordDriverError(f.id, fmt.Errorf("fault driver panic: %v", r))
				}
			}()

			if err := driver(ctx, f); err != nil {
				s.recordDriverError(f.id, err)
			}
		}(f)
	}

	go func() {
		wg.Wait()
		close(s.done)
	}()

	// Covers the empty fault set and any fault already in recovery phase.
	s.notify()

	return nil
}

func (s *InterventionScheduler) recordDriverError(
	id string,
	err error,
) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.driverErrors[id] = err
}

// notify closes RecoveryPhaseReached exactly once, when every fault is in a
// recovery-phase state. Lock order: scheduler.mu, then each fault.mu.
func (s *InterventionScheduler) notify() {
	if !s.started.Load() {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.recoveryClosed {
		return
	}

	for _, f := range s.faults {
		if !faultRecoveryPhase[f.State()] {
			return
		}
	}

	s.recoveryClosed = true
	close(s.recoveryPhase)
}
