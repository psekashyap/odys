package liveworld

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func loadD6PolicyWorld(t *testing.T, name string) worldgen.WorldSpec {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "worldgen", "testdata", "d6_rootcause", name))
	if err != nil {
		t.Fatal(err)
	}
	var world worldgen.WorldSpec
	if err := json.Unmarshal(raw, &world); err != nil {
		t.Fatal(err)
	}

	return world
}

// D6-RC-01: the episode traffic policy must not reintroduce the
// one-record-per-request assumption. Seed 950180 was admitted at 7 RPS by
// the v2 model; with arrival multiplicity it is below the executable
// minimum and the episode must be refused before deployment.
func TestD6RCQualificationPolicyRefuses950180(t *testing.T) {
	world := episodeTrafficWorld(loadD6PolicyWorld(t, "world-950180-v2.json"), 10)

	decision, err := deriveQualificationTrafficDecision(world)
	if err != nil {
		t.Fatal(err)
	}
	if decision.rawSafePeakRPS >= 1 {
		t.Fatalf("policy admits %d RPS for a world whose queue-009 receives 49.5 records per request", decision.rawSafePeakRPS)
	}
	if decision.LimitingCause != "async_queue" || decision.LimitingQueue == "" || decision.ArrivalMultiplicity <= 1 {
		t.Fatalf("decision does not record the limiting cause: %+v", decision)
	}

	_, _, err = applyTrafficPolicyToManifest(loadD6PolicyWorld(t, "world-950180-v2.json"), nil, 10)
	if err == nil || !strings.Contains(err.Error(), "below minimum executable qualification traffic 1 rps") {
		t.Fatalf("episode deploy of 950180 was not refused: %v", err)
	}
}

// Seed 335556 (diagnostic run 04) was the one healthy world; its live
// consumers nevertheless ran above the 0.5 utilization target at 1 RPS:
// queue-026 6.72 records/s * 88.8 ms = 0.60 and queue-027 18.76 * 28.8 ms
// = 0.54 (the post-activation divergence false positive fired on
// queue-026). The corrected model must not admit it either.
func TestD6RCQualificationPolicyRefusesLiveOverTarget335556(t *testing.T) {
	world := episodeTrafficWorld(loadD6PolicyWorld(t, "world-335556-v2.json"), 10)

	decision, err := deriveQualificationTrafficDecision(world)
	if err != nil {
		t.Fatal(err)
	}
	if decision.rawSafePeakRPS >= 1 {
		t.Fatalf("policy admits %d RPS; live consumers exceeded the 0.5 target at 1 RPS", decision.rawSafePeakRPS)
	}
}

// For an emitted v3 world the decision records the limiting cause and the
// predicted utilization at the effective rate, which never exceeds the
// utilization target.
func TestD6RCQualificationPolicyRecordsPredictedUtilization(t *testing.T) {
	checked := 0
	for seed := int64(8_100_001); seed < 8_100_041 && checked < 5; seed++ {
		bundle, err := worldgen.Generate(worldgen.GenerationInput{
			Seed: seed, Regime: "medium_mixed", GeneratorSHA: "d6-rc-policy",
			WorldSchemaVersion: "v1", GenerationConfigVersion: worldgen.GenerationConfigVersion,
			LoadProfile: worldgen.LoadProfileHealthyNormal,
		})
		if errors.Is(err, worldgen.ErrWorldInfeasible) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		checked++

		decision, err := deriveQualificationTrafficDecision(episodeTrafficWorld(bundle.World, 10))
		if err != nil {
			t.Fatal(err)
		}
		if decision.EffectiveRPS < 1 || decision.EffectiveRPS > 10 || decision.rawSafePeakRPS < 1 {
			t.Fatalf("seed %d: emitted world not executable: %+v", seed, decision)
		}
		if decision.LimitingCause == "" || decision.PredictedUtilization <= 0 {
			t.Fatalf("seed %d: decision lacks limiting cause / utilization evidence: %+v", seed, decision)
		}
		if decision.PredictedUtilization > decision.BaselineUtilizationTarget+1e-9 {
			t.Fatalf("seed %d: predicted utilization %.3f exceeds target %.2f at %d RPS",
				seed, decision.PredictedUtilization, decision.BaselineUtilizationTarget, decision.EffectiveRPS)
		}
	}
	if checked == 0 {
		t.Fatal("no emitted world checked")
	}
}
