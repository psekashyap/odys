package fault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// This file is the generic actuator contract suite. It is applied unmodified
// to every actuator: a test builds a ContractSubject and runs each
// ContractCase as a subtest. Every case builds its own world from
// provider.Fake and controlstate.Fake; no real provider is ever touched.
//
// The suite is the CONTRACT_VERIFIED qualification harness: it resolves the
// subject by exact ID through Registry.ResolveForQualification in a private
// registry.
//
// A "process" is a fresh registry, actuator, Resolver and Controller built
// over the same Fake target and Fake store. Discarding a process and building
// another is a controller restart.

// ContractEnv is what a fresh process hands an actuator constructor.
type ContractEnv struct {
	Resolver provider.Resolver
	Now      func() time.Time
}

type ContractSubject struct {
	// Descriptor is the actuator's registration, including its declared
	// RecoveryMode. The suite branches on that declaration.
	Descriptor Descriptor
	Params     map[string]int64
	// NewActuator builds a fresh actuator instance, as a restarted process
	// would. It must not share per-fault state between instances.
	NewActuator func(env ContractEnv) Actuator
}

type ContractCase struct {
	Name string
	Run  func(ctx context.Context) error
}

// Contract case names. Tests may refer to them to prove the suite has teeth.
const (
	CaseDuplicateInject     = "duplicate_inject_single_mutation"
	CaseDuplicateRecover    = "duplicate_recover_safe"
	CaseRestartInjectRecov  = "restart_between_inject_and_recover"
	CaseRestartEveryCall    = "restart_between_every_lifecycle_call"
	CaseLegalReporting      = "legal_status_and_lifecycle_reporting"
	CaseRecoveryModeBranch  = "recovery_mode_branch"
	CaseCASConflict         = "control_state_cas_conflict"
	CasePersistedDeadlines  = "persisted_absolute_deadlines_no_secrets"
	contractEpisodeID       = "ep-contract"
	contractTargetRef       = provider.Ref("contract/target")
	contractFaultTTL        = 30 * time.Second
	contractRecoveryGrace   = 30 * time.Second
	contractObservationStep = time.Second
)

var contractEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// ContractCases returns the complete generic contract suite for one subject.
func ContractCases(s ContractSubject) []ContractCase {
	cases := []struct {
		name string
		run  func(ctx context.Context, w *contractWorld) error
	}{
		{CaseDuplicateInject, caseDuplicateInject},
		{CaseDuplicateRecover, caseDuplicateRecover},
		{CaseRestartInjectRecov, caseRestartInjectRecover},
		{CaseRestartEveryCall, caseRestartEveryCall},
		{CaseLegalReporting, caseLegalReporting},
		{CaseRecoveryModeBranch, caseRecoveryModeBranch},
		{CaseCASConflict, caseCASConflict},
		{CasePersistedDeadlines, casePersistedDeadlines},
	}

	out := make([]ContractCase, 0, len(cases))
	for _, c := range cases {
		c := c
		out = append(out, ContractCase{Name: c.name, Run: func(ctx context.Context) error {
			w, err := newContractWorld(s)
			if err != nil {
				return err
			}

			return c.run(ctx, w)
		}})
	}

	return out
}

type manualClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.t
}

func (c *manualClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.t = t
}

func (c *manualClock) Advance(d time.Duration) { c.Set(c.Now().Add(d)) }

type contractWorld struct {
	s       ContractSubject
	clock   *manualClock
	target  *provider.Fake
	store   *controlstate.Fake
	journal *historyStore
	spec    FaultSpec
}

// historyStore records every state the journal durably entered.
type historyStore struct {
	controlstate.Store

	mu     sync.Mutex
	states []episode.FaultState
}

func (h *historyStore) Create(ctx context.Context, rec controlstate.Record) (controlstate.Record, error) {
	return h.note(h.Store.Create(ctx, rec))
}

func (h *historyStore) CompareAndSwap(ctx context.Context, next controlstate.Record) (controlstate.Record, error) {
	return h.note(h.Store.CompareAndSwap(ctx, next))
}

func (h *historyStore) note(rec controlstate.Record, err error) (controlstate.Record, error) {
	if err == nil {
		h.mu.Lock()
		if n := len(h.states); n == 0 || h.states[n-1] != rec.State {
			h.states = append(h.states, rec.State)
		}
		h.mu.Unlock()
	}

	return rec, err
}

