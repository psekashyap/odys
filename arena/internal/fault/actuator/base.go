// Package actuator holds the six CONTRACT_VERIFIED fault actuators
// (F1-F6) and their exact-ID qualification harnesses.
//
// Every actuator is built on the frozen fault actuator contract and reaches its target
// only through provider.Handle, re-resolved from the handle's opaque Ref on
// every call. There is no SDK client, DSN, or per-fault in-memory state in
// this package. What a mutation does to the real target is owned by the
// provider.Handle implementation for the actuator's provider Kind and
// Operation; the Requirements each actuator declares are what such a Handle
// must support.
//
// Registration state is always CONTRACT_VERIFIED. Nothing here can promote an
// actuator to QUALIFIED: that requires the later real-provider harness run.
package actuator

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// KindWorkloadControl is the provider family of the arena-node workload
// control path (F2, F3). It is declared here as an open Kind identifier; the
// provider package is unchanged.
const KindWorkloadControl provider.Kind = "workload_control"

// Env is what a (possibly freshly restarted) process hands an actuator.
type Env struct {
	Resolver provider.Resolver
	Now      func() time.Time
}

// ParamBound is an inclusive bound on one required numeric parameter.
type ParamBound struct {
	Min int64
	Max int64
}

// Requirements is the provider capability an actuator needs. It is generic:
// it names a provider family and an operation, never a concrete deployment.
type Requirements struct {
	Provider  provider.Kind
	Operation provider.Operation
	// Params lists every parameter the fault takes. All are required, none
	// may be missing or unknown, and each must sit inside its bound, so a
	// fault is bounded by construction.
	Params map[string]ParamBound
}

// Definition is everything one actuator declares. RecoveryMode is declared,
// never inferred, and RecoveryRationale records why that mode is the real
// bounded recovery mechanism.
type Definition struct {
	ID                string
	Requirements      Requirements
	RecoveryMode      fault.RecoveryMode
	RecoveryRationale string
	// AffectedSignal names the effect observation counting operations that
	// ran while the mutation was present on the affected path.
	AffectedSignal string
	// ReplacementIsEffect marks an actuator whose fault is the termination of
	// its target instance (F1): the control plane showing that instance
	// terminated and replaced inside the window is itself the observed effect,
	// recorded as the target_pod_replaced observation. Affected calls stay
	// additional evidence, not a requirement.
	ReplacementIsEffect bool
}

// Registration binds a Definition to its constructor. State is
// CONTRACT_VERIFIED for F1-F6 (Registrations) and IMPLEMENTED_UNVERIFIED for
// the provider-unverified actuators (UnverifiedRegistrations); it is never
// QUALIFIED.
type Registration struct {
	Definition Definition
	New        func(Env) fault.Actuator
	// Unverified marks an IMPLEMENTED_UNVERIFIED registration.
	Unverified bool
}

// Descriptor is the registry descriptor for the registration.
func (r Registration) Descriptor() fault.Descriptor {
	state := fault.ContractVerified
	if r.Unverified {
		state = fault.ImplementedUnverified
	}

	return fault.Descriptor{
		ID:            r.Definition.ID,
		Provider:      r.Definition.Requirements.Provider,
		RecoveryMode:  r.Definition.RecoveryMode,
		Qualification: state,
	}
}

// RegisterUnverified registers the provider-unverified actuators as
// IMPLEMENTED_UNVERIFIED. They stay unreachable from EpisodePlan selection.
func RegisterUnverified(reg *fault.Registry, env Env) error {
	for _, r := range UnverifiedRegistrations() {
		if err := reg.Register(r.Descriptor(), r.New(env)); err != nil {
			return err
		}
	}

	return nil
}

// Registrations lists F1-F6 in label order.
func Registrations() []Registration {
	return []Registration{regF1(), regF2(), regF3(), regF4(), regF5(), regF6()}
}

// RegisterAll registers F1-F6 as CONTRACT_VERIFIED.
func RegisterAll(reg *fault.Registry, env Env) error {
	for _, r := range Registrations() {
		if err := reg.Register(r.Descriptor(), r.New(env)); err != nil {
			return err
		}
	}

	return nil
}

// modeExpiry binds each declared mode to the provider-side clearing
// mechanism the Handle must honour.
var modeExpiry = map[fault.RecoveryMode]provider.Expiry{
	fault.TargetNativeTTL:     provider.ExpiryTargetNative,
	fault.ExternalLeaseTTL:    provider.ExpiryExternalLease,
	fault.ControllerReconcile: provider.ExpiryNone,
}

// impl is the single contract implementation all six actuators share. It
// holds only immutable definition data and the env, never per-fault state.
type impl struct {
	def Definition
	env Env
}

