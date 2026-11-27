package liveworld

import (
	"errors"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func TestD6WorldgenExecutionCapacityMatchesQualification(
	t *testing.T,
) {
	for _, regime := range []string{
		"small_sparse",
		"medium_mixed",
	} {
		for seed := int64(1); seed <= 20; seed++ {
			bundle, err := worldgen.Generate(
				worldgen.GenerationInput{
					Seed:                    seed,
					Regime:                  regime,
					GeneratorSHA:            "d6-worldgen-liveworld-parity-test",
					WorldSchemaVersion:      "v1",
					GenerationConfigVersion: worldgen.GenerationConfigVersion,
					LoadProfile:             worldgen.LoadProfileHealthyNormal,
					TraceSink:               true,
				},
			)

			// Generation config v3 fails closed on a world that cannot
			// execute its own traffic; there is nothing to compare.
			if errors.Is(err, worldgen.ErrWorldInfeasible) {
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

			// The qualification policy is bounded by the combined
			// execution capacity (async consumers and sync admission,
			// D6-RC-01/02); the generator must see the same number.
			wg, err :=
				worldgen.EvaluateWorldExecutionCapacity(
					bundle.World,
				)

			if err != nil {
				t.Fatalf(
					"regime=%s synthetic_seed=%d worldgen: %v",
					regime,
					seed,
					err,
				)
			}

			lw, err :=
				deriveQualificationTrafficDecision(
					bundle.World,
				)

			if err != nil {
				t.Fatalf(
					"regime=%s synthetic_seed=%d liveworld: %v",
					regime,
					seed,
					err,
				)
			}

			if wg.RawSafePeakRPS !=
				lw.rawSafePeakRPS {
				t.Fatalf(
					"regime=%s synthetic_seed=%d raw safe peak drift: worldgen=%d liveworld=%d",
					regime,
					seed,
					wg.RawSafePeakRPS,
					lw.rawSafePeakRPS,
				)
			}
		}
	}
}