func (h *historyStore) path() []episode.FaultState {
	h.mu.Lock()
	defer h.mu.Unlock()

	return append([]episode.FaultState(nil), h.states...)
}

type contractProcess struct {
	act  Actuator
	res  Resolved
	ctrl *Controller
}

func newContractWorld(s ContractSubject) (*contractWorld, error) {
	if err := s.Descriptor.Validate(); err != nil {
		return nil, err
	}
	if s.NewActuator == nil {
		return nil, errors.New("contract subject has no actuator constructor")
	}

	clock := &manualClock{t: contractEpoch}
	target := provider.NewFake(clock.Now)
	if err := target.AddTarget(contractTargetRef, s.Descriptor.Provider); err != nil {
		return nil, err
	}

	store := controlstate.NewFake()

	return &contractWorld{
		s:       s,
		clock:   clock,
		target:  target,
		store:   store,
		journal: &historyStore{Store: store},
		spec: FaultSpec{
			EpisodeID:      contractEpisodeID,
			FaultID:        s.Descriptor.ID,
			IdempotencyKey: IdempotencyKeyFor(contractEpisodeID, s.Descriptor.ID),
			Params:         cloneParams(s.Params),
			Deadline:       contractEpoch.Add(contractFaultTTL),
		},
	}, nil
}

// process builds a fresh controller environment over the shared world.
func (w *contractWorld) process() (*contractProcess, error) {
	act := w.s.NewActuator(ContractEnv{Resolver: w.target, Now: w.clock.Now})
	if act == nil {
		return nil, errors.New("actuator constructor returned nil")
	}

	desc := w.s.Descriptor
	desc.Qualification = ContractVerified
	reg := NewRegistry()
	if err := reg.Register(desc, act); err != nil {
		return nil, err
	}
	res, err := reg.ResolveForQualification(desc.ID)
	if err != nil {
		return nil, err
	}
	ctrl, err := NewController(ControllerConfig{
		Store:         w.journal,
		Resolve:       reg.ResolveForQualification,
		Now:           w.clock.Now,
		RecoveryGrace: contractRecoveryGrace,
	})
	if err != nil {
		return nil, err
	}

	return &contractProcess{act: act, res: res, ctrl: ctrl}, nil
}

func (w *contractWorld) key() controlstate.Key {
	return controlstate.Key{EpisodeID: w.spec.EpisodeID, FaultID: w.spec.FaultID}
}

func (w *contractWorld) providerHandle(ctx context.Context) (provider.Handle, error) {
	return w.target.Resolve(ctx, contractTargetRef)
}

// injectActive runs a fresh process's controller Inject and requires ACTIVE.
func (w *contractWorld) injectActive(ctx context.Context) (controlstate.Record, error) {
	p, err := w.process()
	if err != nil {
		return controlstate.Record{}, err
	}
	ph, err := w.providerHandle(ctx)
	if err != nil {
		return controlstate.Record{}, err
	}
	rec, err := p.ctrl.Inject(ctx, p.res, w.spec, ph)
	if err != nil {
		return rec, fmt.Errorf("controller inject: %w", err)
	}
	if rec.State != episode.FaultActive || rec.Actuation != episode.ActuationApplied {
		return rec, fmt.Errorf("after inject: state %s actuation %s, want ACTIVE/APPLIED", rec.State, rec.Actuation)
	}

	return rec, nil
}

// clearFault makes the declared recovery mechanism clear the fault: the
// controller-less mechanisms by the passage of time (and the lease holder),
// CONTROLLER_RECONCILE by an explicit Recover from a fresh process.
func (w *contractWorld) clearFault(ctx context.Context) error {
	switch w.s.Descriptor.RecoveryMode {
	case TargetNativeTTL:
		w.clock.Set(w.spec.Deadline)
	case ExternalLeaseTTL:
		w.clock.Set(w.spec.Deadline)
		w.target.ExpireLeases()
	default:
		p, err := w.process()
		if err != nil {
			return err
		}
		if err := p.act.Recover(ctx, w.handle(ctx)); err != nil {
			return fmt.Errorf("recover: %w", err)
		}
	}

	return nil
}

// handle rebuilds the FaultHandle from the persisted record only.
func (w *contractWorld) handle(ctx context.Context) FaultHandle {
	rec, err := w.store.Get(ctx, w.key())
	if err != nil {
		return FaultHandle{}
	}

	return HandleFromRecord(rec)
}

