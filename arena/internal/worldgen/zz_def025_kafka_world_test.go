package worldgen

// DEF-025/DEF-011 (Day 8 cycle 2, DIAGNOSTIC/UNQUALIFIED): test-only, offline. It changes no production code.
//
// 1. TestDEF025GeneratorSHAInvariance generates each listed world under two generator SHAs and reports exactly
//    which serialized fields differ once the generator SHA string itself is masked. worldgen's topology (services,
//    edges, queues, datastores) comes from the one seeded PRNG, but the deterministic PROVIDER selection hashes
//    GenerationInput.selectionIdentity(), which INCLUDES GeneratorSHA (async_provider.go selectDeterministicProvider,
//    datastore_provider.go selectDatastorePhysicalProvider). Re-binding a world to a new candidate commit therefore
//    can change its async provider (kafka / rabbitmq / redis_streams) and everything derived from it. This test
//    pins the measured behaviour on the worlds Day 8 uses and writes the comparison when -def025.out is given.
// 2. TestDEF025WorldModel writes, for one generator SHA, the per-world Kafka selection model (provider, queues with
//    producer/consumer/multiplicity/consumer concurrency, safe peak, trace and HTTP cost per entry request).
//
//   go test ./internal/worldgen -run 'TestDEF025' -args -def025.gen=<40-hex> [-def025.alt=<40-hex>]
//       [-def025.scan=REGIME:FROM:TO,...] [-def025.worlds=REGIME/SEED,...] [-def025.out=<path>]

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var (
	def025Gen    = flag.String("def025.gen", def032Generator, "DEF-025: generator SHA the worlds are generated with")
	def025Alt    = flag.String("def025.alt", "", "DEF-025: second generator SHA for the invariance comparison")
	def025Scan   = flag.String("def025.scan", "", "DEF-025: REGIME:FROM:TO seed ranges to model")
	def025Worlds = flag.String("def025.worlds", "", "DEF-025: REGIME/SEED worlds to model and compare")
	def025Out    = flag.String("def025.out", "", "DEF-025: output JSON path")
)

var def025SHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// def025PinnedWorlds are the Day 8 worlds; their aeb3767a bundles are the sealed ones.
var def025PinnedWorlds = []def032World{
	{"small_sparse", 91000001, "2006c08bc9f1207e2f2f8a2eb970ebc0b5805c0fa30762bbc530612f49f3df1c", 0, 0},
	{"small_dense", 482302501, "a4936f930baff719a5f5349b37347f7a58e73eb42eedb5ed3f9f1b41d5a3fec1", 0, 0},
	{"small_dense", 91000035, "b8772b4bef55e8cce50d3b48f6aa3cda1a10c2cf46e8779fedc175f019fdac5b", 0, 0},
	{"small_dense", 670547661, "edba04f36d65ebabae1a6d47ae538127cacdafd642ead62f8caa1341085552e5", 0, 0},
}

func def025Input(regime string, seed int64, gen string) GenerationInput {
	return GenerationInput{Seed: seed, Regime: regime, GeneratorSHA: gen, WorldSchemaVersion: "v1",
		GenerationConfigVersion: "v4", LoadProfile: HealthyLoadProfile("HEALTHY_NORMAL"), TraceSink: true}
}

