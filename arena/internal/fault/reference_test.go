package fault

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// refActuator is a test-only reference implementation of the contract over
// provider.Handle. It is not a production actuator and is never registered
// outside tests. Each flaw switches on one specific contract violation so the
// suite can be shown to catch it.
type refActuator struct {
	id       string
	kind     provider.Kind
	mode     RecoveryMode
	resolver provider.Resolver
	now      func() time.Time
	flaw     flaw

	mu      sync.Mutex
	injects int
	memo    map[provider.MutationKey]bool
}

type flaw string

const (
	flawNone                flaw = ""
	flawFreshKeyPerInject   flaw = "fresh_key_per_inject"
	flawInMemoryHandle      flaw = "in_memory_handle"
	flawIgnoresExpiry       flaw = "ignores_declared_expiry"
	flawMutationIsEffect    flaw = "mutation_counts_as_effect"
	flawRecoverFailsIfGone  flaw = "recover_fails_when_absent"
	flawLiesAboutMode       flaw = "handle_declares_other_mode"
	flawPrepareMutates      flaw = "prepare_mutates_target"
	flawUnreachableIsAbsent flaw = "unreachable_reported_not_applied"
)

// modeExpiry binds each declared mode to the provider-side clearing mechanism.
var modeExpiry = map[RecoveryMode]provider.Expiry{
	TargetNativeTTL:     provider.ExpiryTargetNative,
	ExternalLeaseTTL:    provider.ExpiryExternalLease,
	ControllerReconcile: provider.ExpiryNone,
}

const refOperation = provider.Operation("contract.reference")

func newRef(id string, kind provider.Kind, mode RecoveryMode, env ContractEnv, f flaw) *refActuator {
	return &refActuator{id: id, kind: kind, mode: mode, resolver: env.Resolver, now: env.Now, flaw: f, memo: map[provider.MutationKey]bool{}}
}

func (a *refActuator) Prepare(ctx context.Context, spec FaultSpec, ph provider.Handle) (FaultHandle, error) {
	if err := spec.Validate(); err != nil {
		return FaultHandle{}, err
	}
	if spec.FaultID != a.id {
		return FaultHandle{}, &ContractError{Kind: ContractInvalidSpec, FaultID: spec.FaultID, Detail: "not this actuator"}
	}
	if ph == nil || ph.Kind() != a.kind {
		return FaultHandle{}, &ContractError{Kind: ContractProviderMismatch, FaultID: spec.FaultID, Detail: "wrong provider"}
	}

	mode := a.mode
	if a.flaw == flawLiesAboutMode {
		for _, m := range []RecoveryMode{TargetNativeTTL, ExternalLeaseTTL, ControllerReconcile} {
			if m != a.mode {
				mode = m

				break
			}
		}
	}

	h := FaultHandle{
		EpisodeID:      spec.EpisodeID,
		FaultID:        spec.FaultID,
		IdempotencyKey: spec.IdempotencyKey,
		ProviderKind:   ph.Kind(),
		ProviderRef:    ph.Ref(),
		RecoveryMode:   mode,
		Params:         cloneParams(spec.Params),
		Deadline:       spec.Deadline,
	}
	if a.flaw == flawPrepareMutates {
		_, _ = ph.Apply(ctx, a.mutation(h, h.IdempotencyKey))
	}
	if a.flaw == flawInMemoryHandle {
		a.mu.Lock()
		a.memo[h.IdempotencyKey] = true
		a.mu.Unlock()
	}

	return h, nil
}

func (a *refActuator) mutation(h FaultHandle, key provider.MutationKey) provider.Mutation {
	m := provider.Mutation{Key: key, Operation: refOperation, Params: cloneParams(h.Params), Expiry: modeExpiry[h.RecoveryMode]}
	if a.flaw == flawIgnoresExpiry {
		m.Expiry = provider.ExpiryNone
	}
	if m.Expiry != provider.ExpiryNone {
		m.ExpiresAt = h.Deadline
	}

	return m
}

func (a *refActuator) target(ctx context.Context, h FaultHandle) (provider.Handle, error) {
	if err := h.Validate(); err != nil {
		return nil, err
	}
	if h.FaultID != a.id || h.ProviderKind != a.kind {
		return nil, &ContractError{Kind: ContractInvalidHandle, FaultID: h.FaultID, Detail: "not this actuator"}
	}
	if a.flaw == flawInMemoryHandle {
		a.mu.Lock()
		known := a.memo[h.IdempotencyKey]
		a.mu.Unlock()
		if !known {
			return nil, &ContractError{Kind: ContractInvalidHandle, FaultID: h.FaultID, Detail: "handle unknown to this process"}
		}
	}

	return a.resolver.Resolve(ctx, h.ProviderRef)
}

func unreachable(err error) bool { return errors.Is(err, provider.ErrUnreachable) }

func (a *refActuator) evidence(kind EvidenceKind, h FaultHandle, w ObservationWindow, obs ...Observation) Evidence {
	return Evidence{
		Kind:           kind,
		FaultID:        h.FaultID,
		IdempotencyKey: h.IdempotencyKey,
		ObservedAt:     a.now(),
		Window:         w,
		Observations:   obs,
	}
}

func boolObs(signal string, v bool) Observation {
	o := Observation{Signal: signal, Unit: UnitBool}
	if v {
		o.Value = 1
	}

	return o
}

func (a *refActuator) Inject(ctx context.Context, h FaultHandle) (episode.ActuationStatus, error) {
	result, err := a.InjectAtBoundary(ctx, h)

	return result.Status, err
}