func (w *contractWorld) counters() provider.Counters { return w.target.Counters(contractTargetRef) }

func (w *contractWorld) expectCreated(n int) error {
	if c := w.counters(); c.Created != n {
		return fmt.Errorf("target received %d mutations, want exactly %d (counters %+v)", c.Created, n, c)
	}

	return nil
}

func (w *contractWorld) expectPresent(n int) error {
	if c := w.counters(); c.Present != n {
		return fmt.Errorf("target holds %d present mutations, want %d (counters %+v)", c.Present, n, c)
	}

	return nil
}

// verifyToCompletion drives recovery verification with healthy traffic
// through the target and requires RECOVERY_VERIFIED/RECOVERED.
func (w *contractWorld) verifyToCompletion(ctx context.Context, ctrl *Controller) (controlstate.Record, error) {
	rec, err := ctrl.Reconcile(ctx, w.key())
	if err != nil {
		return rec, fmt.Errorf("reconcile to removal: %w", err)
	}
	if rec.State != episode.FaultRemoved {
		return rec, fmt.Errorf("after reconcile: state %s, want REMOVED", rec.State)
	}
	w.target.Exercise(contractTargetRef, 5)
	w.clock.Advance(contractObservationStep)
	rec, err = ctrl.Reconcile(ctx, w.key())
	if err != nil {
		return rec, fmt.Errorf("reconcile to verification: %w", err)
	}
	if rec.State != episode.FaultRecoveryVerified || rec.Recovery != episode.RecoveryRecovered {
		return rec, fmt.Errorf("after verification: state %s recovery %s, want RECOVERY_VERIFIED/RECOVERED", rec.State, rec.Recovery)
	}

	return rec, nil
}

func caseDuplicateInject(ctx context.Context, w *contractWorld) error {
	first, err := w.injectActive(ctx)
	if err != nil {
		return err
	}

	// Duplicate controller Inject, from the same and from a fresh process.
	for i := 0; i < 2; i++ {
		p, err := w.process()
		if err != nil {
			return err
		}
		ph, err := w.providerHandle(ctx)
		if err != nil {
			return err
		}
		rec, err := p.ctrl.Inject(ctx, p.res, w.spec, ph)
		if err != nil {
			return fmt.Errorf("duplicate controller inject: %w", err)
		}
		if rec.State != episode.FaultActive || rec.Version != first.Version {
			return fmt.Errorf("duplicate controller inject changed the journal: %s v%d", rec.State, rec.Version)
		}
	}

	// Duplicate direct Inject on the persisted handle, repeated on one
	// instance and across fresh instances.
	for i := 0; i < 3; i++ {
		p, err := w.process()
		if err != nil {
			return err
		}
		for j := 0; j < 2; j++ {
			status, err := p.act.Inject(ctx, w.handle(ctx))
			if err != nil {
				return fmt.Errorf("duplicate inject: %w", err)
			}
			if status != episode.ActuationApplied {
				return fmt.Errorf("duplicate inject reported %s, want APPLIED", status)
			}
		}
	}

	if err := w.expectCreated(1); err != nil {
		return err
	}
	if keys := w.target.Keys(contractTargetRef); len(keys) != 1 || keys[0] != w.spec.IdempotencyKey {
		return fmt.Errorf("target saw mutation keys %v, want only %s", keys, w.spec.IdempotencyKey)
	}

	return w.expectPresent(1)
}

func caseDuplicateRecover(ctx context.Context, w *contractWorld) error {
	if _, err := w.injectActive(ctx); err != nil {
		return err
	}

	for i := 0; i < 3; i++ {
		p, err := w.process()
		if err != nil {
			return err
		}
		if err := p.act.Recover(ctx, w.handle(ctx)); err != nil {
			return fmt.Errorf("recover call %d: %w", i+1, err)
		}
	}

	c := w.counters()
	if c.Reverted > 1 {
		return fmt.Errorf("duplicate recover removed %d times", c.Reverted)
	}
	if w.s.Descriptor.RecoveryMode == ControllerReconcile && (c.Reverted != 1 || c.Present != 0) {
		return fmt.Errorf("CONTROLLER_RECONCILE recover left counters %+v, want one removal and nothing present", c)
	}
	if err := w.clearFault(ctx); err != nil {
		return err
	}
	if err := w.expectPresent(0); err != nil {
		return err
	}

	return w.expectCreated(1)
}

