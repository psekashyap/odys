package crashmatrix

import (
	"context"
	"errors"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// No landed actuator declares EXTERNAL_LEASE_TTL, so the matrix carries a
// minimal honest one: the mutation is lease-bound at the fault deadline and
// only the external lease holder (world.expireLeases) clears it. It holds no
// per-fault state and reaches its target only through provider.Handle.
const leaseActuatorID = "F-CP7-LEASE"

func leaseSubject() subject {
	return subject{
		id:     leaseActuatorID,
		kind:   provider.KindRedisStreams,
		mode:   fault.ExternalLeaseTTL,
		params: map[string]int64{"hold_ms": 100},
		new:    func(env actuator.Env) fault.Actuator { return &leaseActuator{env: env} },
	}
}

type leaseActuator struct{ env actuator.Env }

func (a *leaseActuator) target(ctx context.Context, h fault.FaultHandle) (provider.Handle, error) {
	if err := h.Validate(); err != nil {
		return nil, err
	}
	if h.FaultID != leaseActuatorID || h.RecoveryMode != fault.ExternalLeaseTTL {
		return nil, &fault.ContractError{Kind: fault.ContractInvalidHandle, FaultID: h.FaultID, Detail: "not this actuator"}
	}

	return a.env.Resolver.Resolve(ctx, h.ProviderRef)
}

func (a *leaseActuator) evidence(kind fault.EvidenceKind, h fault.FaultHandle, w fault.ObservationWindow, obs ...fault.Observation) fault.Evidence {
	return fault.Evidence{Kind: kind, FaultID: h.FaultID, IdempotencyKey: h.IdempotencyKey, ObservedAt: a.env.Now(), Window: w, Observations: obs}
}

func flag(signal string, v bool) fault.Observation {
	o := fault.Observation{Signal: signal, Unit: fault.UnitBool}
	if v {
		o.Value = 1
	}

	return o
}

func count(signal string, v int64) fault.Observation {
	return fault.Observation{Signal: signal, Value: v, Unit: fault.UnitCount}
}

func unreachable(err error) bool { return errors.Is(err, provider.ErrUnreachable) }

func (a *leaseActuator) Prepare(ctx context.Context, spec fault.FaultSpec, ph provider.Handle) (fault.FaultHandle, error) {
	if err := spec.Validate(); err != nil {
		return fault.FaultHandle{}, err
	}
	if spec.FaultID != leaseActuatorID {
		return fault.FaultHandle{}, &fault.ContractError{Kind: fault.ContractInvalidSpec, FaultID: spec.FaultID, Detail: "not this actuator"}
	}
	if ph == nil || ph.Kind() != provider.KindRedisStreams {
		return fault.FaultHandle{}, &fault.ContractError{Kind: fault.ContractProviderMismatch, FaultID: spec.FaultID, Detail: "wrong provider"}
	}

	return fault.FaultHandle{
		EpisodeID: spec.EpisodeID, FaultID: spec.FaultID, IdempotencyKey: spec.IdempotencyKey,
		ProviderKind: ph.Kind(), ProviderRef: ph.Ref(), RecoveryMode: fault.ExternalLeaseTTL,
		Params: map[string]int64{"hold_ms": spec.Params["hold_ms"]}, Deadline: spec.Deadline,
	}, ctx.Err()
}

func (a *leaseActuator) Inject(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, error) {
	ph, err := a.target(ctx, h)
	if err != nil {
		return "", err
	}
	_, err = ph.Apply(ctx, provider.Mutation{
		Key: h.IdempotencyKey, Operation: "cp7.lease_hold", Params: h.Params,
		Expiry: provider.ExpiryExternalLease, ExpiresAt: h.Deadline,
	})
	if unreachable(err) {
		return episode.ActuationUnverifiable, nil
	}
	if err != nil {
		return "", err
	}

	return episode.ActuationApplied, nil
}

func (a *leaseActuator) ObserveActuation(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, fault.Evidence, error) {
	ph, err := a.target(ctx, h)
	if err != nil {
		return "", fault.Evidence{}, err
	}
	in, err := ph.Inspect(ctx, h.IdempotencyKey)
	if unreachable(err) {
		return episode.ActuationUnverifiable, a.evidence(fault.EvidenceActuation, h, fault.ObservationWindow{}, flag("target_reachable", false)), nil
	}
	if err != nil {
		return "", fault.Evidence{}, err
	}
	present := in.Presence == provider.Present
	ev := a.evidence(fault.EvidenceActuation, h, fault.ObservationWindow{}, flag("target_reachable", true), flag("mutation_present", present))
	if present {
		return episode.ActuationApplied, ev, nil
	}

	return episode.ActuationNotApplied, ev, nil
}

func (a *leaseActuator) ObserveEffect(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.EffectStatus, fault.Evidence, error) {
	if err := w.Validate(); err != nil {
		return "", fault.Evidence{}, err
	}
	ph, err := a.target(ctx, h)
	if err != nil {
		return "", fault.Evidence{}, err
	}
	s, err := ph.Sample(ctx, h.IdempotencyKey, w.Start, w.End)
	if unreachable(err) {
		return episode.EffectUnverifiable, a.evidence(fault.EvidenceEffect, h, w, flag("target_reachable", false)), nil
	}
	if err != nil {
		return "", fault.Evidence{}, err
	}
	ev := a.evidence(fault.EvidenceEffect, h, w, count("exercised_ops", s.Exercised), count("held_ops", s.Affected))
	if s.Affected > 0 {
		return episode.EffectObserved, ev, nil
	}

	return episode.EffectNotObserved, ev, nil
}

func (a *leaseActuator) Recover(ctx context.Context, h fault.FaultHandle) error {
	ph, err := a.target(ctx, h)
	if err != nil {
		return err
	}
	_, err = ph.Revert(ctx, h.IdempotencyKey)

	return err
}

func (a *leaseActuator) VerifyRecovery(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.RecoveryOutcome, fault.Evidence, error) {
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
	if unreachable(err) {
		return episode.RecoveryUnverifiable, a.evidence(fault.EvidenceRecovery, h, w, flag("target_reachable", false)), nil
	}
	if err != nil {
		return "", fault.Evidence{}, err
	}
	present := in.Presence == provider.Present
	ev := a.evidence(fault.EvidenceRecovery, h, w, flag("mutation_present", present), count("exercised_ops", s.Exercised), count("held_ops", s.Affected))
	if !present && s.Exercised > 0 && s.Affected == 0 {
		return episode.RecoveryRecovered, ev, nil
	}

	return episode.RecoveryNotObserved, ev, nil
}
