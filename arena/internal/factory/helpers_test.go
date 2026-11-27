package factory

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

const testGeneratorSHA = "0123456789abcdef0123456789abcdef01234567"

// generateWorld returns the first v4 world, scanning from seed, whose
// generation succeeds and that accept admits (nil admits any). Only
// worldgen.ErrWorldInfeasible is skipped.
func generateWorld(t *testing.T, seed int64, regime string, profile worldgen.HealthyLoadProfile, accept func(worldgen.Bundle) bool) worldgen.Bundle {
	t.Helper()
	for i := int64(0); i < 96; i++ {
		b, err := worldgen.Generate(worldgen.GenerationInput{
			Seed:                    seed + i,
			Regime:                  regime,
			GeneratorSHA:            testGeneratorSHA,
			WorldSchemaVersion:      "v1",
			GenerationConfigVersion: worldgen.GenerationConfigVersion,
			LoadProfile:             profile,
		})
		if errors.Is(err, worldgen.ErrWorldInfeasible) {
			continue
		}
		if err != nil {
			t.Fatalf("generate %s/%d/%s: %v", regime, seed+i, profile, err)
		}
		if accept == nil || accept(b) {
			return b
		}
	}
	t.Fatalf("no acceptable %s world from seed %d for %s", regime, seed, profile)

	return worldgen.Bundle{}
}

// historicalV3World is the sealed v3 world.json kept as worldgen evidence.
func historicalV3World(t *testing.T) worldgen.WorldSpec {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "worldgen", "testdata", "d6_rootcause", "world-270831-v3.json"))
	if err != nil {
		t.Fatal(err)
	}
	var w worldgen.WorldSpec
	if err := json.Unmarshal(raw, &w); err != nil {
		t.Fatal(err)
	}

	return w
}

func f64(v float64) *float64 { return &v }

func i64(v int64) *int64 { return &v }

func validCampaign() CampaignProvenance {
	return CampaignProvenance{
		Program:                 "autonomous-aiops",
		CampaignOrigin:          "D7F4-continuous-v1",
		CampaignGeneration:      i64(0),
		SelectionMode:           SelectionCampaignSampling,
		QualificationMode:       QualificationNone,
		CampaignAuthoritySHA256: "814034f2a1e39cc09bb80597f88aa61d40c48766c4cf0831ff3040b18e9b0d25",
		RuntimeCohortID:         "cohort-16vcpu-kind-01",
	}
}
