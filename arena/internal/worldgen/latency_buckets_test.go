package worldgen

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
)

// Latency histogram refinement: the rule, its sealing in the bundle, the
// rendering into every service config, and the recorded resolution.

func TestLatencyBucketRule(t *testing.T) {
	b, err := LatencyBucketBounds(0.005, 2.0, 0.15)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != 44 || b[0] != 0.005 || b[1] != 0.00575 || b[len(b)-2] >= 2.0 || b[len(b)-1] < 2.0 {
		t.Fatalf("bounds %v", b)
	}
	for i := 1; i < len(b); i++ {
		if r := b[i]/b[i-1] - 1; math.Abs(r-0.15) > 1e-5 {
			t.Fatalf("ratio %d = %g", i, r)
		}
	}
	for name, in := range map[string][3]float64{
		"min below 0.1 ms":     {0.00005, 1, 0.1},
		"max above 30 s":       {0.01, 31, 0.1},
		"max <= min":           {0.1, 0.1, 0.1},
		"width below 2 %":      {0.01, 1, 0.019},
		"width above 100 %":    {0.01, 1, 1.01},
		"more than 64 bounds":  {0.0001, 30, 0.05},
		"fewer than 4 bounds":  {0.5, 1, 1.0},
		"not a number (width)": {0.01, 1, math.NaN()},
	} {
		if _, err := LatencyBucketBounds(in[0], in[1], in[2]); !errors.Is(err, ErrInvalidOverrides) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func latencyOverride(t *testing.T) *WorldOverrides {
	t.Helper()
	b, err := LatencyBucketBounds(0.005, 2.0, 0.15)
	if err != nil {
		t.Fatal(err)
	}

	return &WorldOverrides{Schema: WorldOverridesSchema, LatencyBuckets: &LatencyBuckets{Rule: LatencyBucketsRule, MinS: 0.005, MaxS: 2.0, RelativeWidth: 0.15, BoundsS: b}}
}

func TestLatencyBucketsSealedRenderedAndRecorded(t *testing.T) {
	in, base, _, _ := overrideWorld(t)
	// Default: no key anywhere (the pinned goldens carry the byte identity).
	if bytes.Contains(base.Files["world.json"], []byte("latency")) {
		t.Fatal("a world without the override records a latency key")
	}
	for path, raw := range base.Files {
		if strings.HasPrefix(path, "configs/") && bytes.Contains(raw, []byte("histogram_buckets_s")) {
			t.Fatalf("%s carries histogram_buckets_s without an override", path)
		}
	}
	in.Overrides = latencyOverride(t)
	got, err := Generate(in)
	if err != nil {
		t.Fatal(err)
	}
	if got.WorldBundleSHA256 == base.WorldBundleSHA256 {
		t.Fatal("the latency buckets are not in the bundle digest")
	}
	if !reflect.DeepEqual(got.World.Services, base.World.Services) || !reflect.DeepEqual(got.World.Edges, base.World.Edges) {
		t.Fatal("the override perturbed the topology")
	}
	bounds := in.Overrides.LatencyBuckets.BoundsS
	n := 0
	for path, raw := range got.Files {
		if !strings.HasPrefix(path, "configs/") {
			continue
		}
		cfg, err := config.Load(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(cfg.Telemetry.HistogramBucketsS, bounds) {
			t.Fatalf("%s histogram_buckets_s %v", path, cfg.Telemetry.HistogramBucketsS)
		}
		n++
	}
	if n != len(got.World.Services) {
		t.Fatalf("%d configs for %d services", n, len(got.World.Services))
	}
	var w struct {
		LatencyResolution *LatencyResolution `json:"latency_resolution"`
	}
	if err := json.Unmarshal(got.Files["world.json"], &w); err != nil || w.LatencyResolution == nil {
		t.Fatalf("world.json latency_resolution: %v", err)
	}
	r := w.LatencyResolution
	sets := len(got.World.Services) + len(got.World.Edges) + len(got.World.Queues)
	for _, d := range got.World.Datastores {
		sets += 3 * len(d.Services)
	}
	if r.Rule != LatencyBucketsRule || !reflect.DeepEqual(r.BoundsS, bounds) || math.Abs(r.MaxRelativeWidth-0.15) > 1e-4 ||
		r.FirstBoundS != 0.005 || r.LabelSets != sets || r.Series != sets*(len(bounds)+3) || r.DefaultSeries != sets*14 ||
		len(r.Histograms) != 4 {
		t.Fatalf("resolution %+v", r)
	}
	t.Logf("latency resolution: %d bounds %g..%g s, max relative width %.4f; %d label sets, %d series (DefBuckets %d)",
		len(bounds), r.FirstBoundS, r.LastBoundS, r.MaxRelativeWidth, r.LabelSets, r.Series, r.DefaultSeries)
	again, err := Generate(in)
	if err != nil || again.WorldBundleSHA256 != got.WorldBundleSHA256 {
		t.Fatalf("not deterministic: %v", err)
	}
}

func TestLatencyBucketsRefusals(t *testing.T) {
	in, _, _, _ := overrideWorld(t)
	cases := map[string]func(*LatencyBuckets){
		"rule":              func(l *LatencyBuckets) { l.Rule = "arena.telemetry.latency-buckets.log.v2" },
		"perturbed bound":   func(l *LatencyBuckets) { l.BoundsS[3] = round6(l.BoundsS[3] * 1.001) },
		"unrounded bound":   func(l *LatencyBuckets) { l.BoundsS[3] += 1e-12 },
		"max reached early": func(l *LatencyBuckets) { l.MaxS = l.BoundsS[len(l.BoundsS)-3] },
		"one bound less":    func(l *LatencyBuckets) { l.BoundsS = l.BoundsS[:len(l.BoundsS)-1] },
		"not the width":     func(l *LatencyBuckets) { l.RelativeWidth = 0.2 },
		"width too small":   func(l *LatencyBuckets) { l.RelativeWidth = 0.01 },
	}
	for name, mut := range cases {
		o := latencyOverride(t)
		mut(o.LatencyBuckets)
		in.Overrides = o
		if _, err := Generate(in); !errors.Is(err, ErrInvalidOverrides) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The cardinality cap: a world whose label sets x (64 + 3) exceed it.
	b, err := LatencyBucketBounds(0.001, 30, 0.2)
	if err != nil {
		t.Fatal(err)
	}
	big := WorldSpec{Services: make([]ServiceSpec, MaxLatencyHistogramSeries/(len(b)+3)+1)}
	l := &LatencyBuckets{Rule: LatencyBucketsRule, MinS: 0.001, MaxS: 30, RelativeWidth: 0.2, BoundsS: b}
	if err := l.validate(big); !errors.Is(err, ErrInvalidOverrides) || !strings.Contains(err.Error(), "series") {
		t.Fatalf("cardinality cap: %v (%d bounds)", err, len(b))
	}
}

// delta-2 review bound soundness: the per-node in-flight bound on the
// reviewer's P2 (a sync chain) and P3 (sequential fan-out) shapes.
func TestMaxInflightPerNode(t *testing.T) {
	sync := func(from, to string, parallel bool) EdgeSpec {
		return EdgeSpec{From: from, To: to, Kind: "sync", TimeoutMs: 1000, RetryCount: 1, BackoffMs: 10, Parallel: parallel}
	}
	world := func(edges ...EdgeSpec) WorldSpec {
		return WorldSpec{Services: []ServiceSpec{{Name: "frontdoor"}, {Name: "svc-orders", Datastores: []string{"pg-main"}}, {Name: "svc-worker"}},
			Edges: edges, Overrides: &WorldOverrides{Schema: WorldOverridesSchema, LockTimeouts: []LockTimeoutOverride{{Datastore: "pg-main", LockTimeoutMs: 500}}}}
	}
	for name, tc := range map[string]struct {
		w      WorldSpec
		target string
		want   int64
	}{
		// P2 frontdoor -> svc-orders -> svc-worker: H(svc-orders) = 2.01 + 2 x 0.5 lock = 3.01 (a queued waiter waits
		// twice, F04 edge-policy release candidate; it was 2.51 with one lock wait, and the old path sum was 4.52)
		"P2 chain": {world(sync("frontdoor", "svc-orders", false), sync("svc-orders", "svc-worker", false)), "svc-worker", 3010},
		// P3 frontdoor calls both sequentially: H(frontdoor) = 2.01 + 2.01 = 4.02 (the old max was 2.51)
		"P3 sequential":    {world(sync("frontdoor", "svc-orders", false), sync("frontdoor", "svc-worker", false)), "svc-orders", 4020},
		"parallel fan-out": {world(sync("frontdoor", "svc-orders", true), sync("frontdoor", "svc-worker", true)), "svc-orders", 2010},
		// an async publish adds nothing to its producer
		"async": {world(sync("frontdoor", "svc-orders", false), EdgeSpec{From: "svc-orders", To: "svc-worker", Kind: "async"}), "svc-orders", 2010},
	} {
		got, err := MaxInflight(tc.w, []string{tc.target})
		if err != nil || got.Milliseconds() != tc.want {
			t.Errorf("%s: %s (%v), want %d ms", name, got, err, tc.want)
		}
	}
	if _, err := MaxInflight(world(EdgeSpec{From: "frontdoor", To: "svc-orders", Kind: "sync"}), []string{"svc-orders"}); err == nil {
		t.Error("a sync edge without a timeout was admitted")
	}
	if _, err := MaxInflight(world(), []string{"svc-nope"}); err == nil {
		t.Error("a target outside the world was admitted")
	}
}
