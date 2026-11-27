package live

import (
	"context"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

const probeInterval = 250 * time.Millisecond

// liveDefaults are qualification-scale parameters (the actuator's own default
// is its mildest bounded value, which is too small to observe live).
var liveDefaults = map[string]map[string]int64{
	actuator.ActuatorPodCrash:       {"pod_count": 1},
	actuator.ActuatorServiceLatency: {"latency_ms": 200},
	actuator.ActuatorErrorRate:      {"error_ppm": 500000},
	actuator.ActuatorPostgresLock:   {"hold_ms": 120000, "lock_rows": 1},
	actuator.ActuatorRedisLatency:   {"latency_ms": 200},
	// UNVERIFIED defaults: qualification-scale, never executed live.
	actuator.ActuatorKafkaConsumerSlowdown:  {"partition": -1},
	actuator.ActuatorRabbitConsumerSlowdown: {"delay_ms": 500},
	actuator.ActuatorMinIOLatency:           {"latency_ms": 200},
	actuator.ActuatorBadDeploy:              {"bad_variant": 1, "restore_on_recover": 1},
}

// QualificationParams is the parameter set the exact-ID qualification of
// actuatorID runs with: the live qualification-scale default overlaid with
// the operator's override from the configuration (R11: one definition, used
// by QualificationEnv and by the early validation alike).
//
// R11b (Day 9 A2): on the production Gate-A path (QualificationAttemptID
// set, the bound attempt identity of a sealed rung) no live default is
// overlaid. The run uses exactly the configured parameters, so a missing
// parameter is refused by the early check (actuator.ValidateParams, before
// any mutation) instead of silently becoming, for example, error_ppm=500000.
// The legacy operator path (no attempt identity) keeps its defaults.
func (c Config) QualificationParams(actuatorID string) map[string]int64 {
	params := map[string]int64{}
	if c.QualificationAttemptID == "" {
		for k, v := range liveDefaults[actuatorID] {
			params[k] = v
		}
	}
	for k, v := range c.Params[actuatorID] {
		params[k] = v
	}

	return params
}

// QualificationEnv builds the exact-ID qualification environment for one
// actuator. The registry is supplied by the caller and is the only way the
// harness reaches the actuator: it resolves through
// Registry.ResolveForQualification, never around it.
func (r *Resolver) QualificationEnv(actuatorID string, reg *fault.Registry) (actuator.QualificationEnv, error) {
	ref, ok := r.cfg.Qualify[actuatorID]
	if !ok {
		return actuator.QualificationEnv{}, fmt.Errorf("%w: no target configured for %s", ErrNotConfigured, actuatorID)
	}

	params := r.cfg.QualificationParams(actuatorID)

	phase := r.cfg.phase()

	env := actuator.QualificationEnv{
		Registry:  reg,
		Resolver:  r,
		Ref:       ref,
		Now:       r.deps.Now,
		EpisodeID: "ep-qualify",
		Params:    params,
		FaultTTL:  30 * time.Minute,
		Traffic: func(ctx context.Context, _ actuator.Phase) error {
			return r.Drive(ctx, ref, phase, probeInterval)
		},
	}
	if r.cfg.QualificationAttemptID != "" {
		env.EpisodeID = r.cfg.QualificationAttemptID
	}
	// F6 only: a restored rollout is control-plane reconciliation, not yet a
	// settled dataplane (see stabilizeImageSwap). F1-F5 are unchanged.
	if actuatorID == actuator.ActuatorBadDeploy {
		env.StabilizeRecovery = func(ctx context.Context, key provider.MutationKey) (actuator.Diagnostic, error) {
			return r.stabilizeImageSwap(ctx, ref, key)
		}
		env.DescribeRecoveryWindow = func(ctx context.Context, key provider.MutationKey, w fault.ObservationWindow) actuator.Diagnostic {
			return r.describeImageSwapRecovery(ctx, ref, key, w)
		}
	}

	return env, nil
}
