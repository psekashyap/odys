package episodeharness

import (
	"context"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

// Run-level pre-injection screen gate (release candidate Path A,
// rule F02-MTA-1, docs/SAFETY.md#who-can-start-an-experiment).
//
// The version-8 options screen (experiment_options.go) is part of the scenario:
// it changes the scenario version, front door, onset and phase policy. The
// gate is the same refuse-only screen as a RUN-LEVEL safety check, outside
// the scenario: its canonical bytes, plan ID, digest, schedule, onset,
// traffic and timing are exactly the unscreened scenario's. The runner
// evaluates it on the admitted baseline, before the truth is sealed and
// before anything is injected, and records it in Result.Screen:
//
//   - B x A x stress >= ceiling, a nil probe, or a missing, unknown or
//     non-finite baseline internal rate is ErrScreenRefused and nothing
//     is injected;
//   - it applies to exactly two shapes: a single-fault E2 version 4 whose
//     fault is F-SERVICE-LATENCY (ordinary F02), and the E4 version-11
//     causal chain whose cause is F-SERVICE-LATENCY and whose effect is
//     the F-POD-CRASH member (DC-1). Any other scenario, a scenario carrying
//     experiment options, or a gate plus an options screen is refused
//     before anything is admitted or touched;
//   - for the E4 v11 compound the projection is B x A x K x stress, where K
//     is the world's failure-retry bound for the two member services
//     (worldgen.FailureRetryBound, K >= 1): the compound is screened at
//     least as conservatively as single F02 (REVIEWED DECISION POINT D-2).

// PreInjectionGateSchema versions the sealed gate file.
const PreInjectionGateSchema = "arena.factory.pre-injection-screen.v1"

// The F02-MTA-1 raise-only floors (factory/rules/f02_mta1.py RULE
// a_floor 6.43 and stress_floor 1.25, V1_REFERENCE). The gate refuses any
// amplification or stress below them, so a gate file can only tighten the
// rule's screen, never loosen it (REVIEWED DECISION POINT D-1). The
// version-8 options screen keeps its own bounds unchanged.
const (
	GateAmplificationFloor = 6.43
	GateStressFloor        = 1.25
)

// PreInjectionGate is the run-level screen: the sealed screen and, for the
// E4 v11 compound only, the world's failure-retry bound K.
type PreInjectionGate struct {
	Screen ExperimentScreen
	// RetryBound is K: 0 for the single-fault E2 gate, >= 1 for the E4 v11
	// compound gate (worldgen.FailureRetryBound over the generated world).
	RetryBound int
}

// Validate checks the screen's own bounds (validateScreen, shared with the
// version-8 screen) and the F02-MTA-1 floors.
func (g PreInjectionGate) Validate() error {
	x := g.Screen
	if err := validateScreen(&x); err != nil {
		return fmt.Errorf("pre-injection gate: %w", err)
	}
	if !(x.Amplification >= GateAmplificationFloor) || !(x.Stress >= GateStressFloor) {
		return fmt.Errorf("pre-injection gate: amplification %g / stress %g below the F02-MTA-1 raise-only floors %g / %g",
			x.Amplification, x.Stress, GateAmplificationFloor, GateStressFloor)
	}
	if g.RetryBound < 0 {
		return fmt.Errorf("pre-injection gate: retry bound %d", g.RetryBound)
	}

	return nil
}

// GateShape reports whether sc is one of the two shapes the gate applies to
// and, if so, whether it is the compound (which needs K >= 1). It reads the
// scenario only.
func GateShape(sc Scenario) (compound bool, err error) {
	switch {
	case sc.Experiment != nil:
		return false, fmt.Errorf("pre-injection gate: scenario %s v%d carries experiment options (their own screen); the gate applies to the unoptioned scenario only", sc.ID, sc.Version)
	// factory-run's bare E2 is the FactoryFaultVersion overlay (fixed
	// Factory timing); the reference v4 E2 stays gateable.
	case sc.ID == E2 && (sc.Version == Version || sc.Version == FactoryFaultVersion) && len(sc.Faults) == 1 && len(sc.Plan.Faults) == 1 &&
		sc.Faults[0].FaultID == actuator.ActuatorServiceLatency:
		return false, nil
	// The E4 v11 chain, or its v14 load-profile overlay (factory-run's
	// E4/v11 since COMPOUND-LP).
	case sc.ID == E4 && sc.isCausalChain() && len(sc.Faults) == 2 && len(sc.Plan.Faults) == 2 &&
		sc.Faults[0].FaultID == actuator.ActuatorServiceLatency && sc.Faults[1].FaultID == DC1MemberB:
		return true, nil
	}

	return false, fmt.Errorf("pre-injection gate: scenario %s v%d is neither a single-fault E2 v%d of %s nor the E4 v%d chain %s > %s",
		sc.ID, sc.Version, Version, actuator.ActuatorServiceLatency, CausalChainVersion, actuator.ActuatorServiceLatency, DC1MemberB)
}

// check is the runner's admission of the gate for sc, before anything is
// admitted or touched.
func (g PreInjectionGate) check(sc Scenario) error {
	if err := g.Validate(); err != nil {
		return err
	}
	compound, err := GateShape(sc)
	if err != nil {
		return err
	}
	switch {
	case compound && g.RetryBound < 1:
		return fmt.Errorf("pre-injection gate: the E4 v%d compound needs its failure-retry bound K >= 1", CausalChainVersion)
	case !compound && g.RetryBound != 0:
		return fmt.Errorf("pre-injection gate: a single-fault E2 gate carries no retry bound (got %d)", g.RetryBound)
	}

	return nil
}

// screen evaluates the gate on the admitted baseline [start, end].
func (g PreInjectionGate) screen(ctx context.Context, probe ScreenProbe, start, end time.Time) (*ScreenRecord, error) {
	return screenWith(ctx, g.Screen, g.RetryBound, probe, start, end)
}
