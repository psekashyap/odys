package worldgen

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/tracesink"
)

// D6-TR-01: every world's trace sink retains the world's whole observation
// window until its readback ends, sized from the world's modelled span
// rate, or the world fails closed.

func d6TRGenerate(t *testing.T, seed int64, regime string, generatorSHA string) (Bundle, error) {
	t.Helper()

	return Generate(GenerationInput{
		Seed:                    seed,
		Regime:                  regime,
		GeneratorSHA:            generatorSHA,
		WorldSchemaVersion:      "v1",
		GenerationConfigVersion: GenerationConfigVersion,
		LoadProfile:             testLoadProfile,
		TraceSink:               true,
	})
}

// The span model reproduces the live span rate of the first world that
// reached trace readback: large_sparse 270831 (generator 226fa57e, 81
// services, 23 Kafka queues) ingested a mean 459.59 spans/s over its
// observation window at an observed 1.00 RPS (sink retention reports,
// D6_POSTREPAIR_QUICK_VALIDATION_01 run 2). The expected model must match
// it and the cold-cache bound used for sizing must cover it.
//
// That world is generation config v3 evidence. The v4 generator refuses the
// v3 label, so the test reads the live episode's sealed world.json, kept
// byte-for-byte in testdata (sha256 85edf5b4...), instead of regenerating.
func TestD6TR01SpanModelMatchesLiveWorld270831(t *testing.T) {
	t.Parallel()

	world := loadD6RootCauseWorld(t, "world-270831-v3.json")
	if world.Seed != 270831 || world.GenerationConfigVersion != "v3" ||
		world.GeneratorSHA != "226fa57efdfe066e441ec7572521e5e7c841430e" {
		t.Fatalf("fixture identity %d/%s/%s is not the live v3 world", world.Seed, world.GenerationConfigVersion, world.GeneratorSHA)
	}
	if len(world.Services) != 81 || len(world.Queues) != 23 {
		t.Fatalf("world drifted: %d services / %d queues, want 81 / 23", len(world.Services), len(world.Queues))
	}
	bundle := Bundle{World: world}
	rate, err := EvaluateWorldTraceSpanRate(bundle.World)
	if err != nil {
		t.Fatal(err)
	}
	const observed = 459.59
	if rel := math.Abs(rate.ExpectedSpansPerRequest-observed) / observed; rel > 0.05 {
		t.Fatalf("expected %.2f spans/request vs observed %.2f spans/s at 1 RPS: %.1f%% error", rate.ExpectedSpansPerRequest, observed, 100*rel)
	}
	if rate.SpansPerRequest < observed || rate.PeakRPS != 1 || rate.SpansPerSecond < observed {
		t.Fatalf("sizing rate %+v does not cover the observed %.2f spans/s", rate, observed)
	}

	contract, err := TraceSinkContractForWorld(bundle.World)
	if err != nil {
		t.Fatal(err)
	}
	// The deployed D6-RC-05 contract held ~10.9 minutes of this world; the
	// derived contract must hold the whole evidence horizon at the observed
	// rate, with the margin.
	if held := time.Duration(float64(contract.Retention.MaxSpans) / observed * float64(time.Second)); held < contract.Evidence.Horizon() {
		t.Fatalf("contract holds %s at the observed rate, below the %s evidence horizon", held, contract.Evidence.Horizon())
	}
	t.Logf("270831: expected %.2f, cold %.2f spans/request; contract %d spans / %d MiB sink",
		rate.ExpectedSpansPerRequest, rate.SpansPerRequest, contract.Retention.MaxSpans, contract.MemoryMiB)
}

