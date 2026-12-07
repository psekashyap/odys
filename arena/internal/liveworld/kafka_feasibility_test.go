package liveworld

// DEF-025 (Day 8 cycle 2, DIAGNOSTIC/UNQUALIFIED): test-only, offline. It changes no production code and calls
// only the unchanged deploy-plan functions a real `arena-ctl deploy` runs before any manifest is applied:
//   buildAsyncExpectation -> deriveQualificationTrafficDecision (Gate-A load profile, or the episode's steady plan
//   via episodeTrafficWorld) -> attachQueueNoiseModels -> checkKafkaTrafficQualificationFeasible.
// For every listed world it reports whether the post-activation traffic qualification of its deploy is feasible,
// each queue's modelled arrival rate, and the planned Kafka CLI work (the deploy-time traffic duration input that
// span_budget's PRE term needs for a Kafka world; RabbitMQ worlds report their queue count for the per-queue model).
//
//   go test ./internal/liveworld -run TestDEF025KafkaDeployFeasibility -args \
//       -def025.gen=<40-hex> -def025.worlds=REGIME/SEED,... [-def025.out=<path>]

import (
	"encoding/json"
	"flag"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

var (
	def025LWGen    = flag.String("def025.gen", "aeb3767a36688a79bb954c846569feca94719fe9", "DEF-025: generator SHA")
	def025LWWorlds = flag.String("def025.worlds", "", "DEF-025: REGIME/SEED,...")
	def025LWOut    = flag.String("def025.out", "", "DEF-025: output JSON path")
)

// def025EpisodePlanRPS is the episode plan's NORMAL base rate (scenario traffic {"kind":"NORMAL","base_rps":10}).
const def025EpisodePlanRPS = 10

func def025Path(world worldgen.WorldSpec, decision qualificationTrafficDecision, derr error) map[string]any {
	if derr != nil {
		return map[string]any{"decision_error": derr.Error()}
	}
	exps := make([]asyncExpectation, 0, len(world.Queues))
	for _, q := range world.Queues {
		e, err := buildAsyncExpectation(world, q)
		if err != nil {
			return map[string]any{"expectation_error": err.Error()}
		}
		exps = append(exps, e)
	}
	if err := attachQueueNoiseModels(world, decision, exps); err != nil {
		return map[string]any{"noise_error": err.Error()}
	}
	brokers := map[string]bool{}
	queues := []map[string]any{}
	slowest := math.Inf(1)
	for _, e := range exps {
		if e.Provider == "kafka" {
			brokers[e.BackingResource] = true
		}
		r := e.Noise.ArrivalPerSecond
		if r < slowest {
			slowest = r
		}
		queues = append(queues, map[string]any{"queue": e.Queue, "producer": e.Producer, "consumer": e.Consumer,
			"provider": e.Provider, "backing_resource": e.BackingResource, "arrival_records_per_s": r,
			"burst_records": e.Noise.BurstRecords, "consumer_concurrency": e.Noise.ConsumerConcurrency,
			"records_in_progress_window": r * kafkaTrafficProgressWindow.Seconds()})
	}
	out := map[string]any{
		"effective_milli_rps": decision.EffectiveMilliRPS, "effective_burst_multiplier": decision.EffectiveBurstMultiplier,
		"safe_peak_milli_rps": decision.SafePeakMilliRPS, "limiting_cause": decision.LimitingCause, "queues": queues,
	}
	if len(brokers) > 0 {
		cmds := kafkaTrafficQualificationCommands(len(brokers), defaultTrafficQualificationSampleCount)
		fixed := float64(cmds)*kafkaCLIExecCostEstimate.Seconds() +
			float64(defaultTrafficQualificationSampleCount-1)*defaultTrafficQualificationPollInterval.Seconds()
		out["kafka"] = map[string]any{
			"brokers": len(brokers), "planned_cli_executions": cmds, "planned_fixed_s": fixed,
			"progress_window_max_s":             kafkaTrafficProgressWindow.Seconds(),
			"planned_worst_case_s":              fixed + kafkaTrafficProgressWindow.Seconds(),
			"budget_s":                          kafkaTrafficQualificationBudget.Seconds(),
			"slowest_queue_records_per_s":       slowest,
			"slowest_queue_mean_first_record_s": 1 / slowest,
			"slowest_queue_p99_first_record_s":  -math.Log(0.01) / slowest,
			"needed_records_in_window":          kafkaProgressModelMargin * kafkaMinExpectedProgressRecords,
		}
		if err := checkKafkaTrafficQualificationFeasible(exps, defaultTrafficQualificationSampleCount,
			defaultTrafficQualificationPollInterval); err != nil {
			out["kafka_qualification_feasible"] = false
			out["kafka_qualification_refusal"] = err.Error()
		} else {
			out["kafka_qualification_feasible"] = true
		}
	}

	return out
}

func TestDEF025KafkaDeployFeasibility(t *testing.T) {
	worlds := *def025LWWorlds
	pinned := worlds == ""
	if pinned {
		// Default run: the DEF-025 Kafka world selected under the candidate generator aeb3767a.
		if *def025LWGen != "aeb3767a36688a79bb954c846569feca94719fe9" {
			t.Skip("the pinned default world is an aeb3767a world; pass -def025.worlds for another generator SHA")
		}
		worlds = "small_sparse/91000128"
	}
	out := map[string]any{}
	for _, spec := range strings.Split(worlds, ",") {
		parts := strings.SplitN(spec, "/", 2)
		seed, err := strconv.ParseInt(parts[len(parts)-1], 10, 64)
		if len(parts) != 2 || err != nil {
			t.Fatalf("bad -def025.worlds %q", spec)
		}
		b, err := worldgen.Generate(worldgen.GenerationInput{Seed: seed, Regime: parts[0], GeneratorSHA: *def025LWGen,
			WorldSchemaVersion: "v1", GenerationConfigVersion: "v4",
			LoadProfile: worldgen.HealthyLoadProfile("HEALTHY_NORMAL"), TraceSink: true})
		if err != nil {
			out[spec] = map[string]any{"error": err.Error()}

			continue
		}
		w := b.World
		provider := ""
		if w.AsyncTransport != nil {
			provider = w.AsyncTransport.Provider
		}
		topo, terr := episodeAsyncTopology(w)
		gateDecision, gerr := deriveQualificationTrafficDecision(w)
		epDecision, eerr := deriveQualificationTrafficDecision(episodeTrafficWorld(w, def025EpisodePlanRPS))
		rec := map[string]any{"bundle": b.WorldBundleSHA256, "async_provider": provider, "queues": len(w.Queues),
			"episode_async_topology":     topo,
			"gate_a_load_profile_deploy": def025Path(w, gateDecision, gerr),
			"episode_steady_plan_deploy": def025Path(w, epDecision, eerr)}
		if terr != nil {
			rec["episode_async_topology_error"] = terr.Error()
		}
		out[spec] = rec
		if pinned {
			g, e := rec["gate_a_load_profile_deploy"].(map[string]any), rec["episode_steady_plan_deploy"].(map[string]any)
			if b.WorldBundleSHA256 != "af663ff7fe82fdcb8a7797ee870e83f281bbde73ff51d11e9a277c9bf09bae0e" || provider != "kafka" ||
				g["kafka_qualification_feasible"] != true || e["kafka_qualification_feasible"] != true {
				t.Fatalf("pinned Kafka world %s: bundle %s provider %q gate %v episode %v", spec, b.WorldBundleSHA256, provider,
					g["kafka_qualification_feasible"], e["kafka_qualification_feasible"])
			}
		}
	}
	if *def025LWOut != "" {
		data, err := json.MarshalIndent(map[string]any{"schema": "day8-eng.def025.kafka-deploy-feasibility.v1",
			"classification": "DIAGNOSTIC/UNQUALIFIED", "generator_sha": *def025LWGen,
			"source":           "arena/internal/liveworld/kafka_feasibility_test.go",
			"episode_plan_rps": def025EpisodePlanRPS, "worlds": out}, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(*def025LWOut, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