func caseRestartInjectRecover(ctx context.Context, w *contractWorld) error {
	if _, err := w.injectActive(ctx); err != nil {
		return err
	}

	// The injecting process is gone. A fresh one requests recovery.
	p, err := w.process()
	if err != nil {
		return err
	}
	if _, err := p.ctrl.RequestRecovery(ctx, w.key()); err != nil {
		return fmt.Errorf("request recovery: %w", err)
	}
	if w.s.Descriptor.RecoveryMode != ControllerReconcile {
		if err := w.clearFault(ctx); err != nil {
			return err
		}
	}

	// And yet another fresh process finishes it.
	p, err = w.process()
	if err != nil {
		return err
	}
	if _, err := w.verifyToCompletion(ctx, p.ctrl); err != nil {
		return err
	}
	if err := w.expectPresent(0); err != nil {
		return err
	}

	return w.expectCreated(1)
}

// caseRestartEveryCall runs the full lifecycle with a fresh process for every
// actuator call and a handle rebuilt only from the persisted record.
func caseRestartEveryCall(ctx context.Context, w *contractWorld) error {
	p, err := w.process()
	if err != nil {
		return err
	}
	ph, err := w.providerHandle(ctx)
	if err != nil {
		return err
	}
	prepared, err := p.act.Prepare(ctx, w.spec, ph)
	if err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	if _, err := w.journal.Create(ctx, journalRecord(prepared, "", w.clock.Now(), contractRecoveryGrace)); err != nil {
		return err
	}
	if persisted := w.handle(ctx); !sameHandle(persisted, prepared) {
		return fmt.Errorf("persisted handle %+v differs from prepared %+v", persisted, prepared)
	}

	fresh := func() (Actuator, error) {
		p, err := w.process()
		if err != nil {
			return nil, err
		}

		return p.act, nil
	}

	act, err := fresh()
	if err != nil {
		return err
	}
	if status, err := act.Inject(ctx, w.handle(ctx)); err != nil || status != episode.ActuationApplied {
		return fmt.Errorf("inject after restart: %s, %v", status, err)
	}
	injectedAt := w.clock.Now()

	if act, err = fresh(); err != nil {
		return err
	}
	if status, _, err := act.ObserveActuation(ctx, w.handle(ctx)); err != nil || status != episode.ActuationApplied {
		return fmt.Errorf("observe actuation after restart: %s, %v", status, err)
	}

	w.target.Exercise(contractTargetRef, 5)
	w.clock.Advance(contractObservationStep)
	if act, err = fresh(); err != nil {
		return err
	}
	window := ObservationWindow{Start: injectedAt, End: w.clock.Now()}
	if status, _, err := act.ObserveEffect(ctx, w.handle(ctx), window); err != nil || status != episode.EffectObserved {
		return fmt.Errorf("observe effect after restart: %s, %v", status, err)
	}

	if err := w.clearFault(ctx); err != nil {
		return err
	}
	if act, err = fresh(); err != nil {
		return err
	}
	if err := act.Recover(ctx, w.handle(ctx)); err != nil {
		return fmt.Errorf("recover after restart: %w", err)
	}
	removedAt := w.clock.Now()

	if act, err = fresh(); err != nil {
		return err
	}
	if status, _, err := act.ObserveActuation(ctx, w.handle(ctx)); err != nil || status != episode.ActuationNotApplied {
		return fmt.Errorf("observe actuation after recovery: %s, %v", status, err)
	}

	w.target.Exercise(contractTargetRef, 5)
	w.clock.Advance(contractObservationStep)
	if act, err = fresh(); err != nil {
		return err
	}
	window = ObservationWindow{Start: removedAt, End: w.clock.Now()}
	if outcome, _, err := act.VerifyRecovery(ctx, w.handle(ctx), window); err != nil || outcome != episode.RecoveryRecovered {
		return fmt.Errorf("verify recovery after restart: %s, %v", outcome, err)
	}

	return w.expectCreated(1)
}

