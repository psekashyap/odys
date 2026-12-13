package worldgen

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Regression fixtures for request amplification, executability and runtime
// overhead (recorded during a root-cause investigation).
//
// world-950180.json is the sealed world.json of the Gate-B episode that
// diverged live on queue-004 (Kafka lag 7863 -> 14817 -> 22197) while the v2
// capacity model admitted EffectiveRPS=7. world-335556.json is the world
// whose 27 live per-queue arrival rates were measured in the healthy
// diagnostic run 04. Both were produced by generator dfea459 (v2 semantics)
// and are kept byte-for-byte; they are evidence, not generator output of
// this revision.
func loadD6RootCauseWorld(t *testing.T, name string) WorldSpec {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join("testdata", "recorded-worlds", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}

	var world WorldSpec
	if err := json.Unmarshal(raw, &world); err != nil {
		t.Fatalf("decode fixture %s: %v", name, err)
	}

	return world
}

// d6EpisodeWorld mirrors liveworld.episodeTrafficWorld: the episode plan
// drives a steady arrival process at its planned rate with no burst.
func d6EpisodeWorld(world WorldSpec, plannedRPS int) WorldSpec {
	world.Traffic.Profile = "steady"
	world.Traffic.RequestsPerSecond = plannedRPS
	world.Traffic.BurstMultiplier = 1

	return world
}

// T2 (behavioural part). Seed 950180 was planned at 10 RPS and the v2 model
// admitted 7 RPS. Live, queue-004 received 7 records per entry request and
// its serialized consumer diverged. A correct capacity model must never
// admit 7 RPS for this world.
func TestD6RC01World950180MustNotAdmitSevenRPS(t *testing.T) {
	world := d6EpisodeWorld(
		loadD6RootCauseWorld(t, "world-950180.json"),
		10,
	)

	report, err := EvaluateAsyncExecutionCapacity(world)
	if err != nil {
		t.Fatalf("EvaluateAsyncExecutionCapacity: %v", err)
	}

	if report.SafePeakRPS >= 7 || report.RawSafePeakRPS >= 7 {
		t.Fatalf(
			"capacity model admits %d RPS (raw %d, limiting %s/%s, budget %d ms); queue-004 receives 7 records per request and diverged live at 7 RPS",
			report.SafePeakRPS,
			report.RawSafePeakRPS,
			report.LimitingQueue,
			report.LimitingService,
			report.RecordBudgetMilliseconds,
		)
	}
}

// T8. Emitted topology and capacity semantics changed (multiplicity-aware
// feasibility pruning), so the generation configuration version moved from
// v2 to v3, and a v2 request must be refused rather than silently produced
// with later semantics. Since Factory-v4 the current semantics are v4
// (TestFactoryV4GenerationConfigVersionBoundary); the v2 refusal is
// historical behaviour that still holds.
func TestD6RCHistoricalV2RequestIsRefused(t *testing.T) {
	input := GenerationInput{
		Seed:                    26,
		Regime:                  "small_sparse",
		GeneratorSHA:            "abc123",
		WorldSchemaVersion:      "v1",
		GenerationConfigVersion: "v2",
		LoadProfile:             testLoadProfile,
	}

	_, err := Generate(input)
	if err == nil {
		t.Fatalf("Generate accepted historical generation_config_version v2")
	}
	if !strings.Contains(err.Error(), "v2") || !strings.Contains(err.Error(), GenerationConfigVersion) {
		t.Fatalf("v2 refusal must name both versions, got: %v", err)
	}

	input.GenerationConfigVersion = GenerationConfigVersion
	_, bundle := d6FirstGenerated(t, input, nil)
	if bundle.World.GenerationConfigVersion != GenerationConfigVersion {
		t.Fatalf("world labelled %q want %s", bundle.World.GenerationConfigVersion, GenerationConfigVersion)
	}
	var serialized struct {
		GenerationConfigVersion string `json:"generation_config_version"`
	}
	if err := json.Unmarshal(bundle.Files["world.json"], &serialized); err != nil {
		t.Fatal(err)
	}
	if serialized.GenerationConfigVersion != GenerationConfigVersion {
		t.Fatalf("serialized world records generation_config_version %q want %s", serialized.GenerationConfigVersion, GenerationConfigVersion)
	}
}

// T8 (historical identifiability). A historical v2 world remains decodable
// and keeps its own label: it is never reinterpreted as v3 or v4.
func TestD6RCHistoricalV2WorldKeepsItsLabel(t *testing.T) {
	for _, name := range []string{"world-950180.json", "world-335556.json"} {
		world := loadD6RootCauseWorld(t, name)
		if world.GenerationConfigVersion != "v2" {
			t.Fatalf("%s labelled %q want v2", name, world.GenerationConfigVersion)
		}
		if world.GenerationConfigVersion == GenerationConfigVersion {
			t.Fatalf("%s: historical v2 world is indistinguishable from current generation semantics", name)
		}
	}
}