// def025Model is the selection model of one world (no pins).
func def025Model(regime string, seed int64, gen string) (map[string]any, error) {
	b, err := Generate(def025Input(regime, seed, gen))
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
	amp, err := EvaluateWorldRequestAmplification(w)
	if err != nil {
		return nil, err
	}
	conc := QueueConsumerConcurrency(w)
	consumes := map[string]int{}
	for _, q := range w.Queues {
		consumes[q.Consumer]++
	}
	queues := []map[string]any{}
	for _, q := range w.Queues {
		queues = append(queues, map[string]any{"name": q.Name, "producer": q.Producer, "consumer": q.Consumer,
			"backing_resource": q.BackingResource, "records_per_entry_request": amp.QueueMultiplicity[q.Name],
			"consumer_concurrency": conc[q.Name], "consumer_queue_count": consumes[q.Consumer],
			"consumer_http_per_entry_request": amp.HTTPMultiplicity[q.Consumer]})
	}
	peak := capy.SafePeakMilliRPS
	effRPS := peak / 1000
	if effRPS > 10 {
		effRPS = 10
	}
	if effRPS < 1 {
		effRPS = 1
	}

	return map[string]any{"bundle": b.WorldBundleSHA256, "generator_sha": gen, "services": len(w.Services),
		"async_provider": asyncProviderOf(w), "queues": queues, "safe_peak_milli_rps": peak,
		"load_profile_target_milli_rps": w.Traffic.RequestsPerSecondMilli, "episode_effective_rps": effRPS,
		"cold_spans_per_entry_request": tc.Rate.SpansPerRequest, "expected_spans_per_entry_request": tc.Rate.ExpectedSpansPerRequest,
		"trace_spans_per_s": tc.Rate.SpansPerSecond, "trace_required_spans": tc.Evidence.RequiredSpans(),
		"trace_max_spans": tc.Retention.MaxSpans, "expected_http_per_entry_request": def032Sum(amp.HTTPMultiplicity)}, nil
}

// def025Mask renders v as JSON with every occurrence of gen replaced, so only generator-dependent content differs.
func def025Mask(t *testing.T, v any, gen string) any {
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.ReplaceAll(raw, []byte(gen), []byte("<GENERATOR_SHA>"))
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}

	return out
}

// def025Diff lists the JSON paths whose masked values differ.
func def025Diff(path string, a, b any, out *[]string) {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if aok && bok {
		keys := map[string]bool{}
		for k := range am {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			def025Diff(path+"/"+k, am[k], bm[k], out)
		}

		return
	}
	as, aok := a.([]any)
	bs, bok := b.([]any)
	if aok && bok && len(as) == len(bs) {
		for i := range as {
			def025Diff(path+"/"+strconv.Itoa(i), as[i], bs[i], out)
		}

		return
	}
	ar, _ := json.Marshal(a)
	br, _ := json.Marshal(b)
	if !bytes.Equal(ar, br) {
		if len(ar) <= 64 && len(br) <= 64 {
			*out = append(*out, path+": "+string(ar)+" -> "+string(br))
		} else {
			*out = append(*out, path)
		}
	}
}

