package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The world block of both live F01 episodes on kind-odys-factory (2026-11-11); only the seed differs.
const liveBlock = `{"arena_image_digest":"sha256:c102c6eb847253c17a2919bea5303c5df7d838c99d2012c84023022f14dfb709",
"arena_image_repository":"localhost/arena-runtime","cluster_cpu_milli":12000,"cluster_memory_mib":48128,"cluster_pods":165,
"generation_config_version":"v4","generator_sha":"c4328fd56fb87f304e30cab39689504cfb269969","load_profile":"HEALTHY_LOW",
"profile_name":"kind-local","regime":"small_sparse","seed":0,"world_schema_version":"v1"}`

// TestEpisodeTrafficMatchesExecutorRecords pins episodeTraffic to the QualificationTrafficDecision the executor recorded
// in the materialized world of two real episodes:
//   - ep-5e0001665e5e5e5e5e5e (seed 4842510065820908390): SafePeakMilliRPS 1473, EffectiveMilliRPS 1000 (VALID);
//   - ep-5e00006a5e5e5e5e5e5e (seed 8112980168676394069, f01.1): SafePeakMilliRPS 4105, EffectiveMilliRPS 4000; the
//     guard measured 4.08 rps at the front door against its 3.0 rps ceiling and aborted the episode, while the planner
//     had judged the world's 1.026 rps load profile instead.
func TestEpisodeTrafficMatchesExecutorRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "world.json")
	if err := os.WriteFile(path, []byte(liveBlock), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"-world", path, "-seed", "4842510065820908390", "-seed", "8112980168676394069"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	want := map[int64][3]int64{ // seed -> planned rps, safe peak milli-rps, effective milli-rps
		4842510065820908390: {10, 1473, 1000},
		8112980168676394069: {10, 4105, 4000},
	}
	dec := json.NewDecoder(&out)
	seen := 0
	for dec.More() {
		var rec struct {
			Seed           int64 `json:"seed"`
			EpisodeTraffic struct {
				PlannedRPS        int64  `json:"planned_rps"`
				SafePeakMilliRPS  int64  `json:"safe_peak_milli_rps"`
				EffectiveMilliRPS int64  `json:"effective_milli_rps"`
				Error             string `json:"error"`
			} `json:"episode_traffic"`
			LoadProfile struct {
				TargetMilliRPS int64 `json:"target_milli_rps"`
			} `json:"load_profile"`
		}
		if err := dec.Decode(&rec); err != nil {
			t.Fatal(err)
		}
		w, ok := want[rec.Seed]
		if !ok {
			t.Fatalf("unexpected seed %d", rec.Seed)
		}
		et := rec.EpisodeTraffic
		if et.Error != "" || et.PlannedRPS != w[0] || et.SafePeakMilliRPS != w[1] || et.EffectiveMilliRPS != w[2] {
			t.Errorf("seed %d: episode traffic %+v, want planned %d safe peak %d effective %d", rec.Seed, et, w[0], w[1], w[2])
		}
		if rec.Seed == 8112980168676394069 && rec.LoadProfile.TargetMilliRPS >= et.EffectiveMilliRPS {
			t.Errorf("f01.1 must show the divergence: load profile %d milli-rps vs executed %d", rec.LoadProfile.TargetMilliRPS, et.EffectiveMilliRPS)
		}
		seen++
	}
	if seen != 2 {
		t.Fatalf("got %d records", seen)
	}
}