func caseLegalReporting(ctx context.Context, w *contractWorld) error {
	p, err := w.process()
	if err != nil {
		return err
	}
	ph, err := w.providerHandle(ctx)
	if err != nil {
		return err
	}

	// Contract violations are typed errors.
	bad := w.spec
	bad.Deadline = time.Time{}
	if _, err := p.act.Prepare(ctx, bad, ph); !errors.Is(err, ErrInvalidSpec) {
		return fmt.Errorf("prepare with invalid spec: %v, want ErrInvalidSpec", err)
	}
	other := provider.NewFake(w.clock.Now)
	if err := other.AddTarget("contract/other", provider.Kind("other_kind")); err != nil {
		return err
	}
	otherHandle, err := other.Resolve(ctx, "contract/other")
	if err != nil {
		return err
	}
	if _, err := p.act.Prepare(ctx, w.spec, otherHandle); !errors.Is(err, ErrProviderMismatch) {
		return fmt.Errorf("prepare with foreign provider: %v, want ErrProviderMismatch", err)
	}
	if _, err := p.act.Inject(ctx, FaultHandle{}); !errors.Is(err, ErrInvalidHandle) {
		return fmt.Errorf("inject with zero handle: %v, want ErrInvalidHandle", err)
	}

	h, err := p.act.Prepare(ctx, w.spec, ph)
	if err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	if h.RecoveryMode != w.s.Descriptor.RecoveryMode {
		return fmt.Errorf("prepared handle declares %s, registration declares %s", h.RecoveryMode, w.s.Descriptor.RecoveryMode)
	}
	if c := w.counters(); c.ApplyCalls != 0 || c.Created != 0 {
		return fmt.Errorf("prepare touched the target: %+v", c)
	}
	if _, _, err := p.act.ObserveEffect(ctx, h, ObservationWindow{Start: w.clock.Now(), End: w.clock.Now()}); !errors.Is(err, ErrInvalidWindow) {
		return fmt.Errorf("observe effect with empty window: %v, want ErrInvalidWindow", err)
	}

	if err := expectActuation(ctx, p.act, h, episode.ActuationNotApplied); err != nil {
		return fmt.Errorf("before inject: %w", err)
	}
	if _, err := w.journal.Create(ctx, journalRecord(h, "", w.clock.Now(), contractRecoveryGrace)); err != nil {
		return err
	}
	if status, err := p.act.Inject(ctx, h); err != nil || status != episode.ActuationApplied {
		return fmt.Errorf("inject: %s, %v", status, err)
	}
	injectedAt := w.clock.Now()
	if err := expectActuation(ctx, p.act, h, episode.ActuationApplied); err != nil {
		return fmt.Errorf("after inject: %w", err)
	}

	// A landed mutation with no traffic is not an observed effect.
	w.clock.Advance(contractObservationStep)
	quiet := ObservationWindow{Start: injectedAt, End: w.clock.Now()}
	if err := expectEffect(ctx, p.act, h, quiet, episode.EffectNotObserved); err != nil {
		return fmt.Errorf("no traffic: %w", err)
	}
	w.target.Exercise(contractTargetRef, 5)
	w.clock.Advance(contractObservationStep)
	busy := ObservationWindow{Start: injectedAt, End: w.clock.Now()}
	if err := expectEffect(ctx, p.act, h, busy, episode.EffectObserved); err != nil {
		return fmt.Errorf("with traffic: %w", err)
	}

	// An unreachable target is UNVERIFIABLE, never APPLIED or NOT_APPLIED.
	w.target.SetReachable(contractTargetRef, false)
	if err := expectActuation(ctx, p.act, h, episode.ActuationUnverifiable); err != nil {
		return fmt.Errorf("unreachable: %w", err)
	}
	if err := expectEffect(ctx, p.act, h, busy, episode.EffectUnverifiable); err != nil {
		return fmt.Errorf("unreachable: %w", err)
	}
	if err := expectRecovery(ctx, p.act, h, busy, episode.RecoveryUnverifiable); err != nil {
		return fmt.Errorf("unreachable: %w", err)
	}
	w.target.SetReachable(contractTargetRef, true)

	// While the fault is present recovery is not observed.
	if err := expectRecovery(ctx, p.act, h, busy, episode.RecoveryNotObserved); err != nil {
		return fmt.Errorf("fault present: %w", err)
	}

	// The controller moves the journal only along legal per-fault edges.
	rec, err := w.store.Get(ctx, w.key())
	if err != nil {
		return err
	}
	rec, err = p.ctrl.settleActuation(ctx, rec, episode.ActuationApplied, "", true)
	if err != nil {
		return err
	}
	if _, err := p.ctrl.RequestRecovery(ctx, w.key()); err != nil {
		return err
	}
	if w.s.Descriptor.RecoveryMode != ControllerReconcile {
		if err := w.clearFault(ctx); err != nil {
			return err
		}
	}
	final, err := w.verifyToCompletion(ctx, p.ctrl)
	if err != nil {
		return err
	}
	if err := expectActuation(ctx, p.act, h, episode.ActuationNotApplied); err != nil {
		return fmt.Errorf("after recovery: %w", err)
	}
	if final.Actuation != rec.Actuation {
		return fmt.Errorf("journal actuation changed from %s to %s", rec.Actuation, final.Actuation)
	}

	return expectLegalPath(w.journal.path(),
		episode.FaultPrepared, episode.FaultActive, episode.FaultRecoveryRequested,
		episode.FaultRemoved, episode.FaultRecoveryVerified)
}

