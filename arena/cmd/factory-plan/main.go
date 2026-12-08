// Command factory-plan is the read-only world planner of the ODYS Factory one-command workflow.
//
//	factory-plan -world BLOCK.json -episode-prefix ID -seed S [-seed S ...]
//
// For each seed it generates the world exactly as arena-gate factory-run does
// (live.EpisodeWorld.GenerationInput -> worldgen.Generate) and reports, from the
// unchanged production packages only:
//   - the executor's cluster-free deploy admission (liveworld StaticAdmission:
//     requested CPU/memory/pods, materialized bundle, deploy plan);
//   - the world composition (services, datastores, queues, async provider);
//   - the healthy load profile (eligibility, front-door target rate, safe peak);
//   - the episode traffic the executor will actually drive for a steady-plan
//     scenario (E2): the plan rate clamped to the world's execution capacity,
//     exactly as liveworld's episode traffic policy does (episodeTraffic);
//   - the load-profile plan the executor drives for a compound overlay (E3,
//     E3/v10, E4/v11: episodeharness.CompoundLoadTraffic, loadProfileTraffic);
//   - every static fault-target fact of the nine families
//     (production.NineFamilyTargetFacts).
//
// It writes nothing, contacts no cluster and makes no decision: the Python
// planner applies the published selection rule. One JSON object per line.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Schema is the output record schema.
const Schema = "odys.factory.v2.world-plan.v1"

type seedList []int64

func (s *seedList) String() string { return fmt.Sprint(*s) }
func (s *seedList) Set(v string) error {
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return err
	}
	*s = append(*s, n)

	return nil
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("factory-plan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		worldPath, prefix string
		seeds             seedList
	)
	fs.StringVar(&worldPath, "world", "", "episode.world block (JSON), the seed is replaced per candidate")
	fs.StringVar(&prefix, "episode-prefix", "ep-plan", "episode id used for the static deploy admission")
	fs.Var(&seeds, "seed", "candidate world seed (repeatable)")
	if err := fs.Parse(args); err != nil || worldPath == "" || len(seeds) == 0 || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "factory-plan: -world and at least one -seed are required")

		return 2
	}
	raw, err := os.ReadFile(worldPath)
	if err != nil {
		fmt.Fprintf(stderr, "factory-plan: %v\n", err)

		return 1
	}
	var base live.EpisodeWorld
	if err := json.Unmarshal(raw, &base); err != nil {
		fmt.Fprintf(stderr, "factory-plan: world block: %v\n", err)

		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	for _, seed := range seeds {
		if err := enc.Encode(plan(base, seed, prefix)); err != nil {
			return 1
		}
	}

	return 0
}

func plan(base live.EpisodeWorld, seed int64, episodeID string) map[string]any {
	w := base
	w.Seed = seed
	out := map[string]any{"schema": Schema, "seed": seed}
	b, err := worldgen.Generate(w.GenerationInput())
	if err != nil {
		out["error"] = "generate: " + err.Error()

		return out
	}
	out["world_bundle_sha256"] = b.WorldBundleSHA256
	kinds := map[string]int{}
	for _, d := range b.World.Datastores {
		kinds[d.Kind]++
	}
	async := ""
	if b.World.AsyncTransport != nil {
		async = b.World.AsyncTransport.Provider
	}
	out["composition"] = map[string]any{"services": len(b.World.Services), "datastores": kinds, "queues": len(b.World.Queues),
		"async_provider": async, "entry_services": b.World.EntryServices}
	if lp := b.World.LoadProfile; lp != nil {
		out["load_profile"] = map[string]any{"profile": lp.Profile, "eligibility": lp.Eligibility, "ineligible_reason": lp.IneligibleReason,
			"target_milli_rps": lp.TargetMilliRPS, "safe_peak_milli_rps": lp.SafePeakMilliRPS,
			// the deploy's qualification traffic decision for a load-profile episode is the profile's target and burst
			// (liveworld applyLoadProfileTrafficPolicyToManifest); the planner predicts the queue qualification with them
			"shape": lp.Shape, "burst_multiplier": lp.BurstMultiplier}
	}
	out["episode_traffic"] = episodeTraffic(b.World, int(episodeharness.Traffic.BaseRPS))
	out["load_profile_traffic"] = loadProfileTraffic(b.World)
	out["amplification"] = amplification(b)
	sa, err := w.LoadProfileSpec(episodeID).StaticAdmission()
	if err != nil {
		out["static_admission_error"] = err.Error()
	} else {
		out["static_admission"] = sa
	}
	facts, err := production.NineFamilyTargetFacts(b)
	if err != nil {
		out["facts_error"] = err.Error()
	} else {
		out["target_facts"] = facts
	}

	return out
}

