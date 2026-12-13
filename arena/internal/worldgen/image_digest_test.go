package worldgen

import "testing"

func TestGenerationNeedsNoExecutionImageIdentity(t *testing.T) {
	input := GenerationInput{
		Seed:                    41001,
		Regime:                  "small_sparse",
		GeneratorSHA:            "test-generator",
		WorldSchemaVersion:      "v1",
		GenerationConfigVersion: "v4",
		LoadProfile:             testLoadProfile,
	}

	if _, err := Generate(input); err != nil {
		t.Fatalf("generation without execution image identity: %v", err)
	}
}
