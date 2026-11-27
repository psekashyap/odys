package worldgen

import (
	"errors"
	"testing"
)

func TestD6GeneratedWorldsKeepExecutableAsyncQueueSubset(
	t *testing.T,
) {
	// Since generation config v3 a draft world that cannot execute its own
	// traffic fails closed with ErrWorldInfeasible (D6-RC-02) instead of
	// being emitted. Every EMITTED world must still keep a non-empty async
	// queue subset that sustains the 1-RPS minimum under the
	// multiplicity-aware model, and each regime must emit executable worlds.
	for _, regime := range []string{
		"small_sparse",
		"medium_mixed",
	} {
		executable, failClosed := 0, 0

		for seed := int64(1); seed <= 40; seed++ {
			bundle, err := Generate(
				GenerationInput{
					Seed:                    seed,
					Regime:                  regime,
					GeneratorSHA:            "d6-executability-contract-test",
					WorldSchemaVersion:      "v1",
					GenerationConfigVersion: GenerationConfigVersion,
					LoadProfile:             testLoadProfile,
					TraceSink:               true,
				},
			)

			if errors.Is(err, ErrWorldInfeasible) {
				failClosed++
				continue
			}

			if err != nil {
				t.Fatalf(
					"regime=%s synthetic_seed=%d generate: %v",
					regime,
					seed,
					err,
				)
			}

			if len(bundle.World.Queues) == 0 {
				t.Fatalf(
					"regime=%s synthetic_seed=%d lost all async queues",
					regime,
					seed,
				)
			}

			report, err :=
				EvaluateAsyncExecutionCapacity(
					bundle.World,
				)

			if err != nil {
				t.Fatalf(
					"regime=%s synthetic_seed=%d evaluate: %v",
					regime,
					seed,
					err,
				)
			}

			if report.RawSafePeakRPS < 1 {
				t.Fatalf(
					"regime=%s synthetic_seed=%d raw_safe_peak=%d queue=%s service=%s budget_ms=%d",
					regime,
					seed,
					report.RawSafePeakRPS,
					report.LimitingQueue,
					report.LimitingService,
					report.RecordBudgetMilliseconds,
				)
			}

			executable++
		}

		t.Logf(
			"SUMMARY regime=%s total=40 executable=%d fail_closed=%d subminimum=0",
			regime,
			executable,
			failClosed,
		)

		if executable == 0 {
			t.Fatalf("regime=%s emitted no executable world", regime)
		}
	}
}
