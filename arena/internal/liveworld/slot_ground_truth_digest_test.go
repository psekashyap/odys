package liveworld

// DEF-027 (Day 8, DIAGNOSTIC/UNQUALIFIED, offline, test-only): pins the
// digest of the materialized world's private slot ground truth, derived by
// the deploy path's own unexported code (parseDeployRequest ->
// worldgen.Generate -> worldSlotGroundTruth), for the two worlds the DEF-027
// independence evidence uses. episodeharness/independent_compound_test.go pins
// the same digests for the slots it hands to the unchanged proveIndependent,
// so the offline proof runs over exactly the graph a live episode would.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func TestDEF027WorldSlotGroundTruthDigests(t *testing.T) {
	cases := []struct {
		regime string
		seed   int64
		bundle string
		slots  string
	}{
		{"small_sparse", 91000001, "464a0cf7e6e73d270e382ecf239f776102be5fc375b6f1e501ad8af546f050f5",
			"3530f77dca13da5b22710ecd507fb98ce71114ac6ed50e58d673335058f87ca7"},
		{"small_dense", 482302501, "ec49f4f1f3714dbf0a1d54770eabe7086b10c18ec108fd70a2ec286c1bab5e94",
			"bb4923450fdc832b5aeb158987ed491a1f97096c18a0c929be16b5709b25f9a5"},
	}
	for _, c := range cases {
		t.Run(c.regime, func(t *testing.T) {
			// The candidate episode world block (TARGETS.json "world") as
			// fault/live.EpisodeWorld.LoadProfileSpec renders it.
			spec := EpisodeSpec{
				Seed: c.seed, Regime: c.regime, GeneratorSHA: "aeb3767a36688a79bb954c846569feca94719fe9",
				WorldSchemaVersion: "v1", GenerationConfigVersion: "v4", LoadProfile: "HEALTHY_NORMAL",
				EpisodeID: "d8lv3-def027offline", ProfileName: "kind-local",
				ArenaImageRepository: "registry.example.invalid/retired-project/arena-dependencies/arena-runtime",
				ArenaImageDigest:     "sha256:c93b741557bcacc9e73c92b1210cf49745e1f971b930e6c87b161c9f3b7dae8e",
				ClusterCPUMilli:      12000, ClusterMemoryMiB: 48128, ClusterPods: 165, TraceSink: true, LoadProfileTraffic: true,
			}
			request, err := parseDeployRequest(spec.Args())
			if err != nil {
				t.Fatalf("parse deploy request: %v", err)
			}
			bundle, err := worldgen.Generate(request.GenerationInput)
			if err != nil {
				t.Fatalf("generate: %v", err)
			}
			if bundle.WorldBundleSHA256 != c.bundle {
				t.Fatalf("bundle %s, want %s", bundle.WorldBundleSHA256, c.bundle)
			}
			slots, err := worldSlotGroundTruth(bundle.Files)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(slots)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(raw)
			if got := hex.EncodeToString(sum[:]); got != c.slots {
				t.Fatalf("worldSlotGroundTruth digest %s, want %s", got, c.slots)
			}
		})
	}
}

// The cluster-free deploy admission (StaticAdmission: generation, deployment
// profile, materialization against the declared kind-local cluster's safe
// limit, deploy plan) of the DEF-027 worlds under the campaign deploy args.
// small_dense/670547661 is the IC-4 alternative world (rabbitmq), so it must
// fit the same cluster before any Gate-A is planned on it.
func TestDEF027StaticAdmissionOfCompoundWorlds(t *testing.T) {
	for _, c := range []struct {
		seed   int64
		bundle string
	}{
		{482302501, "ec49f4f1f3714dbf0a1d54770eabe7086b10c18ec108fd70a2ec286c1bab5e94"},
		{670547661, "51d8750a6140d0d60be9d39c9781a888f8ca8ed3439e69397ee70287663bef36"},
	} {
		spec := EpisodeSpec{
			Seed: c.seed, Regime: "small_dense", GeneratorSHA: "aeb3767a36688a79bb954c846569feca94719fe9",
			WorldSchemaVersion: "v1", GenerationConfigVersion: "v4", LoadProfile: "HEALTHY_NORMAL",
			EpisodeID: "d8lv3-def027offline", ProfileName: "kind-local",
			ArenaImageRepository: "registry.example.invalid/retired-project/arena-dependencies/arena-runtime",
			ArenaImageDigest:     "sha256:c93b741557bcacc9e73c92b1210cf49745e1f971b930e6c87b161c9f3b7dae8e",
			ClusterCPUMilli:      12000, ClusterMemoryMiB: 48128, ClusterPods: 165, TraceSink: true, LoadProfileTraffic: true,
		}
		got, err := spec.StaticAdmission()
		if err != nil {
			t.Fatalf("small_dense/%d: static admission refused: %v", c.seed, err)
		}
		if got.WorldBundleSHA256 != c.bundle {
			t.Fatalf("small_dense/%d: bundle %s, want %s", c.seed, got.WorldBundleSHA256, c.bundle)
		}
		t.Logf("DEF027_STATIC_ADMISSION small_dense/%d %+v", c.seed, got)
	}
}
