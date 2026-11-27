package live

import (
	"context"
	"errors"
	"fmt"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// RunQualification is the single entry point of the live exact-ID harness.
// It registers F1-F6 as CONTRACT_VERIFIED in a private registry and runs the
// harness for exactly one ID through Registry.ResolveForQualification, over
// the real resolver. It never changes a registered qualification state:
// promotion to QUALIFIED is the user's decision after reading the report.
func RunQualification(ctx context.Context, actuatorID string, r *Resolver) (actuator.QualificationReport, error) {
	reg := fault.NewRegistry()
	if err := actuator.RegisterAll(reg, actuator.Env{Resolver: r, Now: r.deps.Now}); err != nil {
		return actuator.QualificationReport{ID: actuatorID}, err
	}

	return runWithSetup(ctx, actuatorID, r, reg, func(env actuator.QualificationEnv) (actuator.QualificationReport, error) {
		return actuator.Qualify(ctx, actuatorID, env)
	})
}

// RunProviderQualification is the live exact-ID entry point for one
// IMPLEMENTED_UNVERIFIED actuator. It registers only the unverified
// actuators and runs the harness through the registry's provider-
// qualification gate, which requires the operator opt-in bound to that same
// ID. It never changes a registered qualification state.
func RunProviderQualification(ctx context.Context, actuatorID string, optIn fault.OperatorOptIn, r *Resolver) (actuator.QualificationReport, error) {
	reg := fault.NewRegistry()
	if err := actuator.RegisterUnverified(reg, actuator.Env{Resolver: r, Now: r.deps.Now}); err != nil {
		return actuator.QualificationReport{ID: actuatorID}, err
	}

	return runWithSetup(ctx, actuatorID, r, reg, func(env actuator.QualificationEnv) (actuator.QualificationReport, error) {
		return actuator.QualifyProviderUnverified(ctx, actuatorID, optIn, env)
	})
}

func runWithSetup(ctx context.Context, actuatorID string, r *Resolver, reg *fault.Registry, qualify func(actuator.QualificationEnv) (actuator.QualificationReport, error)) (rep actuator.QualificationReport, err error) {
	env, err := r.QualificationEnv(actuatorID, reg)
	if err != nil {
		return actuator.QualificationReport{ID: actuatorID}, err
	}
	// R11: refuse out-of-range, missing or unknown parameters before anything
	// is touched, including the runtime-control setup below (a workload
	// mutation). It is the registered Definition's own check; Prepare re-runs
	// it inside the harness (defence in depth).
	if err := actuator.ValidateParams(actuatorID, env.Params); err != nil {
		return actuator.QualificationReport{ID: actuatorID}, fmt.Errorf("qualification %s: parameters refused before any mutation: %w", actuatorID, err)
	}

	// Runtime-control setup, only for the runtime-intervention actuators and
	// only when the operator explicitly opted the target in. It is recorded
	// as its own steps and always restored, even when the harness fails.
	var setupRef provider.Ref
	if t, ok := r.cfg.Targets[env.Ref]; ok && t.EnableRuntimeControl && usesRuntimeControl(actuatorID) {
		setupRef = env.Ref
	}
	if setupRef != "" {
		if err := r.EnableRuntimeControl(ctx, setupRef); err != nil {
			return actuator.QualificationReport{ID: actuatorID, Steps: []actuator.Step{{Name: StepSetupRuntimeControl, Status: "FAILED"}}}, err
		}
		defer func() {
			rc, cancel := restoreContext()
			defer cancel()

			status := "OK"
			if rerr := r.RestoreRuntimeControl(rc, setupRef); rerr != nil {
				status = "FAILED"
				err = errors.Join(err, rerr)
				rep.Passed = false
			}
			rep.Steps = append(rep.Steps, actuator.Step{Name: StepRestoreRuntimeControl, Status: status})
		}()
	}

	rep, err = qualify(env)
	if setupRef != "" {
		rep.Steps = append([]actuator.Step{{Name: StepSetupRuntimeControl, Status: "OK"}}, rep.Steps...)
	}

	return rep, err
}

// Setup steps recorded around a runtime-control qualification.
const (
	StepSetupRuntimeControl   = "setup_runtime_control"
	StepRestoreRuntimeControl = "restore_runtime_control"
)

// usesRuntimeControl reports whether an actuator reaches arena-node through
// the runtime control listener (F2, F3, F5 and the three unverified provider actuators; the Kafka pause uses the same loopback transport).
func usesRuntimeControl(actuatorID string) bool {
	switch actuatorID {
	case actuator.ActuatorServiceLatency, actuator.ActuatorErrorRate, actuator.ActuatorRedisLatency,
		actuator.ActuatorKafkaConsumerSlowdown, actuator.ActuatorRabbitConsumerSlowdown, actuator.ActuatorMinIOLatency:
		return true
	}

	return false
}