func def025Compare(t *testing.T, regime string, seed int64, genA, genB string) map[string]any {
	a, err := Generate(def025Input(regime, seed, genA))
	if err != nil {
		t.Fatalf("%s/%d gen %s: %v", regime, seed, genA, err)
	}
	b, err := Generate(def025Input(regime, seed, genB))
	if err != nil {
		t.Fatalf("%s/%d gen %s: %v", regime, seed, genB, err)
	}
	var worldDiff []string
	def025Diff("world", def025Mask(t, a.World, genA), def025Mask(t, b.World, genB), &worldDiff)
	topo := func(w WorldSpec, gen string) any {
		return def025Mask(t, map[string]any{"services": w.Services, "edges": w.Edges, "queues": w.Queues,
			"datastores": w.Datastores, "bindings": w.Bindings, "components": w.Components, "entry": w.EntryServices,
			"motifs": w.MotifInstances}, gen)
	}
	var topoDiff []string
	def025Diff("topology", topo(a.World, genA), topo(b.World, genB), &topoDiff)
	names := map[string]bool{}
	for k := range a.Files {
		names[k] = true
	}
	for k := range b.Files {
		names[k] = true
	}
	var files, fileDiff []string
	for k := range names {
		files = append(files, k)
	}
	sort.Strings(files)
	for _, k := range files {
		fa, fb := bytes.ReplaceAll(a.Files[k], []byte(genA), []byte("<G>")), bytes.ReplaceAll(b.Files[k], []byte(genB), []byte("<G>"))
		if _, ok := a.Files[k]; !ok || !bytes.Equal(fa, fb) {
			fileDiff = append(fileDiff, k)
		} else if _, ok := b.Files[k]; !ok {
			fileDiff = append(fileDiff, k)
		}
	}
	const keep = 40
	trim := func(v []string) []string {
		if len(v) > keep {
			return append(v[:keep:keep], fmt.Sprintf("... %d more", len(v)-keep))
		}

		return v
	}

	return map[string]any{
		"world": regime + "/" + strconv.FormatInt(seed, 10),
		"a":     map[string]any{"generator_sha": genA, "bundle": a.WorldBundleSHA256, "async_provider": asyncProviderOf(a.World)},
		"b":     map[string]any{"generator_sha": genB, "bundle": b.WorldBundleSHA256, "async_provider": asyncProviderOf(b.World)},
		"topology_identical_services_edges_queues_datastores_bindings": len(topoDiff) == 0,
		"topology_differences": trim(topoDiff),
		"masked_world_differences":       trim(worldDiff),
		"masked_world_difference_count":  len(worldDiff),
		"files_total":                    len(files),
		"masked_file_differences":        trim(fileDiff),
		"masked_file_difference_count":   len(fileDiff),
		"provider_changed":               asyncProviderOf(a.World) != asyncProviderOf(b.World),
		"bundle_changed":                 a.WorldBundleSHA256 != b.WorldBundleSHA256,
	}
}

func def025WorldList(t *testing.T) [][2]any {
	var out [][2]any
	for _, w := range def025PinnedWorlds {
		out = append(out, [2]any{w.Regime, w.Seed})
	}
	if *def025Worlds != "" {
		for _, spec := range strings.Split(*def025Worlds, ",") {
			parts := strings.SplitN(spec, "/", 2)
			seed, err := strconv.ParseInt(parts[len(parts)-1], 10, 64)
			if len(parts) != 2 || err != nil {
				t.Fatalf("bad -def025.worlds %q", spec)
			}
			out = append(out, [2]any{parts[0], seed})
		}
	}

	return out
}

