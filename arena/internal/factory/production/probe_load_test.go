package production

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// DEF-028: the Gate-A probe load model over the exact worlds the Day 8
// Gate-A stages deploy (candidate generator aeb3767a, HEALTHY_NORMAL, trace
// sink), regenerated offline and pinned by world bundle digest.
var def028Worlds = []struct {
	regime string
	seed   int64
	bundle string
	stages []def028Stage
}{
	{"small_sparse", 91000001, "2006c08bc9f1207e2f2f8a2eb970ebc0b5805c0fa30762bbc530612f49f3df1c", []def028Stage{
		{"G1", "svc-001", "", 1500}, {"G2", "svc-017", "d0", 300}, {"G6", "svc-020", "", 300}, {"G7", "svc-006", "pg", 0}}},
	{"small_dense", 482302501, "a4936f930baff719a5f5349b37347f7a58e73eb42eedb5ed3f9f1b41d5a3fec1", []def028Stage{
		{"BSD-G1", "svc-018", "", 300}, {"BSD-G2", "svc-007", "d0", 300}}},
	{"medium_mixed", 1025543874, "78e9232ae864dc3f2f900b649ddffce93ba955c565c31521d3e29feaaa1d6ea4", []def028Stage{
		{"BMM-G1", "svc-041", "", 300}, {"BMM-G2", "svc-041", "d0", 300}}},
}

// def028Stage: a Gate-A stage's target. slot "" is F-SERVICE-LATENCY,
// "d0" F-REDIS-LATENCY on that slot, "pg" the PostgreSQL contender (no HTTP
// probe); latencyMs the configured fault parameter.
type def028Stage struct {
	stage, target, slot string
	latencyMs           float64
}

const def028Generator = "aeb3767a36688a79bb954c846569feca94719fe9"

func TestDEF028GateAProbeAmplification(t *testing.T) {
	s, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		Regime string `json:"regime"`
		Seed   int64  `json:"seed"`
		Bundle string `json:"world_bundle_sha256"`
		Stage  string `json:"stage"`
		Slot   string `json:"slot"`
		// FaultExtraMs is the fault's added time per target execution;
		// TimeoutExposure the calls it pushes past their caller timeout.
		FaultExtraMs    float64                     `json:"fault_extra_ms_per_execution"`
		RedisOps        int                         `json:"redis_ops_per_execution,omitempty"`
		TimeoutExposure []worldgen.FaultTimeoutCall `json:"fault_timeout_exposure"`
		// RetryExtraUpperRPS bounds the extra internal HTTP rate one retry
		// (retries.count 1) of every exposed world-traffic call adds: call
		// rate times the callee's cold-cache subtree.
		RetryExtraUpperRPS float64 `json:"retry_extra_upper_rps"`
		// RetryAttemptUpperRPS: the retry attempts themselves (guard 30/s).
		RetryAttemptUpperRPS float64 `json:"retry_attempt_upper_rps"`
		worldgen.ProbeAmplification
	}
	var rows []row
	for _, w := range def028Worlds {
		b, err := worldgen.Generate(GenerationInput(s.Authority, Runtime{GeneratorSHA: def028Generator}, w.regime, w.seed, "HEALTHY_NORMAL"))
		if err != nil {
			t.Fatalf("%s/%d: %v", w.regime, w.seed, err)
		}
		if b.WorldBundleSHA256 != w.bundle {
			t.Fatalf("%s/%d: regenerated bundle %s, want %s", w.regime, w.seed, b.WorldBundleSHA256, w.bundle)
		}
		slots, err := ServiceSlots(b)
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range w.stages {
			a, err := worldgen.EvaluateGateAProbeAmplification(b.World, st.target)
			if err != nil {
				t.Fatalf("%s %s: %v", w.regime, st.target, err)
			}
			if a.PerProbeCold < a.PerProbeExpected || a.PerProbeExpected < 1 || a.UpperBoundRPS <= a.BackgroundUpperRPS {
				t.Fatalf("%s %s: inconsistent model %+v", w.regime, st.target, a)
			}
			r := row{Regime: w.regime, Seed: w.seed, Bundle: b.WorldBundleSHA256, Stage: st.stage, Slot: st.slot, ProbeAmplification: a}
			switch st.slot {
			case "":
				r.FaultExtraMs = st.latencyMs
			case "pg":
			default:
				ref := slots[st.target].Datastores[st.slot]
				if ref == "" {
					t.Fatalf("%s %s: no datastore on slot %s", st.stage, st.target, st.slot)
				}
				if r.RedisOps, err = worldgen.RedisOpsPerExecution(b.World, st.target, ref); err != nil || r.RedisOps < 1 {
					t.Fatalf("%s: redis ops %d %v", st.stage, r.RedisOps, err)
				}
				r.FaultExtraMs = st.latencyMs * float64(r.RedisOps)
			}
			if r.FaultExtraMs > 0 {
				if r.TimeoutExposure, err = worldgen.GateAFaultTimeoutExposure(b.World, st.target, r.FaultExtraMs); err != nil {
					t.Fatal(err)
				}
			}
			if len(r.TimeoutExposure) > 0 {
				amp, err := worldgen.EvaluateWorldRequestAmplification(b.World)
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range r.TimeoutExposure {
					sub, err := worldgen.EvaluateGateAProbeAmplification(b.World, c.Target)
					if err != nil {
						t.Fatal(err)
					}
					m := amp.ExecutionMultiplicity[c.Caller]
					if c.Route {
						m = amp.HTTPMultiplicity[c.Caller]
					}
					r.RetryExtraUpperRPS += float64(a.EntryPeakMilliRPS) / 1000 * m * sub.PerProbeCold
					r.RetryAttemptUpperRPS += float64(a.EntryPeakMilliRPS) / 1000 * m
				}
			}
			// The model must explain the sealed outcomes: 1500 ms on svc-001
			// exceeds its 1000 ms callers even in the expected case (G1's
			// fault-induced surge, retries and 502s), while G6 (300 ms on
			// svc-020, zero retries) leaves every call in time.
			expectedExceeds := false
			for _, c := range r.TimeoutExposure {
				expectedExceeds = expectedExceeds || c.ExpectedExceeds
			}
			if st.stage == "G1" && !expectedExceeds || st.stage == "G6" && len(r.TimeoutExposure) > 0 {
				t.Errorf("%s: timeout exposure %v", st.stage, r.TimeoutExposure)
			}
			rows = append(rows, r)
		}
	}
	raw, _ := json.Marshal(rows)
	if out := os.Getenv("DEF028_MODEL_OUT"); out != "" {
		if err := os.WriteFile(out, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Println("DEF028_MODEL", string(raw))
}