func caseRecoveryModeBranch(ctx context.Context, w *contractWorld) error {
	rec, err := w.injectActive(ctx)
	if err != nil {
		return err
	}
	intent, _ := controlstate.IntentFor(w.s.Descriptor.RecoveryMode)
	if rec.RecoveryMode != w.s.Descriptor.RecoveryMode || rec.RecoveryIntent != intent {
		return fmt.Errorf("journal holds mode %s intent %s, want declared %s/%s", rec.RecoveryMode, rec.RecoveryIntent, w.s.Descriptor.RecoveryMode, intent)
	}
	// The injecting controller disappears here: nothing references it again.

	w.clock.Set(w.spec.Deadline.Add(-time.Millisecond))
	if err := w.expectPresent(1); err != nil {
		return fmt.Errorf("before deadline: %w", err)
	}

	switch w.s.Descriptor.RecoveryMode {
	case TargetNativeTTL:
		// The target clears itself at the deadline, with no controller.
		w.clock.Set(w.spec.Deadline)
		if err := w.expectPresent(0); err != nil {
			return fmt.Errorf("TARGET_NATIVE_TTL did not clear at its deadline: %w", err)
		}
		if err := w.expectCause(ctx, provider.ClearedByTargetTTL); err != nil {
			return err
		}
	case ExternalLeaseTTL:
		// The target never clears itself; lease expiry does.
		w.clock.Set(w.spec.Deadline.Add(contractObservationStep))
		if err := w.expectPresent(1); err != nil {
			return fmt.Errorf("EXTERNAL_LEASE_TTL fault must be cleared by the lease, not the target: %w", err)
		}
		if n := w.target.ExpireLeases(); n != 1 {
			return fmt.Errorf("lease holder cleared %d mutations, want 1", n)
		}
		if err := w.expectPresent(0); err != nil {
			return err
		}
		if err := w.expectCause(ctx, provider.ClearedByLeaseLapse); err != nil {
			return err
		}
	case ControllerReconcile:
		// Nothing but a controller clears it, however long it waits.
		w.clock.Set(w.spec.Deadline.Add(contractRecoveryGrace / 2))
		if err := w.expectPresent(1); err != nil {
			return fmt.Errorf("CONTROLLER_RECONCILE fault must persist until a controller recovers it: %w", err)
		}
	default:
		return fmt.Errorf("undeclared recovery mode %q", w.s.Descriptor.RecoveryMode)
	}

	// A fresh controller reads the journal and discovers the ACTIVE fault.
	p, err := w.process()
	if err != nil {
		return err
	}
	records, err := w.store.List(ctx)
	if err != nil {
		return err
	}
	if len(records) != 1 || records[0].State != episode.FaultActive {
		return fmt.Errorf("fresh controller found %+v, want one ACTIVE record", records)
	}
	resumed, err := p.ctrl.Resume(ctx)
	if err != nil {
		return fmt.Errorf("resume: %w", err)
	}
	if len(resumed) != 1 || resumed[0].State != episode.FaultRemoved {
		return fmt.Errorf("resume left %+v, want one REMOVED record", resumed)
	}
	if _, err := w.verifyToCompletion(ctx, p.ctrl); err != nil {
		return err
	}

	wantReverted := 0
	if w.s.Descriptor.RecoveryMode == ControllerReconcile {
		wantReverted = 1
	}
	if c := w.counters(); c.Reverted != wantReverted || c.Created != 1 || c.Present != 0 {
		return fmt.Errorf("mode %s: counters %+v, want created 1, reverted %d, present 0", w.s.Descriptor.RecoveryMode, c, wantReverted)
	}

	return nil
}