func (a *refActuator) InjectAtBoundary(ctx context.Context, h FaultHandle) (InjectionResult, error) {
	ph, err := a.target(ctx, h)
	if err != nil {
		return InjectionResult{}, err
	}

	key := h.IdempotencyKey
	if a.flaw == flawFreshKeyPerInject {
		a.mu.Lock()
		a.injects++
		key = provider.MutationKey(fmt.Sprintf("%s-%d", key, a.injects))
		a.mu.Unlock()
	}

	applied, err := ph.Apply(ctx, a.mutation(h, key))
	if err != nil {
		if unreachable(err) {
			return InjectionResult{Status: episode.ActuationUnverifiable}, nil
		}

		return InjectionResult{}, err
	}

	return InjectionResult{Status: episode.ActuationApplied, TargetIdentity: applied.TargetIdentity, TargetIdentityKnown: applied.TargetIdentityKnown}, nil
}

func (a *refActuator) ObserveActuation(ctx context.Context, h FaultHandle) (episode.ActuationStatus, Evidence, error) {
	ph, err := a.target(ctx, h)
	if err != nil {
		return "", Evidence{}, err
	}

	in, err := ph.Inspect(ctx, h.IdempotencyKey)
	if err != nil {
		if unreachable(err) {
			if a.flaw == flawUnreachableIsAbsent {
				return episode.ActuationNotApplied, a.evidence(EvidenceActuation, h, ObservationWindow{}, boolObs("mutation_present", false)), nil
			}

			return episode.ActuationUnverifiable, a.evidence(EvidenceActuation, h, ObservationWindow{}, boolObs("target_reachable", false)), nil
		}

		return "", Evidence{}, err
	}

	present := in.Presence == provider.Present
	ev := a.evidence(EvidenceActuation, h, ObservationWindow{},
		boolObs("target_reachable", true), boolObs("mutation_present", present), boolObs("mutation_applied", in.Applied))
	ev.ClearedAt = in.ClearedAt
	ev.TargetIdentity = in.TargetIdentity
	if present {
		return episode.ActuationApplied, ev, nil
	}

	return episode.ActuationNotApplied, ev, nil
}

func (a *refActuator) ObserveEffect(ctx context.Context, h FaultHandle, w ObservationWindow) (episode.EffectStatus, Evidence, error) {
	if err := w.Validate(); err != nil {
		return "", Evidence{}, err
	}
	ph, err := a.target(ctx, h)
	if err != nil {
		return "", Evidence{}, err
	}

	if a.flaw == flawMutationIsEffect {
		in, err := ph.Inspect(ctx, h.IdempotencyKey)
		if err == nil && in.Presence == provider.Present {
			return episode.EffectObserved, a.evidence(EvidenceEffect, h, w, boolObs("mutation_present", true)), nil
		}
	}

	s, err := ph.Sample(ctx, h.IdempotencyKey, w.Start, w.End)
	if err != nil {
		if unreachable(err) {
			return episode.EffectUnverifiable, a.evidence(EvidenceEffect, h, w, boolObs("target_reachable", false)), nil
		}

		return "", Evidence{}, err
	}

	ev := a.evidence(EvidenceEffect, h, w,
		Observation{Signal: "exercised_ops", Value: s.Exercised, Unit: UnitCount},
		Observation{Signal: "affected_ops", Value: s.Affected, Unit: UnitCount})
	if s.Affected > 0 {
		return episode.EffectObserved, ev, nil
	}

	return episode.EffectNotObserved, ev, nil
}

func (a *refActuator) Recover(ctx context.Context, h FaultHandle) error {
	ph, err := a.target(ctx, h)
	if err != nil {
		return err
	}

	res, err := ph.Revert(ctx, h.IdempotencyKey)
	if err != nil {
		return err
	}
	if a.flaw == flawRecoverFailsIfGone && !res.Removed {
		return errors.New("nothing to recover")
	}

	return nil
}

func (a *refActuator) VerifyRecovery(ctx context.Context, h FaultHandle, w ObservationWindow) (episode.RecoveryOutcome, Evidence, error) {
	if err := w.Validate(); err != nil {
		return "", Evidence{}, err
	}
	ph, err := a.target(ctx, h)
	if err != nil {
		return "", Evidence{}, err
	}

	in, err := ph.Inspect(ctx, h.IdempotencyKey)
	if err == nil {
		var s provider.Sample
		s, err = ph.Sample(ctx, h.IdempotencyKey, w.Start, w.End)
		if err == nil {
			present := in.Presence == provider.Present
			ev := a.evidence(EvidenceRecovery, h, w,
				boolObs("mutation_present", present),
				Observation{Signal: "exercised_ops", Value: s.Exercised, Unit: UnitCount},
				Observation{Signal: "affected_ops", Value: s.Affected, Unit: UnitCount})
			ev.ClearedAt = in.ClearedAt
			ev.TargetIdentity = in.TargetIdentity
			if !present && s.Exercised > 0 && s.Affected == 0 {
				return episode.RecoveryRecovered, ev, nil
			}

			return episode.RecoveryNotObserved, ev, nil
		}
	}
	if unreachable(err) {
		return episode.RecoveryUnverifiable, a.evidence(EvidenceRecovery, h, w, boolObs("target_reachable", false)), nil
	}

	return "", Evidence{}, err
}

func refSubject(id string, mode RecoveryMode, f flaw) ContractSubject {
	return ContractSubject{
		Descriptor: Descriptor{ID: id, Provider: provider.KindRedis, RecoveryMode: mode, Qualification: ContractVerified},
		Params:     map[string]int64{"latency_ms": 250},
		NewActuator: func(env ContractEnv) Actuator {
			return newRef(id, provider.KindRedis, mode, env, f)
		},
	}
}