// Every emitted world's contract covers its evidence horizon at its bounded
// span rate, fits its own memory contract (the sink's startup check), and is
// what the world's sink manifest renders.
func TestD6TR01GeneratedWorldContractCoversEvidenceHorizon(t *testing.T) {
	t.Parallel()

	wantHorizon := 12*time.Minute + tracesink.DefaultHorizonSettle + 60*time.Second + 180*time.Second
	emitted := 0
	for _, regime := range []string{"small_sparse", "medium_mixed", "large_sparse"} {
		for seed := int64(7100); seed < 7112; seed++ {
			bundle, err := d6TRGenerate(t, seed, regime, "0d6710100d6710100d6710100d6710100d671010")
			if errors.Is(err, ErrWorldInfeasible) {
				continue
			}
			if err != nil {
				t.Fatalf("%s/%d: %v", regime, seed, err)
			}
			emitted++
			c, err := TraceSinkContractForWorld(bundle.World)
			if err != nil {
				t.Fatalf("%s/%d: an emitted world has no contract: %v", regime, seed, err)
			}
			if c.Evidence.Horizon() != wantHorizon || c.Evidence.SpansPerSecond != c.Rate.SpansPerSecond {
				t.Fatalf("%s/%d: evidence %+v does not describe the harness readback at the world's rate", regime, seed, c.Evidence)
			}
			// A v4 world's sink is sized at its exact safe peak, which
			// trace retention itself bounds; a historical world's at its
			// integer safe peak.
			peak := float64(c.Rate.PeakRPS)
			if c.Rate.PeakMilliRPS > 0 {
				peak = float64(c.Rate.PeakMilliRPS) / 1000
				capacity, err := EvaluateWorldExecutionCapacity(bundle.World)
				if err != nil || c.Rate.PeakMilliRPS < min(capacity.SafePeakMilliRPS, 100_000) || capacity.SafePeakMilliRPS > capacity.TraceRetainableMilliRPS {
					t.Fatalf("%s/%d: v4 sink sized at %d milli-rps for a safe peak %d (trace-retainable %d): %v",
						regime, seed, c.Rate.PeakMilliRPS, capacity.SafePeakMilliRPS, capacity.TraceRetainableMilliRPS, err)
				}
			}
			need := int(math.Ceil(c.Rate.SpansPerRequest * peak * tracesink.RetentionRateSafetyFactor * wantHorizon.Seconds()))
			r := c.Retention
			if r.RequiredSpans < need || r.MaxSpans < r.RequiredSpans || r.MaxBytes < r.RequiredBytes ||
				r.RequiredBytes != int64(r.RequiredSpans)*tracesink.SpanBytesBound {
				t.Fatalf("%s/%d: retention %+v does not cover %d required spans", regime, seed, r, need)
			}
			if r.MaxSpans < TraceSinkFloorMaxSpans || r.MaxBytes < TraceSinkFloorMaxBytes || c.MemoryMiB < TraceSinkFloorMemoryMiB {
				t.Fatalf("%s/%d: contract below the D6-RC-05 floor: %+v", regime, seed, c)
			}
			if c.MemoryMiB > TraceSinkCeilingMemoryMiB || c.MemoryMiB%64 != 0 || c.GoMemLimitMiB != c.MemoryMiB-64 {
				t.Fatalf("%s/%d: memory %d MiB / GOMEMLIMIT %d MiB", regime, seed, c.MemoryMiB, c.GoMemLimitMiB)
			}
			if err := tracesink.CheckMemoryFit(r, int64(c.MemoryMiB)<<20, int64(c.GoMemLimitMiB)<<20); err != nil {
				t.Fatalf("%s/%d: the sink would refuse its own contract: %v", regime, seed, err)
			}
			manifest := string(bundle.Files["manifests/infra/trace-sink-deployment.yaml"])
			for _, want := range []string{
				fmt.Sprintf("- name: %s\n          value: \"%d\"", tracesink.EnvMaxSpans, r.MaxSpans),
				fmt.Sprintf("- name: %s\n          value: \"%d\"", tracesink.EnvMaxBytes, r.MaxBytes),
				fmt.Sprintf("- name: %s\n          value: \"%d\"", tracesink.EnvRequiredSpans, r.RequiredSpans),
				fmt.Sprintf("- name: %s\n          value: \"%d\"", tracesink.EnvRequiredBytes, r.RequiredBytes),
				fmt.Sprintf("- name: GOMEMLIMIT\n          value: \"%dMiB\"", c.GoMemLimitMiB),
				fmt.Sprintf("requests:\n            cpu: \"__ARENA_NODE_CPU__\"\n            memory: \"%dMi\"", c.MemoryMiB),
				fmt.Sprintf("limits:\n            memory: \"%dMi\"", c.MemoryMiB),
			} {
				if !strings.Contains(manifest, want) {
					t.Fatalf("%s/%d: sink manifest lacks %q", regime, seed, want)
				}
			}
		}
	}
	if emitted < 12 {
		t.Fatalf("only %d worlds emitted; the property is vacuous", emitted)
	}
}