func (w *contractWorld) expectCause(ctx context.Context, want provider.ClearCause) error {
	ph, err := w.providerHandle(ctx)
	if err != nil {
		return err
	}
	in, err := ph.Inspect(ctx, w.spec.IdempotencyKey)
	if err != nil {
		return err
	}
	if in.Presence != provider.Absent || in.Cause != want {
		return fmt.Errorf("target reports %s cleared by %q, want absent cleared by %q", in.Presence, in.Cause, want)
	}

	return nil
}

func caseCASConflict(ctx context.Context, w *contractWorld) error {
	rec, err := w.injectActive(ctx)
	if err != nil {
		return err
	}

	// Two writers race on the same version: exactly one wins.
	next := rec
	next.State = episode.FaultRecoveryRequested
	var wins, conflicts int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := w.store.CompareAndSwap(ctx, next)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
			case errors.Is(err, controlstate.ErrVersionConflict):
				conflicts++
			}
		}()
	}
	wg.Wait()
	if wins != 1 || conflicts != 7 {
		return fmt.Errorf("racing CAS: %d wins, %d conflicts, want 1 and 7", wins, conflicts)
	}

	stored, err := w.store.Get(ctx, w.key())
	if err != nil {
		return err
	}
	if stored.Version != rec.Version+1 || stored.State != episode.FaultRecoveryRequested {
		return fmt.Errorf("stored v%d %s, want v%d RECOVERY_REQUESTED", stored.Version, stored.State, rec.Version+1)
	}

	// A stale write changes nothing.
	stale := rec
	stale.State = episode.FaultRecoveryRequested
	var conflict *controlstate.Error
	if _, err := w.store.CompareAndSwap(ctx, stale); !errors.As(err, &conflict) || conflict.Kind != controlstate.ErrorVersionConflict ||
		conflict.Expected != rec.Version || conflict.Actual != stored.Version {
		return fmt.Errorf("stale CAS: %v, want typed VERSION_CONFLICT %d/%d", err, rec.Version, stored.Version)
	}
	after, err := w.store.Get(ctx, w.key())
	if err != nil {
		return err
	}
	if after.Version != stored.Version {
		return fmt.Errorf("stale CAS moved version to %d", after.Version)
	}

	// Journal discipline: illegal edges and identity edits are refused.
	illegal := after
	illegal.State = episode.FaultActive
	if _, err := w.store.CompareAndSwap(ctx, illegal); !errors.Is(err, controlstate.ErrIllegalTransition) {
		return fmt.Errorf("illegal edge CAS: %v, want ErrIllegalTransition", err)
	}
	moved := after
	moved.Deadline = moved.Deadline.Add(time.Hour)
	moved.RecoveryDeadline = moved.RecoveryDeadline.Add(time.Hour)
	if _, err := w.store.CompareAndSwap(ctx, moved); !errors.Is(err, controlstate.ErrImmutableField) {
		return fmt.Errorf("deadline edit CAS: %v, want ErrImmutableField", err)
	}

	// Clean up through the declared mechanism.
	if w.s.Descriptor.RecoveryMode != ControllerReconcile {
		if err := w.clearFault(ctx); err != nil {
			return err
		}
	}
	p, err := w.process()
	if err != nil {
		return err
	}
	_, err = w.verifyToCompletion(ctx, p.ctrl)

	return err
}