func newImpl(def Definition, env Env) *impl { return &impl{def: def, env: env} }

func (a *impl) Prepare(ctx context.Context, spec fault.FaultSpec, ph provider.Handle) (fault.FaultHandle, error) {
	if err := spec.Validate(); err != nil {
		return fault.FaultHandle{}, err
	}
	if spec.FaultID != a.def.ID {
		return fault.FaultHandle{}, &fault.ContractError{Kind: fault.ContractInvalidSpec, FaultID: spec.FaultID, Detail: "not this actuator"}
	}
	if ph == nil || ph.Kind() != a.def.Requirements.Provider {
		return fault.FaultHandle{}, &fault.ContractError{Kind: fault.ContractProviderMismatch, FaultID: spec.FaultID, Detail: "wrong provider"}
	}
	if err := a.checkParams(spec.Params); err != nil {
		return fault.FaultHandle{}, &fault.ContractError{Kind: fault.ContractInvalidSpec, FaultID: spec.FaultID, Detail: err.Error()}
	}
	if err := ctx.Err(); err != nil {
		return fault.FaultHandle{}, err
	}

	params := make(map[string]int64, len(spec.Params))
	for k, v := range spec.Params {
		params[k] = v
	}

	return fault.FaultHandle{
		EpisodeID:      spec.EpisodeID,
		FaultID:        spec.FaultID,
		IdempotencyKey: spec.IdempotencyKey,
		ProviderKind:   ph.Kind(),
		ProviderRef:    ph.Ref(),
		RecoveryMode:   a.def.RecoveryMode,
		Params:         params,
		Deadline:       spec.Deadline,
	}, nil
}

func (a *impl) checkParams(p map[string]int64) error {
	want := a.def.Requirements.Params
	names := make([]string, 0, len(want))
	for n := range want {
		names = append(names, n)
	}
	sort.Strings(names)

	for _, n := range names {
		v, ok := p[n]
		if !ok {
			return fmt.Errorf("missing param %q", n)
		}
		if b := want[n]; v < b.Min || v > b.Max {
			return fmt.Errorf("param %q=%d outside [%d,%d]", n, v, b.Min, b.Max)
		}
	}
	for n := range p {
		if _, ok := want[n]; !ok {
			return fmt.Errorf("unknown param %q", n)
		}
	}

	return nil
}

func (a *impl) mutation(h fault.FaultHandle) provider.Mutation {
	m := provider.Mutation{
		Key:       h.IdempotencyKey,
		Operation: a.def.Requirements.Operation,
		Params:    h.Params,
		Expiry:    modeExpiry[h.RecoveryMode],
	}
	if m.Expiry != provider.ExpiryNone {
		m.ExpiresAt = h.Deadline
	}

	return m
}

func (a *impl) target(ctx context.Context, h fault.FaultHandle) (provider.Handle, error) {
	if err := h.Validate(); err != nil {
		return nil, err
	}
	if h.FaultID != a.def.ID || h.ProviderKind != a.def.Requirements.Provider {
		return nil, &fault.ContractError{Kind: fault.ContractInvalidHandle, FaultID: h.FaultID, Detail: "not this actuator"}
	}
	if h.RecoveryMode != a.def.RecoveryMode {
		return nil, &fault.ContractError{Kind: fault.ContractModeMismatch, FaultID: h.FaultID, Detail: "handle mode differs from declared mode"}
	}

	return a.env.Resolver.Resolve(ctx, h.ProviderRef)
}

func (a *impl) evidence(kind fault.EvidenceKind, h fault.FaultHandle, w fault.ObservationWindow, obs ...fault.Observation) fault.Evidence {
	return fault.Evidence{
		Kind:           kind,
		FaultID:        h.FaultID,
		IdempotencyKey: h.IdempotencyKey,
		ObservedAt:     a.env.Now(),
		Window:         w,
		Observations:   obs,
	}
}

func boolObs(signal string, v bool) fault.Observation {
	o := fault.Observation{Signal: signal, Unit: fault.UnitBool}
	if v {
		o.Value = 1
	}

	return o
}

func countObs(signal string, v int64) fault.Observation {
	return fault.Observation{Signal: signal, Value: v, Unit: fault.UnitCount}
}

func isUnreachable(err error) bool { return provider.ErrUnreachable.Is(err) }

func (a *impl) Inject(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, error) {
	result, err := a.InjectAtBoundary(ctx, h)

	return result.Status, err
}

