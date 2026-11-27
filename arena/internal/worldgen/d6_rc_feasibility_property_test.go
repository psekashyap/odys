package worldgen

import (
	"errors"
	"testing"
)

// T4: every emitted v3 world is executable by construction.
//
// For >= 200 deterministic seeds of each regime that the Day-6 campaign
// runs, every world that generates successfully must satisfy, under the
// same shared amplification model the generator and the qualification
// policy use:
//
//   - per-hop timeout/headroom: every sync call and front-door route
//     completes, worst case, inside SyncTimeoutHeadroom of its timeout;
//   - sync admission: at the executable rate, every service's in-flight
//     HTTP work (Little's law) stays within util * shed * max_concurrent;
//   - async utilization: every serialized consumer stays within the
//     baseline utilization target;
//   - the 1-RPS executable minimum.
//
// A seed that cannot satisfy the contract must fail closed with
// ErrWorldInfeasible; any other generation error is a regression.
const d6PropertySeeds = 200

func TestD6RCEmittedWorldsAreExecutable(t *testing.T) {
	if testing.Short() {
		t.Skip("property test over 200 seeds per regime")
	}

	for _, regime := range []string{"medium_mixed", "large_sparse"} {
		regime := regime
		t.Run(regime, func(t *testing.T) {
			t.Parallel()
			emitted, infeasible := 0, 0

			for i := 0; i < d6PropertySeeds; i++ {
				seed := int64(7_000_001 + 7919*i)
				bundle, err := Generate(GenerationInput{
					Seed:                    seed,
					Regime:                  regime,
					GeneratorSHA:            "abc123",
					WorldSchemaVersion:      "v1",
					GenerationConfigVersion: GenerationConfigVersion,
					LoadProfile:             testLoadProfile,
				})
				if err != nil {
					if errors.Is(err, ErrWorldInfeasible) {
						infeasible++
						continue
					}
					t.Fatalf("seed %d: generation failed with a non-fail-closed error: %v", seed, err)
				}
				emitted++

				world := bundle.World
				util := world.Traffic.BaselineUtilizationTarget
				report, err := EvaluateWorldExecutionCapacity(d6EpisodeWorld(world, 10))
				if err != nil {
					t.Fatalf("seed %d: evaluate: %v", seed, err)
				}
				if len(report.TimeoutViolations) != 0 {
					t.Fatalf("seed %d: emitted world violates per-hop timeout headroom: %+v", seed, report.TimeoutViolations[0])
				}
				if report.RawSafePeakRPS < 1 || !report.Feasible {
					t.Fatalf("seed %d: emitted world below 1-RPS executable minimum: %+v", seed, report)
				}

				// The rate the qualification policy would drive.
				rate := float64(report.SafePeakRPS)
				if rate > 10 {
					rate = 10
				}
				amp := report.Amplification
				for q, m := range amp.QueueMultiplicity {
					if u := rate * m * amp.QueueServiceMs[q] / 1000; u > util+1e-9 {
						t.Fatalf("seed %d: %s utilization %.3f > %.2f at %.0f RPS", seed, q, u, util, rate)
					}
				}
				for _, cfg := range runtimeConfigsForWorld(world) {
					s := cfg.Service.Name
					inflight := rate * amp.HTTPMultiplicity[s] * amp.HTTPWorstLatencyMs[s] / 1000
					limit := util * admissionShed(cfg) * float64(cfg.Server.MaxConcurrent)
					if inflight > limit+1e-9 {
						t.Fatalf("seed %d: %s in-flight %.2f > admission %.2f at %.0f RPS", seed, s, inflight, limit, rate)
					}
				}
			}

			t.Logf("%s: emitted=%d fail_closed=%d of %d seeds", regime, emitted, infeasible, d6PropertySeeds)
			if emitted == 0 {
				t.Fatalf("%s: no seed produced an executable world; the property is vacuous", regime)
			}
		})
	}
}
