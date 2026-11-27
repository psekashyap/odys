package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// B2/B4: the fixtures ops/factory/v2/executor_config.py writes (the Python
// test requires the committed bytes to equal its output) are what
// arena-gate strictly decodes and applies, and the world overrides are what
// worldgen strictly decodes, validates and renders (F04 lock_timeout_ms).

const b2Fixtures = "testdata/v2-executor-config"

func b2Sums(t *testing.T) map[string]string {
	t.Helper()
	f, err := os.Open(filepath.Join(b2Fixtures, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sums := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if parts := strings.Fields(sc.Text()); len(parts) == 2 {
			sums[parts[1]] = parts[0]
		}
	}
	for _, n := range []string{"EXPERIMENT-OPTIONS.json", "WORLD-OVERRIDES.json"} {
		raw, err := os.ReadFile(filepath.Join(b2Fixtures, n))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		if hex.EncodeToString(sum[:]) != sums[n] {
			t.Fatalf("%s sha256 is not its SHA256SUMS line", n)
		}
	}

	return sums
}

func TestB2PythonFixturesStrictlyDecodeAndApply(t *testing.T) {
	sums := b2Sums(t)
	raw, err := os.ReadFile(filepath.Join(b2Fixtures, "WORLD-OVERRIDES.json"))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var ov worldgen.WorldOverrides
	if err := dec.Decode(&ov); err != nil || dec.More() {
		t.Fatalf("world overrides are not one strict object: %v", err)
	}
	cfg, world, target := v2World(t, &ov)
	if len(ov.TargetedLoad) != 1 || ov.TargetedLoad[0].Service != target {
		t.Fatalf("the fixture's targeted service %+v is not the fixture world's %s (regenerate the Python fixture)", ov.TargetedLoad, target)
	}
	pg := ""
	for _, d := range world.Datastores {
		if d.Kind == "postgres" {
			pg = d.Name

			break
		}
	}
	if len(ov.LockTimeouts) != 1 || ov.LockTimeouts[0].Datastore != pg {
		t.Fatalf("the fixture's lock timeout %+v is not the fixture world's PostgreSQL datastore %q", ov.LockTimeouts, pg)
	}
	// B4: the world renders the F04 lock_timeout_ms into every service
	// config that uses the datastore.
	bundle, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		t.Fatal(err)
	}
	users := 0
	for path, b := range bundle.Files {
		if !strings.HasPrefix(path, "configs/") {
			continue
		}
		c, err := config.Load(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		if ds, ok := c.Datastores[pg]; ok {
			users++
			if ds.LockTimeoutMs != ov.LockTimeouts[0].LockTimeoutMs {
				t.Fatalf("%s lock_timeout_ms %d", path, ds.LockTimeoutMs)
			}
		}
	}
	if users == 0 {
		t.Fatal("no service config uses the PostgreSQL datastore")
	}

	// The options file, by its pinned sha, through arena-gate's own strict
	// decoder, in the V2 context.
	// review MINOR-4: Go's canonical overrides bytes are the Python file's,
	// so the I5 world_overrides_sha256 the producer pinned is verified here.
	canon, err := ov.CanonicalJSON()
	if err != nil || !bytes.Equal(canon, raw) {
		t.Fatalf("Go canonical overrides differ from the producer's bytes:\n%s\n%s (%v)", canon, raw, err)
	}
	env := map[string]string{EnvV2ExperimentOptions: filepath.Join(b2Fixtures, "EXPERIMENT-OPTIONS.json"),
		EnvV2ExperimentOptionsSHA256: sums["EXPERIMENT-OPTIONS.json"], EnvV2WorldOverridesSHA256: sums["WORLD-OVERRIDES.json"]}
	got, d, err := applyExperimentOptions(v2E2Builtin(t, target), cfg, false, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	p, declared := got.ExperimentPhasePolicy()
	if d != sums["EXPERIMENT-OPTIONS.json"] || got.Experiment.Schema != episodeharness.ExperimentOptionsSchemaV2 || !declared ||
		p.Version != episodeharness.ExperimentPhasePolicyVersion || p.BaselineConsecutive != 2 || p.EffectConsecutive != 3 {
		t.Fatalf("applied options %+v policy %+v", got.Experiment, p)
	}
	x := got.Experiment
	if dp, ok := got.ExperimentDrainPolicy(); !ok || dp.QueueDepthFloor != 8 || dp.Lookback.Seconds() != 45 ||
		x.PreInjectionScreen == nil || x.PreInjectionScreen.Amplification != 4 ||
		// the anchor is in the fixture once iface I5 carries max_inflight_s (1.6); bounded by it when present
		(x.RecoveryAnchor != nil && float64(x.RecoveryAnchor.TailS) > x.RecoveryAnchor.MaxInflightS) ||
		x.ScrapeIntervalS != 5 {
		t.Fatalf("options v2 keys not applied: %+v", x)
	}
	if ov.LatencyBuckets == nil || bundle.World.LatencyResolution == nil || len(bundle.World.LatencyResolution.BoundsS) != len(ov.LatencyBuckets.BoundsS) {
		t.Fatal("the fixture's latency buckets were not admitted and recorded")
	}
	// One byte more is another sha: refused.
	env[EnvV2ExperimentOptionsSHA256] = strings.Repeat("0", 64)
	if _, _, err := applyExperimentOptions(v2E2Builtin(t, target), cfg, false, func(k string) string { return env[k] }); err == nil {
		t.Fatal("a wrong options sha was admitted")
	}
}

// The Python rule's latency_buckets (executor_config.latency_bucket_bounds)
// is what worldgen's own rule admits, renders and records.
func TestB2PythonLatencyBucketsAdmittedByWorldgen(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(b2Fixtures, "LATENCY-BUCKETS.json"))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var lb worldgen.LatencyBuckets
	if err := dec.Decode(&lb); err != nil || dec.More() {
		t.Fatalf("latency_buckets are not one strict object: %v", err)
	}
	cfg, _, _ := v2World(t, &worldgen.WorldOverrides{Schema: worldgen.WorldOverridesSchema, LatencyBuckets: &lb})
	bundle, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		t.Fatal(err)
	}
	r := bundle.World.LatencyResolution
	if r == nil || len(r.BoundsS) != len(lb.BoundsS) || r.MaxRelativeWidth > lb.RelativeWidth+1e-4 {
		t.Fatalf("resolution %+v", r)
	}
	t.Logf("fixture world: %d label sets, %d latency series (DefBuckets %d), max relative width %.4f",
		r.LabelSets, r.Series, r.DefaultSeries, r.MaxRelativeWidth)
}