func (a *impl) InjectAtBoundary(ctx context.Context, h fault.FaultHandle) (fault.InjectionResult, error) {
	ph, err := a.target(ctx, h)
	if err != nil {
		return fault.InjectionResult{}, err
	}

	applied, err := ph.Apply(ctx, a.mutation(h))
	if err != nil {
		if isUnreachable(err) {
			return fault.InjectionResult{Status: episode.ActuationUnverifiable}, nil
		}

		return fault.InjectionResult{}, err
	}

	return fault.InjectionResult{
		Status:              episode.ActuationApplied,
		TargetIdentity:      applied.TargetIdentity,
		TargetIdentityKnown: applied.TargetIdentityKnown,
	}, nil
}

// ObserveActuation answers only: is the mutation in place on the target now.
func (a *impl) ObserveActuation(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, fault.Evidence, error) {
	ph, err := a.target(ctx, h)
	if err != nil {
		return "", fault.Evidence{}, err
	}

	in, err := ph.Inspect(ctx, h.IdempotencyKey)
	if err != nil {
		if isUnreachable(err) {
			return episode.ActuationUnverifiable,
				a.evidence(fault.EvidenceActuation, h, fault.ObservationWindow{}, boolObs("target_reachable", false)), nil
		}

		return "", fault.Evidence{}, err
	}

	present := in.Presence == provider.Present
	ev := a.evidence(fault.EvidenceActuation, h, fault.ObservationWindow{},
		boolObs("target_reachable", true), boolObs("mutation_present", present), boolObs("mutation_applied", in.Applied))
	// The target's own account of when the mutation stopped being in
	// effect, and which instance answered.
	ev.ClearedAt = in.ClearedAt
	ev.TargetIdentity = in.TargetIdentity
	if present {
		return episode.ActuationApplied, ev, nil
	}

	return episode.ActuationNotApplied, ev, nil
}

// ObserveEffect answers only: did traffic on the affected path actually see
// the fault in the window. A present mutation alone is never an effect.
func (a *impl) ObserveEffect(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.EffectStatus, fault.Evidence, error) {
	if err := w.Validate(); err != nil {
		return "", fault.Evidence{}, err
	}
	ph, err := a.target(ctx, h)
	if err != nil {
		return "", fault.Evidence{}, err
	}

	s, err := ph.Sample(ctx, h.IdempotencyKey, w.Start, w.End)
	if err != nil {
		if isUnreachable(err) {
			return episode.EffectUnverifiable,
				a.evidence(fault.EvidenceEffect, h, w, boolObs("target_reachable", false)), nil
		}

		return "", fault.Evidence{}, err
	}

	obs := []fault.Observation{countObs("exercised_ops", s.Exercised), countObs(a.def.AffectedSignal, s.Affected)}
	if a.def.ReplacementIsEffect {
		obs = append(obs, boolObs(SignalTargetPodReplaced, s.TargetReplaced))
	}
	ev := a.evidence(fault.EvidenceEffect, h, w, obs...)
	ev.TargetIdentity = s.TargetIdentity
	if s.Affected > 0 || (a.def.ReplacementIsEffect && s.TargetReplaced) {
		return episode.EffectObserved, ev, nil
	}

	return episode.EffectNotObserved, ev, nil
}

func (a *impl) Recover(ctx context.Context, h fault.FaultHandle) error {
	ph, err := a.target(ctx, h)
	if err != nil {
		return err
	}

	_, err = ph.Revert(ctx, h.IdempotencyKey)

	return err
}

func (a *impl) VerifyRecovery(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.RecoveryOutcome, fault.Evidence, error) {
	if err := w.Validate(); err != nil {
		return "", fault.Evidence{}, err
	}
	ph, err := a.target(ctx, h)
	if err != nil {
		return "", fault.Evidence{}, err
	}

	in, err := ph.Inspect(ctx, h.IdempotencyKey)
	var s provider.Sample
	if err == nil {
		s, err = ph.Sample(ctx, h.IdempotencyKey, w.Start, w.End)
	}
	if err != nil {
		if isUnreachable(err) {
			return episode.RecoveryUnverifiable,
				a.evidence(fault.EvidenceRecovery, h, w, boolObs("target_reachable", false)), nil
		}

		return "", fault.Evidence{}, err
	}

	present := in.Presence == provider.Present
	ev := a.evidence(fault.EvidenceRecovery, h, w,
		boolObs("mutation_present", present), countObs("exercised_ops", s.Exercised), countObs(a.def.AffectedSignal, s.Affected))
	ev.ClearedAt = in.ClearedAt
	ev.TargetIdentity = in.TargetIdentity
	if !present && s.Exercised > 0 && s.Affected == 0 {
		return episode.RecoveryRecovered, ev, nil
	}

	return episode.RecoveryNotObserved, ev, nil
}