func def025Write(t *testing.T, doc map[string]any) {
	if *def025Out == "" {
		return
	}
	data, err := json.MarshalIndent(doc, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(*def025Out, append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestDEF025GeneratorSHAInvariance: the topology is a function of the seed alone; the provider realization is
// not, and the bundle never is.
func TestDEF025GeneratorSHAInvariance(t *testing.T) {
	gen, alt := *def025Gen, *def025Alt
	if alt == "" {
		alt = strings.Repeat("0", 40)
	}
	if !def025SHA.MatchString(gen) || !def025SHA.MatchString(alt) || gen == alt {
		t.Fatalf("generator SHAs must be two different 40-hex values")
	}
	// The sealed bundles are reproduced under the candidate generator aeb3767a.
	if gen == def032Generator {
		for _, w := range def025PinnedWorlds {
			b, err := Generate(def025Input(w.Regime, w.Seed, gen))
			if err != nil || b.WorldBundleSHA256 != w.Bundle {
				t.Fatalf("%s/%d: bundle %s (%v), want sealed %s", w.Regime, w.Seed, b.WorldBundleSHA256, err, w.Bundle)
			}
		}
	}
	var rows []map[string]any
	for _, w := range def025WorldList(t) {
		r := def025Compare(t, w[0].(string), w[1].(int64), gen, alt)
		if !r["topology_identical_services_edges_queues_datastores_bindings"].(bool) {
			t.Logf("%s: FINDING: the generated topology is NOT invariant to the generator SHA (%d paths)", r["world"], len(r["topology_differences"].([]string)))
		}
		if !r["bundle_changed"].(bool) {
			t.Errorf("%s: bundle did not change with the generator SHA", r["world"])
		}
		rows = append(rows, r)
	}
	def025Write(t, map[string]any{"schema": "day8-eng.def025.generator-sha-invariance.v1", "classification": "DIAGNOSTIC/UNQUALIFIED",
		"source": "arena/internal/worldgen/zz_def025_kafka_world_test.go", "generator_sha": gen, "alt_generator_sha": alt, "worlds": rows})
}

// TestDEF025SelectedKafkaWorld pins the DEF-025 selection under the candidate generator aeb3767a: small_sparse/91000128
// is a Kafka world whose topic queue-004 (producer svc-024) is consumed only by svc-020, at one record per entry request.
func TestDEF025SelectedKafkaWorld(t *testing.T) {
	m, err := def025Model("small_sparse", 91000128, def032Generator)
	if err != nil {
		t.Fatal(err)
	}
	if m["bundle"] != "84d39bd7883c0466dc0860765acd5169001768a8db9e4ea10fb6e9d7fc37b1d5" || m["async_provider"] != "kafka" ||
		m["safe_peak_milli_rps"] != int64(1639) {
		t.Fatalf("selected world moved: %v %v %v", m["bundle"], m["async_provider"], m["safe_peak_milli_rps"])
	}
	found := false
	for _, q := range m["queues"].([]map[string]any) {
		if q["name"] == "queue-004" {
			found = q["consumer"] == "svc-020" && q["producer"] == "svc-024" && q["consumer_queue_count"] == 1 &&
				q["records_per_entry_request"] == 1.0
		}
	}
	if !found {
		t.Fatalf("queue-004 -> svc-020 not as selected: %v", m["queues"])
	}
	// The same seed under another generator SHA is another world (provider selection hashes the generator SHA).
	other, err := def025Model("small_sparse", 91000128, strings.Repeat("1", 40))
	if err != nil {
		t.Fatal(err)
	}
	if other["bundle"] == m["bundle"] {
		t.Fatal("bundle did not change with the generator SHA")
	}
	t.Logf("small_sparse/91000128 under generator 1111...: provider %v, safe peak %v", other["async_provider"], other["safe_peak_milli_rps"])
}

// TestDEF025WorldModel: the Kafka selection model of every listed/scanned world for one generator SHA.
func TestDEF025WorldModel(t *testing.T) {
	if *def025Scan == "" && *def025Worlds == "" {
		t.Skip("no -def025.scan / -def025.worlds")
	}
	gen := *def025Gen
	if !def025SHA.MatchString(gen) {
		t.Fatalf("bad -def025.gen")
	}
	out := map[string]any{}
	add := func(regime string, seed int64) {
		key := regime + "/" + strconv.FormatInt(seed, 10)
		rec, err := def025Model(regime, seed, gen)
		if err != nil {
			out[key] = map[string]any{"error": err.Error()}

			return
		}
		out[key] = rec
	}
	if *def025Worlds != "" {
		for _, w := range def025WorldList(t) {
			add(w[0].(string), w[1].(int64))
		}
	}
	if *def025Scan != "" {
		for _, spec := range strings.Split(*def025Scan, ",") {
			var regime string
			var from, to int64
			if _, err := fmt.Sscanf(strings.ReplaceAll(spec, ":", " "), "%s %d %d", &regime, &from, &to); err != nil || to < from || to-from > 400 {
				t.Fatalf("bad -def025.scan %q", spec)
			}
			for seed := from; seed <= to; seed++ {
				add(regime, seed)
			}
		}
	}
	def025Write(t, map[string]any{"schema": "day8-eng.def025.world-model.v1", "classification": "DIAGNOSTIC/UNQUALIFIED",
		"source": "arena/internal/worldgen/zz_def025_kafka_world_test.go", "generator_sha": gen, "generation_config_version": "v4",
		"load_profile": "HEALTHY_NORMAL", "worlds": out})
}