// episodeTraffic is the front-door rate the executor drives when an episode
// plan imposes a steady rate on the world (arena-gate episodeSpec ->
// EpisodeWorld.Spec(id, plannedRPS)): liveworld replaces the world's own
// traffic with a steady arrival process at the planned rate
// (episodeTrafficWorld), evaluates the world's execution capacity and clamps
// the rate to SafePeakRPS, never below 1; a world whose raw safe peak is below
// 1 rps is refused at deploy. This mirrors that unexported policy line for
// line from the exported worldgen capacity model; the regression test pins it
// to the executor's recorded QualificationTrafficDecision of real episodes.
func episodeTraffic(world worldgen.WorldSpec, plannedRPS int) map[string]any {
	world.Traffic.Profile = liveworld.EpisodeTrafficSteadyProfile
	world.Traffic.RequestsPerSecond = plannedRPS
	world.Traffic.RequestsPerSecondMilli = 0
	world.Traffic.BurstPeakRequestsPerSecondMilli = 0
	world.Traffic.BurstMultiplier = 1
	out := map[string]any{"planned_rps": plannedRPS}
	c, err := worldgen.EvaluateWorldExecutionCapacity(world)
	if err != nil {
		out["error"] = "execution capacity: " + err.Error()

		return out
	}
	out["safe_peak_milli_rps"] = c.SafePeakMilliRPS
	out["raw_safe_peak_rps"] = c.RawSafePeakRPS
	out["limiting_cause"] = c.LimitingCause
	if c.RawSafePeakRPS < 1 {
		out["error"] = fmt.Sprintf("the executor refuses episode traffic below 1 rps (raw safe peak %d rps)", c.RawSafePeakRPS)

		return out
	}
	eff := plannedRPS
	if eff > c.SafePeakRPS {
		eff = c.SafePeakRPS
	}
	if eff < 1 {
		eff = 1
	}
	out["effective_milli_rps"] = int64(eff) * 1000

	return out
}

// loadProfileTraffic is the front-door plan the executor drives for a
// compound load-profile overlay (COMPOUND-LP: arena-gate factory-run E3,
// E3/v10, E4/v11): the world's own load-profile plan from
// episodeharness.CompoundLoadTraffic, the function factory-run overlays with,
// so the planner judges exactly the plan that runs. effective_milli_rps is the
// plan's highest instantaneous rate (a steady plan's rate, a burst plan's
// peak); "error" is why no overlay can run (the executor refuses the world).
func loadProfileTraffic(world worldgen.WorldSpec) map[string]any {
	out := map[string]any{"mechanism": "load_profile"}
	p, err := episodeharness.CompoundLoadTraffic(world)
	if err != nil {
		out["error"] = err.Error()

		return out
	}
	milli := func(rps float64) int64 { return int64(math.Round(rps * 1000)) }
	out["kind"] = string(p.Kind)
	out["base_milli_rps"] = milli(p.BaseRPS)
	out["peak_milli_rps"] = milli(p.PeakRPS)
	out["effective_milli_rps"] = milli(max(p.BaseRPS, p.PeakRPS))

	return out
}

// amplification is the world's request-amplification model (worldgen, the
// same model the executor's capacity policy uses), per entry request: HTTP
// executions of every service, the runtime call graph and queue links (for
// compound independence and caller timeouts), records appended to every queue, each queue's
// consumer and serialized per-record service time, and every service's
// local slot -> queue binding (production.ServiceSlots; a Kafka consumer
// slot's queue is its topic). Rates follow by multiplying with the executed
// front-door rate.
func amplification(b worldgen.Bundle) map[string]any {
	amp, err := worldgen.EvaluateWorldRequestAmplification(b.World)
	if err != nil {
		return map[string]any{"error": "request amplification: " + err.Error()}
	}
	total := 0.0
	for _, m := range amp.HTTPMultiplicity {
		total += m
	}
	queues := map[string]any{}
	for q, m := range amp.QueueMultiplicity {
		queues[q] = map[string]any{"records_per_request": m, "consumer": amp.QueueConsumer[q], "service_ms": amp.QueueServiceMs[q]}
	}
	// The runtime call graph: every sync call (and front-door route) the rendered service configs make, from the same
	// amplification model, plus every queue's producer -> consumer link. (WorldSpec.Edges omits the front-door routes,
	// which the configs realize from motifs, so it is not used.)
	calls := make([]map[string]any, 0, len(amp.Calls))
	for _, c := range amp.Calls {
		calls = append(calls, map[string]any{"caller": c.Caller, "target": c.Target, "route": c.Route, "timeout_ms": c.TimeoutMs,
			"worst_latency_ms": c.WorstLatencyMs})
	}
	links := make([]map[string]any, 0, len(b.World.Queues))
	for _, q := range b.World.Queues {
		links = append(links, map[string]any{"queue": q.Name, "producer": q.Producer, "consumer": q.Consumer})
	}
	stores := make([]map[string]any, 0, len(b.World.Datastores))
	for _, d := range b.World.Datastores {
		stores = append(stores, map[string]any{"name": d.Name, "kind": d.Kind, "services": d.Services})
	}
	// WorldSpec.Edges is what the executor's E4 relation check reads (arena-gate factoryRelationProblems): a compound's
	// "direct callee" must be an edge there as well as a runtime call. retry_count / timeout_ms / backoff_ms are the
	// effective values (after any F04 edge_policies override), which the F04 bounded-lock rule reads.
	wedges := make([]map[string]any, 0, len(b.World.Edges))
	for _, e := range b.World.Edges {
		wedges = append(wedges, map[string]any{"from": e.From, "to": e.To, "kind": e.Kind, "retry_count": e.RetryCount,
			"timeout_ms": e.TimeoutMs, "backoff_ms": e.BackoffMs})
	}
	out := map[string]any{"http_per_request": total, "http_multiplicity": amp.HTTPMultiplicity, "queues": queues, "calls": calls,
		"queue_links": links, "traffic_entries": amp.Entries, "datastores": stores, "world_edges": wedges}
	slots, err := production.ServiceSlots(b)
	if err != nil {
		out["slots_error"] = err.Error()

		return out
	}
	sq := map[string]map[string]string{}
	for svc, g := range slots {
		if len(g.Queues) > 0 {
			sq[svc] = g.Queues
		}
	}
	out["slot_queues"] = sq

	return out
}