func casePersistedDeadlines(ctx context.Context, w *contractWorld) error {
	rec, err := w.injectActive(ctx)
	if err != nil {
		return err
	}

	raw, ok := w.store.Raw(w.key())
	if !ok {
		return errors.New("no persisted record")
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}

	for name, want := range map[string]time.Time{
		"deadline":          w.spec.Deadline,
		"recovery_deadline": w.spec.Deadline.Add(contractRecoveryGrace),
	} {
		s, ok := fields[name].(string)
		if !ok {
			return fmt.Errorf("%s persisted as %T, want an absolute timestamp", name, fields[name])
		}
		at, err := time.Parse(time.RFC3339Nano, s)
		if err != nil || !at.Equal(want) {
			return fmt.Errorf("%s persisted as %q, want absolute %s", name, s, want.Format(time.RFC3339Nano))
		}
	}
	for name, v := range fields {
		lower := strings.ToLower(name)
		for _, relative := range []string{"ttl", "duration", "timeout", "timer", "grace", "remaining"} {
			if strings.Contains(lower, relative) {
				return fmt.Errorf("persisted field %q looks relative", name)
			}
		}
		if _, isNumber := v.(float64); isNumber && name != "version" {
			return fmt.Errorf("persisted numeric field %q; only version may be numeric at top level", name)
		}
	}
	text := string(raw)
	if provider.ContainsSecretMarker(text) || strings.Contains(text, "://") || strings.Contains(text, "@") {
		return fmt.Errorf("persisted record contains secret-like content: %s", text)
	}

	// After a long restart the deadline is still the same instant: nothing
	// was re-armed relative to the new process's clock.
	w.clock.Advance(time.Hour)
	p, err := w.process()
	if err != nil {
		return err
	}
	again, err := w.store.Get(ctx, w.key())
	if err != nil {
		return err
	}
	if !again.Deadline.Equal(rec.Deadline) || !again.RecoveryDeadline.Equal(rec.RecoveryDeadline) {
		return errors.New("deadlines moved across restart")
	}
	if h := w.handle(ctx); !h.Deadline.Equal(w.spec.Deadline) {
		return errors.New("rebuilt handle carries a different deadline")
	}

	// Long past every deadline the fault still ends in a bounded terminal
	// state through its declared mechanism.
	if w.s.Descriptor.RecoveryMode == ExternalLeaseTTL {
		w.target.ExpireLeases()
	}
	resumed, err := p.ctrl.Resume(ctx)
	if err != nil {
		return fmt.Errorf("resume: %w", err)
	}
	if len(resumed) != 1 || resumed[0].State != episode.FaultRemoved {
		return fmt.Errorf("resume left %+v, want REMOVED", resumed)
	}

	return nil
}

func expectActuation(ctx context.Context, act Actuator, h FaultHandle, want episode.ActuationStatus) error {
	status, ev, err := act.ObserveActuation(ctx, h)
	if err != nil {
		return fmt.Errorf("observe actuation: %w", err)
	}
	if status != want {
		return fmt.Errorf("observe actuation reported %s, want %s", status, want)
	}

	return checkEvidence(ev, EvidenceActuation, h, ObservationWindow{})
}

func expectEffect(ctx context.Context, act Actuator, h FaultHandle, win ObservationWindow, want episode.EffectStatus) error {
	status, ev, err := act.ObserveEffect(ctx, h, win)
	if err != nil {
		return fmt.Errorf("observe effect: %w", err)
	}
	if status != want {
		return fmt.Errorf("observe effect reported %s, want %s", status, want)
	}

	return checkEvidence(ev, EvidenceEffect, h, win)
}

func expectRecovery(ctx context.Context, act Actuator, h FaultHandle, win ObservationWindow, want episode.RecoveryOutcome) error {
	outcome, ev, err := act.VerifyRecovery(ctx, h, win)
	if err != nil {
		return fmt.Errorf("verify recovery: %w", err)
	}
	if outcome != want {
		return fmt.Errorf("verify recovery reported %s, want %s", outcome, want)
	}

	return checkEvidence(ev, EvidenceRecovery, h, win)
}

func checkEvidence(ev Evidence, kind EvidenceKind, h FaultHandle, win ObservationWindow) error {
	if err := ev.Validate(); err != nil {
		return err
	}
	if ev.Kind != kind || ev.FaultID != h.FaultID || ev.IdempotencyKey != h.IdempotencyKey ||
		!ev.Window.Start.Equal(win.Start) || !ev.Window.End.Equal(win.End) {
		return fmt.Errorf("evidence %+v does not describe %s for %s in %+v", ev, kind, h.FaultID, win)
	}

	return nil
}

func expectLegalPath(got []episode.FaultState, want ...episode.FaultState) error {
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("journal path %v, want %v", got, want)
	}
	for i := 1; i < len(got); i++ {
		if !episode.FaultTransitionAllowed(got[i-1], got[i]) {
			return fmt.Errorf("journal moved %s -> %s, not a frozen per-fault edge", got[i-1], got[i])
		}
	}

	return nil
}

func sameHandle(a, b FaultHandle) bool {
	if len(a.Params) == 0 && len(b.Params) == 0 {
		a.Params, b.Params = nil, nil
	}
	a.Deadline, b.Deadline = a.Deadline.UTC(), b.Deadline.UTC()

	return reflect.DeepEqual(a, b)
}
