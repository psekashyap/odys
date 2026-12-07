package worldgen

// DEF-032 (Day 8, DIAGNOSTIC/UNQUALIFIED): test-only, offline world trace-cost model for the
// span-budget refusal tool day8eng/def032/span_budget_v1.py. It changes no production code.
//
// It generates each world exactly as the sealed d8lv2-world-scan did (candidate generator aeb3767a,
// generation config v4, HEALTHY_NORMAL, trace sink on), pins every world bundle, pins the trace
// contract of the two worlds whose admission output is sealed, and, when -def032.out is
// given, writes the per-world model (safe peak, cold/expected spans and HTTP executions per entry
// request, trace contract) as JSON for the Python tool.

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
)

// def032Out: go test ./internal/worldgen -run TestDEF032WorldTraceModel -args -def032.out=<path>
var def032Out = flag.String("def032.out", "", "DEF-032: write the world trace model JSON here")

// def032Scan: optional bounded seed scan REGIME:FROM:TO[,REGIME:FROM:TO] recorded under "scan" (no pins).
var def032Scan = flag.String("def032.scan", "", "DEF-032: REGIME:FROM:TO seed ranges to scan")

const def032Generator = "aeb3767a36688a79bb954c846569feca94719fe9"

type def032World struct {
	Regime string
	Seed   int64
	Bundle string
	// Sealed admission values (0 when no admission was run for the world).
	SafePeakMilliRPS   int64
	TraceRequiredSpans int
}

var def032Worlds = []def032World{
	{"small_sparse", 91000001, "464a0cf7e6e73d270e382ecf239f776102be5fc375b6f1e501ad8af546f050f5", 1075, 219280},
	{"small_dense", 482302501, "ec49f4f1f3714dbf0a1d54770eabe7086b10c18ec108fd70a2ec286c1bab5e94", 2208, 995132},
	{"medium_mixed", 1025543874, "aa18d329ef43127ffc62631574ceb7ce61f0d2092b3d3d21bf888f63bbaff650", 0, 0},
	{"small_dense", 670547661, "51d8750a6140d0d60be9d39c9781a888f8ca8ed3439e69397ee70287663bef36", 0, 0},
	{"small_dense", 91000035, "753a102cb18290d06abd67d653e57a68778573fbc070b2917ee36a44c2085025", 1845, 687240},
	{"medium_mixed", 91000033, "b2f892fe87295acf81b881a0f497faccd538ffb801864962bba42ab9946d3a12", 1385, 666644},
}

func def032Sum(m map[string]float64) float64 {
	t := 0.0
	for _, v := range m {
		t += v
	}

	return t
}