// A higher span rate never yields a smaller contract; a small rate yields
// exactly the D6-RC-05 floor; a rate beyond the ceiling fails closed.
func TestD6TR01ContractGrowsWithSpanRateAndFailsClosedAboveCeiling(t *testing.T) {
	t.Parallel()

	floor, err := TraceSinkContractFor(TraceEvidenceFor(1))
	if err != nil {
		t.Fatal(err)
	}
	if floor.Retention.MaxSpans != 400_000 || floor.Retention.MaxBytes != 320<<20 ||
		floor.MemoryMiB != 1024 || floor.GoMemLimitMiB != 960 {
		t.Fatalf("floor contract %+v is not the D6-RC-05 400k / 320 MiB / 1024 / 960 MiB contract", floor)
	}

	prev := floor
	for _, rate := range []float64{100, 300, 460, 609.5, 800, 1200} {
		c, err := TraceSinkContractFor(TraceEvidenceFor(rate))
		if err != nil {
			t.Fatalf("rate %.1f: %v", rate, err)
		}
		if c.Retention.RequiredSpans <= prev.Retention.RequiredSpans || c.Retention.MaxSpans < prev.Retention.MaxSpans ||
			c.MemoryMiB < prev.MemoryMiB {
			t.Fatalf("rate %.1f: contract %+v is not larger than %+v", rate, c, prev)
		}
		prev = c
	}

	for _, rate := range []float64{5000, 1e7} {
		_, err := TraceSinkContractFor(TraceEvidenceFor(rate))
		if !errors.Is(err, ErrTraceEvidenceUnretainable) {
			t.Fatalf("rate %.0f: err=%v want ErrTraceEvidenceUnretainable", rate, err)
		}
	}
	if _, err := TraceSinkContractFor(TraceEvidenceFor(0)); err == nil {
		t.Fatal("a zero span rate produced a contract")
	}
}

// A generated world whose required evidence cannot be retained inside the
// sink ceiling fails closed as infeasible, in the contract, in the sink
// manifest render and therefore in Generate: it is never deployed to evict
// the evidence its dataset needs.
func TestD6TR01UnretainableWorldFailsClosed(t *testing.T) {
	t.Parallel()

	bundle, err := d6TRGenerate(t, 270831, "large_sparse", "226fa57efdfe066e441ec7572521e5e7c841430e")
	if err != nil {
		t.Fatal(err)
	}
	world := bundle.World
	// Make the world queue-free (every publish becomes a synchronous call
	// to its consumer, so no serialized consumer bounds the rate) and give
	// every service admission far beyond any real one: its peak admissible
	// rate, and with it its span rate, becomes unretainable.
	for i := range world.Edges {
		if world.Edges[i].Kind == "async" {
			world.Edges[i].Kind, world.Edges[i].Queue, world.Edges[i].TimeoutMs = "sync", "", 1<<20
		}
	}
	world.Queues, world.AsyncTransport = nil, nil
	for i := range world.Services {
		world.Services[i].MaxConcurrent = 1 << 30
	}
	// Generation config v4: trace retention is itself a rate bound, so the
	// world's safe peak -- every rate it may be offered -- is capped at
	// what its sink can retain, and the contract at that peak fits.
	if world.LoadProfile == nil || world.GenerationConfigVersion != GenerationConfigVersion {
		t.Fatal("setup: a generated world is a v4 world")
	}
	v4, err := EvaluateWorldExecutionCapacity(world)
	if err != nil {
		t.Fatal(err)
	}
	if v4.LimitingCause != LimitingCauseTraceRetention || v4.SafePeakMilliRPS != v4.TraceRetainableMilliRPS ||
		v4.SafePeakMilliRPS < 1000 || v4.SafePeakMilliRPS >= 100_000 {
		t.Fatalf("v4 capacity is not bounded by trace retention: %+v", v4)
	}
	if c, err := TraceSinkContractForWorld(world); err != nil || c.Rate.PeakMilliRPS != v4.SafePeakMilliRPS {
		t.Fatalf("v4 contract at the trace-bounded peak: %+v %v", c.Rate, err)
	}

	// The historical (pre-v4) contract keeps failing closed at its
	// unbounded integer safe peak.
	world.LoadProfile, world.GenerationConfigVersion = nil, "v3"
	rate, err := EvaluateWorldTraceSpanRate(world)
	if err != nil {
		t.Fatal(err)
	}
	if rate.PeakRPS < 100 {
		t.Fatalf("the mutated world's peak rate is only %d RPS", rate.PeakRPS)
	}

	_, err = TraceSinkContractForWorld(world)
	if !errors.Is(err, ErrWorldInfeasible) || !errors.Is(err, ErrTraceEvidenceUnretainable) {
		t.Fatalf("err=%v want ErrWorldInfeasible and ErrTraceEvidenceUnretainable", err)
	}
	files := make(map[string][]byte, len(bundle.Files))
	for path, raw := range bundle.Files {
		if !strings.HasPrefix(path, "manifests/") {
			files[path] = raw
		}
	}
	if err := addKubernetesTemplates(files, world, true); !errors.Is(err, ErrTraceEvidenceUnretainable) {
		t.Fatalf("the sink manifest rendered for an unretainable world: err=%v", err)
	}
}
