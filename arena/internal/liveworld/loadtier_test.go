package liveworld

import (
	"encoding/json"
	"flag"
	"sort"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Offline analysis of the PDL-MINIO load tier. Each world is generated
// exactly as the recorded target-facts tool generates it (generator aeb3767a,
// v4, HEALTHY_NORMAL, trace sink), and the REAL episode traffic policy is
// asked for the load tier (episodeharness.LoadTraffic: steady 20 rps). The
// policy, the capacity model and the admission criteria are unchanged; this
// only reads them.

const def012Generator = "aeb3767a36688a79bb954c846569feca94719fe9"

type def012World struct {
	Regime string
	Seed   int64
	Bundle string
}

var def012Worlds = []def012World{
	{"small_sparse", 91000001, "464a0cf7e6e73d270e382ecf239f776102be5fc375b6f1e501ad8af546f050f5"},
	{"small_dense", 482302501, "ec49f4f1f3714dbf0a1d54770eabe7086b10c18ec108fd70a2ec286c1bab5e94"},
	{"medium_mixed", 1025543874, "aa18d329ef43127ffc62631574ceb7ce61f0d2092b3d3d21bf888f63bbaff650"},
}

type def012Fact struct {
	Regime, Bundle         string
	AsyncProvider          string
	MinIO                  []string
	MinIOServiceRPSAt20    map[string]float64
	LimitingCause          string
	LimitingQueue          string
	LimitingConsumer       string
	ArrivalMultiplicity    float64
	ServiceMs              float64
	Util                   float64
	SafePeakMilliRPS       int64
	AsyncRawSafePeakRPS    int
	SyncRawSafePeakRPS     float64
	TraceRetainableMilli   int64
	HTTPPerEntry           float64
	EffectiveAt20          int
	PredictedInternalAt20  float64
	PredictedInternalAtEff float64
	Queues                 []worldgen.QueueCapacity
}

func def012Facts(t *testing.T, w def012World) def012Fact {
	t.Helper()
	f, err := def012FactsErr(w)
	if err != nil {
		t.Fatalf("%s/%d: %v", w.Regime, w.Seed, err)
	}

	return f
}

func def012FactsErr(w def012World) (def012Fact, error) {
	b, err := worldgen.Generate(worldgen.GenerationInput{Seed: w.Seed, Regime: w.Regime, GeneratorSHA: def012Generator, WorldSchemaVersion: "v1",
		GenerationConfigVersion: "v4", LoadProfile: worldgen.HealthyLoadProfile("HEALTHY_NORMAL"), TraceSink: true})
	if err != nil {
		return def012Fact{}, err
	}
	world := b.World
	capacity, err := worldgen.EvaluateWorldExecutionCapacity(world)
	if err != nil {
		return def012Fact{}, err
	}
	f := def012Fact{Regime: w.Regime, Bundle: b.WorldBundleSHA256, Util: world.Traffic.BaselineUtilizationTarget,
		LimitingCause: capacity.LimitingCause, LimitingQueue: capacity.Async.LimitingQueue, LimitingConsumer: capacity.Async.LimitingService,
		ArrivalMultiplicity: capacity.Async.ArrivalMultiplicity, SafePeakMilliRPS: capacity.SafePeakMilliRPS,
		AsyncRawSafePeakRPS: capacity.Async.RawSafePeakRPS, SyncRawSafePeakRPS: capacity.SyncRawSafePeakRPS,
		TraceRetainableMilli: capacity.TraceRetainableMilliRPS, Queues: capacity.Async.Queues}
	if world.AsyncTransport != nil {
		f.AsyncProvider = world.AsyncTransport.Provider
	}
	for _, q := range capacity.Async.Queues {
		if q.Queue == f.LimitingQueue {
			f.ServiceMs = q.ServiceMs
		}
	}
	f.MinIOServiceRPSAt20 = map[string]float64{}
	for _, d := range world.Datastores {
		if d.Kind == "minio" {
			f.MinIO = append(f.MinIO, d.Name+":"+joinNames(d.Services))
			for _, svc := range d.Services {
				f.MinIOServiceRPSAt20[svc] = 20 * capacity.Amplification.ExecutionMultiplicity[svc]
			}
		}
	}
	for _, m := range capacity.Amplification.HTTPMultiplicity {
		f.HTTPPerEntry += m
	}
	dec, err := deriveQualificationTrafficDecision(episodeTrafficWorld(world, 20))
	if err != nil {
		return def012Fact{}, err
	}
	f.EffectiveAt20 = dec.EffectiveRPS
	f.PredictedInternalAt20 = 20 * f.HTTPPerEntry
	f.PredictedInternalAtEff = float64(dec.EffectiveRPS) * f.HTTPPerEntry

	return f, nil
}

func joinNames(s []string) string {
	c := append([]string(nil), s...)
	sort.Strings(c)
	out := ""
	for i, v := range c {
		if i > 0 {
			out += ","
		}
		out += v
	}

	return out
}

// TestDEF012LoadTierBottleneckAndCandidateWorlds pins the exact bottleneck
// of the campaign world and reports whether any existing supported world
// realizes the PDL-MINIO load tier under the unchanged policy.
func TestDEF012LoadTierBottleneckAndCandidateWorlds(t *testing.T) {
	for _, w := range def012Worlds {
		f := def012Facts(t, w)
		raw, _ := json.Marshal(f)
		t.Logf("DEF012-FACT %s", raw)
		if f.Bundle != w.Bundle {
			t.Fatalf("%s regenerated %s, want sealed %s", w.Regime, f.Bundle, w.Bundle)
		}
		// None of the supported recorded worlds admits the load tier under
		// the unchanged policy and ceilings.
		if def012Admissible(f) {
			t.Fatalf("%s unexpectedly admits PDL-MINIO: %s", w.Regime, raw)
		}
	}

	// The campaign world's exact bottleneck (H0: planned 10, effective 1,
	// limited_by=queue-004): RabbitMQ queue-004, serialized consumer svc-006,
	// 3.5 records per entry request at a 93 ms worst healthy record budget
	// against the regime's 0.35 utilization target: 1000*0.35/(3.5*93) =
	// 1.075 rps. Independently of it, the sync admission bound (19.35 rps),
	// the trace-retention bound (10.143 rps since the trace sink holds the
	// 17 min capture window; 13.217 rps for the 12 min one) and the 300 rps internal guard
	// (34.1 HTTP executions per entry request => 8.8 rps) each sit below the
	// 20 rps tier.
	f := def012Facts(t, def012Worlds[0])
	if f.LimitingQueue != "queue-004" || f.LimitingConsumer != "svc-006" || f.ArrivalMultiplicity != 3.5 || f.ServiceMs != 93 ||
		f.Util != 0.35 || f.SafePeakMilliRPS != 1075 || f.EffectiveAt20 != 1 || f.TraceRetainableMilli != 10143 || f.HTTPPerEntry*20 <= 300 {
		t.Fatalf("campaign-world bottleneck moved: %+v", f)
	}
}

// TestDEF012CandidateWorldsAdmitTheTierUnchanged pins the generator-
// producible small_sparse worlds found by the bounded scan (seeds 1..300)
// that satisfy the unchanged tier, policy and ceilings. They are NOT yet
// selected or sealed worlds: using one is an operator decision. Since the
// trace sink holds the 17 min capture window, small_sparse/263 no longer
// qualifies (its trace-retention bound fell to 18.7 rps, below the 20 rps
// tier); the other two keep the tier with re-pinned bundles.
func TestDEF012CandidateWorldsAdmitTheTierUnchanged(t *testing.T) {
	for _, w := range []def012World{
		{"small_sparse", 118, "6e822b27deee971fdd2e2cdeee8b4694b245ce2d802ed3e647279832261a1ae0"},
		{"small_sparse", 284, "56ad31d465805dcc568b71e70cb78025ef4d7d239a137eb3167b8f0cccec36f5"},
	} {
		f := def012Facts(t, w)
		raw, _ := json.Marshal(f)
		t.Logf("DEF012-CANDIDATE %s", raw)
		if f.Bundle != w.Bundle || !def012Admissible(f) {
			t.Fatalf("%s/%d: %s", w.Regime, w.Seed, raw)
		}
	}
}

var def012Scan = flag.Int("def012-scan", 0, "DEF-012: scan this many seeds per regime (off by default)")

// def012Admissible is the unchanged load-tier condition plus the unchanged
// safety ceilings, read off the capacity model: the world can carry MinIO
// latency evidence, its own policy grants the full 20 rps tier, and the
// predicted internal HTTP rate at that tier is inside the 300 rps guard.
func def012Admissible(f def012Fact) bool {
	exercised := false
	for _, rps := range f.MinIOServiceRPSAt20 {
		exercised = exercised || rps >= 1
	}

	return exercised && f.EffectiveAt20 >= 20 && f.SafePeakMilliRPS >= 20000 && f.PredictedInternalAt20 <= 300
}

// TestDEF012BoundedSeedScan is an opt-in offline search (go test -run
// DEF012BoundedSeedScan ./internal/liveworld -args -def012-scan=N): it
// reports, per regime, how many of seeds 1..N would admit PDL-MINIO under
// the unchanged policy and ceilings, and the best bound reached.
func TestDEF012BoundedSeedScan(t *testing.T) {
	if *def012Scan <= 0 {
		t.Skip("opt-in scan")
	}
	for _, regime := range []string{"small_sparse", "small_dense"} {
		admissible, minio, unexecutable := 0, 0, 0
		var bestPeak int64
		bestHTTP := 1e9
		for seed := int64(1); seed <= int64(*def012Scan); seed++ {
			f, err := def012FactsErr(def012World{Regime: regime, Seed: seed})
			if err != nil {
				unexecutable++

				continue
			}
			if len(f.MinIO) > 0 {
				minio++
			}
			if f.SafePeakMilliRPS > bestPeak {
				bestPeak = f.SafePeakMilliRPS
			}
			if f.HTTPPerEntry < bestHTTP {
				bestHTTP = f.HTTPPerEntry
			}
			if def012Admissible(f) {
				admissible++
				t.Logf("DEF012-ADMISSIBLE %s/%d %s", regime, seed, f.Bundle)
			}
		}
		t.Logf("DEF012-SCAN regime=%s seeds=1..%d unexecutable=%d minio=%d admissible=%d best_safe_peak_milli=%d min_http_per_entry=%.2f",
			regime, *def012Scan, unexecutable, minio, admissible, bestPeak, bestHTTP)
	}
}