func TestDEF032WorldTraceModel(t *testing.T) {
	out := map[string]any{}
	for _, want := range def032Worlds {
		key := want.Regime + "/" + itoa64(want.Seed)
		b, err := Generate(GenerationInput{Seed: want.Seed, Regime: want.Regime, GeneratorSHA: def032Generator,
			WorldSchemaVersion: "v1", GenerationConfigVersion: "v4",
			LoadProfile: HealthyLoadProfile("HEALTHY_NORMAL"), TraceSink: true})
		if err != nil {
			t.Fatalf("%s: generate: %v", key, err)
		}
		if b.WorldBundleSHA256 != want.Bundle {
			t.Fatalf("%s: bundle %s, want %s", key, b.WorldBundleSHA256, want.Bundle)
		}
		w := b.World
		capy, err := CheckLoadProfileCapacity(w)
		if err != nil {
			t.Fatalf("%s: capacity: %v", key, err)
		}
		tc, err := TraceSinkContractForWorld(w)
		if err != nil {
			t.Fatalf("%s: trace contract: %v", key, err)
		}
		if want.SafePeakMilliRPS != 0 && (capy.SafePeakMilliRPS != want.SafePeakMilliRPS ||
			tc.Evidence.RequiredSpans() != want.TraceRequiredSpans) {
			t.Fatalf("%s: peak %d required %d, want sealed %d %d", key, capy.SafePeakMilliRPS,
				tc.Evidence.RequiredSpans(), want.SafePeakMilliRPS, want.TraceRequiredSpans)
		}
		entries, err := worldTrafficEntries(w)
		if err != nil {
			t.Fatalf("%s: entries: %v", key, err)
		}
		overhead := RuntimeOverheadForProvider(asyncProviderOf(w))
		cold, _, err := evaluateRequestAmplification(runtimeConfigsForWorld(w), entries, overhead, true)
		if err != nil {
			t.Fatalf("%s: cold amplification: %v", key, err)
		}
		exp, _, err := evaluateRequestAmplification(runtimeConfigsForWorld(w), entries, overhead, false)
		if err != nil {
			t.Fatalf("%s: expected amplification: %v", key, err)
		}
		out[key] = map[string]any{
			"bundle": b.WorldBundleSHA256, "services": len(w.Services), "async_provider": asyncProviderOf(w),
			"safe_peak_milli_rps":                capy.SafePeakMilliRPS,
			"cold_spans_per_entry_request":       tc.Rate.SpansPerRequest,
			"expected_spans_per_entry_request":   tc.Rate.ExpectedSpansPerRequest,
			"trace_spans_per_s":                  tc.Rate.SpansPerSecond,
			"trace_required_spans":               tc.Evidence.RequiredSpans(),
			"trace_max_spans":                    tc.Retention.MaxSpans,
			"cold_http_per_entry_request":        def032Sum(cold.HTTPMultiplicity),
			"expected_http_per_entry_request":    def032Sum(exp.HTTPMultiplicity),
			"cold_executions_per_entry_request":  def032Sum(cold.ExecutionMultiplicity),
			"expected_queue_records_per_request": def032Sum(exp.QueueMultiplicity),
		}
	}
	scan := map[string]any{}
	if *def032Scan != "" {
		for _, spec := range strings.Split(*def032Scan, ",") {
			var regime string
			var from, to int64
			if _, err := fmt.Sscanf(strings.ReplaceAll(spec, ":", " "), "%s %d %d", &regime, &from, &to); err != nil || to < from || to-from > 200 {
				t.Fatalf("bad -def032.scan %q", spec)
			}
			for seed := from; seed <= to; seed++ {
				key := regime + "/" + itoa64(seed)
				rec, err := def032Model(seed, regime)
				if err != nil {
					scan[key] = map[string]any{"error": err.Error()}
					continue
				}
				scan[key] = rec
			}
		}
	}
	if path := *def032Out; path != "" {
		doc := map[string]any{"scan": scan, "schema": "day8-eng.def032.world-trace.v1", "classification": "DIAGNOSTIC/UNQUALIFIED",
			"generator_sha": def032Generator, "generation_config_version": "v4", "load_profile": "HEALTHY_NORMAL",
			"source": "arena/internal/worldgen/world_trace_test.go", "worlds": out}
		data, err := json.MarshalIndent(doc, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// def032Model is the unpinned model of one world (scan use).
func def032Model(seed int64, regime string) (map[string]any, error) {
	b, err := Generate(GenerationInput{Seed: seed, Regime: regime, GeneratorSHA: def032Generator,
		WorldSchemaVersion: "v1", GenerationConfigVersion: "v4",
		LoadProfile: HealthyLoadProfile("HEALTHY_NORMAL"), TraceSink: true})
	if err != nil {
		return nil, err
	}
	w := b.World
	capy, err := CheckLoadProfileCapacity(w)
	if err != nil {
		return nil, err
	}
	tc, err := TraceSinkContractForWorld(w)
	if err != nil {
		return nil, err
	}
	entries, err := worldTrafficEntries(w)
	if err != nil {
		return nil, err
	}
	exp, _, err := evaluateRequestAmplification(runtimeConfigsForWorld(w), entries,
		RuntimeOverheadForProvider(asyncProviderOf(w)), false)
	if err != nil {
		return nil, err
	}

	return map[string]any{"bundle": b.WorldBundleSHA256, "services": len(w.Services), "async_provider": asyncProviderOf(w),
		"safe_peak_milli_rps": capy.SafePeakMilliRPS, "cold_spans_per_entry_request": tc.Rate.SpansPerRequest,
		"expected_spans_per_entry_request": tc.Rate.ExpectedSpansPerRequest,
		"trace_spans_per_s":                tc.Rate.SpansPerSecond, "trace_required_spans": tc.Evidence.RequiredSpans(),
		"trace_max_spans": tc.Retention.MaxSpans, "expected_http_per_entry_request": def032Sum(exp.HTTPMultiplicity)}, nil
}

func itoa64(v int64) string {
	data, _ := json.Marshal(v)

	return string(data)
}
