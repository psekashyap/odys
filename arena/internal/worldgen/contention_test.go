package worldgen

import (
	"bytes"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
)

// CP9-GATE-B-SOURCE-REPAIR, Repair F: generated worlds' ordinary PostgreSQL
// workload updates the datastore's contention row on every request.
// Repair G: a world's contention workload is a static eligibility (a real
// admitted synchronous path reaches the update), never a rate.

// historicalV3Seed161 is the V3 Gate-A world bundle digest of seed 161 at
// generator 0b20ce8 (labels v1/v1). It is historical identity only: this
// generator refuses the v1 label, so it can never regenerate it.
const historicalV3Seed161 = "4ea8c53a06bc94c3f015b88a34433394546b674908465ae9df060f82f3835d70"

// seed161Input is the Gate-A seed under the current generation semantics.
func seed161Input() GenerationInput {
	return GenerationInput{Seed: 161, Regime: "small_sparse", GeneratorSHA: "0b20ce8efe99b887c6c6fc620f9e8f40e9ad21dc",
		WorldSchemaVersion: "v1", GenerationConfigVersion: GenerationConfigVersion, LoadProfile: testLoadProfile}
}

// TestPostgresServicesUpdateTheContentionRowOnEveryRequest (F4 tests 1, 2):
// every generated service whose datastore is PostgreSQL runs, in its one
// endpoint's unconditional datastore operations, exactly one "update" of that
// datastore after its "query"; no other service has one; and every config
// still loads under the runtime grammar.
func TestPostgresServicesUpdateTheContentionRowOnEveryRequest(t *testing.T) {
	for seed := int64(1); seed <= 40; seed++ {
		b, err := Generate(baseGenerationInput(seed, "small_sparse"))
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		kinds := map[string]string{}
		for _, ds := range b.World.Datastores {
			kinds[ds.Name] = ds.Kind
		}
		users := 0
		for path, raw := range b.Files {
			if !strings.HasPrefix(path, "configs/") || !strings.HasSuffix(path, ".yaml") {
				continue
			}
			cfg, err := config.Load(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("seed %d %s: %v", seed, path, err)
			}
			for _, ep := range cfg.Endpoints {
				var ops []string
				for _, op := range ep.Datastore {
					ops = append(ops, kinds[op.Ref]+":"+op.Op)
					if op.Op == "update" && (op.Rows.Kind != "fixed" || op.Rows.Value != 1 || op.CostMs.Value != 0) {
						t.Fatalf("seed %d %s: update op %+v", seed, path, op)
					}
				}
				got := strings.Join(ops, ",")
				switch {
				case strings.HasPrefix(got, "postgres:"):
					users++
					if got != "postgres:query,postgres:update" {
						t.Fatalf("seed %d %s: postgres ops %q", seed, path, got)
					}
				case strings.Contains(got, "update"):
					t.Fatalf("seed %d %s: a non-PostgreSQL service updates: %q", seed, path, got)
				}
			}
		}
		if users == 0 {
			t.Fatalf("seed %d: no service uses PostgreSQL", seed)
		}
	}
}

// TestGenerationStaysDeterministicAndIdentityMoves (F4 test 17): the changed
// generator is still byte-deterministic, and the Gate-A seed no longer
// reproduces the historical V3 identity: the world semantics changed, so V4
// must recompute its world identity.
func TestGenerationStaysDeterministicAndIdentityMoves(t *testing.T) {
	for _, traceSink := range []bool{false, true} {
		in := seed161Input()
		in.TraceSink = traceSink
		a, err := Generate(in)
		if err != nil {
			t.Fatal(err)
		}
		b, err := Generate(in)
		if err != nil {
			t.Fatal(err)
		}
		if a.WorldBundleSHA256 != b.WorldBundleSHA256 || len(a.Files) != len(b.Files) {
			t.Fatalf("generation is not deterministic: %s vs %s", a.WorldBundleSHA256, b.WorldBundleSHA256)
		}
		for path, raw := range a.Files {
			if !bytes.Equal(raw, b.Files[path]) {
				t.Fatalf("%s differs between two generations", path)
			}
		}
		if a.WorldBundleSHA256 == historicalV3Seed161 {
			t.Fatal("the repaired generator reproduces the historical V3 world identity")
		}
	}
}

// TestGenerateRequiresTheCurrentGenerationConfigVersion: the generator
// labels a world only with the semantics it actually implements. A stale
// (v1, v2, v3), empty, future or arbitrary label is refused before anything
// is generated; v4 (Factory-v4) is accepted and recorded in the world and
// its seal inputs.
func TestGenerateRequiresTheCurrentGenerationConfigVersion(t *testing.T) {
	t.Parallel()
	if GenerationConfigVersion != "v4" {
		t.Fatalf("GenerationConfigVersion %q; the Factory-v4 semantics are v4", GenerationConfigVersion)
	}
	for _, bad := range []string{"v1", "v2", "v3", "", "   ", "v5", "V4", "v4 ", " v4", "4", "v4.0", "latest", "v3\x00v4"} {
		in := seed161Input()
		in.GenerationConfigVersion = bad
		b, err := Generate(in)
		if err == nil {
			t.Errorf("generation_config_version %q was accepted", bad)
		}
		if b.WorldBundleSHA256 != "" || len(b.Files) != 0 {
			t.Errorf("generation_config_version %q produced a bundle", bad)
		}
	}

	b, err := Generate(seed161Input())
	if err != nil {
		t.Fatalf("v4 refused: %v", err)
	}
	if b.World.GenerationConfigVersion != "v4" {
		t.Fatalf("world labelled %q", b.World.GenerationConfigVersion)
	}
}

// ---------------------------------------------------------------------------
// Static contention eligibility.

func svcSpec(name string, ds ...string) ServiceSpec { return ServiceSpec{Name: name, Datastores: ds} }

func syncEdge(from, to string) EdgeSpec {
	return EdgeSpec{From: from, To: to, Kind: "sync", Required: true}
}

// eligibilityWorld is one front door (svc-000, the only entry service) and
// whatever the case adds.
func eligibilityWorld(services []ServiceSpec, edges []EdgeSpec, motifs ...MotifInstance) WorldSpec {
	return WorldSpec{
		Traffic:        TrafficConfiguration{Profile: "steady", RequestsPerSecond: 10, BurstMultiplier: 1, EntryServices: []string{"svc-000"}},
		Services:       append([]ServiceSpec{svcSpec("svc-000")}, services...),
		Datastores:     []DatastoreResourceSpec{{Name: "pg-a", Kind: "postgres"}, {Name: "pg-b", Kind: "postgres"}, {Name: "cache", Kind: "redis"}},
		Edges:          edges,
		MotifInstances: motifs,
	}
}

// TestContentionReachableIsConservative (Repair G tests 1-6): only a path
// every admitted request always takes establishes eligibility.
func TestContentionReachableIsConservative(t *testing.T) {
	t.Parallel()
	cacheAside := MotifInstance{Kind: "CacheAside", Actors: []string{"svc-001", "svc-002"}, Resources: []string{"cache"}}
	frontDoor := func(targets ...string) MotifInstance {
		return MotifInstance{Kind: "FrontDoor", Actors: append([]string{"svc-000"}, targets...)}
	}

	for _, tc := range []struct {
		name string
		w    WorldSpec
		want map[string]bool
	}{
		{
			// 1: a required synchronous call reaches the user.
			name: "required sync path",
			w:    eligibilityWorld([]ServiceSpec{svcSpec("svc-001"), svcSpec("svc-002", "pg-a")}, []EdgeSpec{syncEdge("svc-000", "svc-001"), syncEdge("svc-001", "svc-002")}),
			want: map[string]bool{"pg-a": true, "pg-b": false},
		},
		{
			// 1: a front-door round-robin route is a required route: each
			// target receives one request in every rotation.
			name: "front-door route",
			w:    eligibilityWorld([]ServiceSpec{svcSpec("svc-001", "pg-a"), svcSpec("svc-002", "pg-b")}, nil, frontDoor("svc-001", "svc-002")),
			want: map[string]bool{"pg-a": true, "pg-b": true},
		},
		{
			// 1: the entry service itself may be the user.
			name: "entry user",
			w: WorldSpec{
				Traffic:    TrafficConfiguration{RequestsPerSecond: 10, EntryServices: []string{"svc-000"}},
				Services:   []ServiceSpec{svcSpec("svc-000", "pg-a")},
				Datastores: []DatastoreResourceSpec{{Name: "pg-a", Kind: "postgres"}},
			},
			want: map[string]bool{"pg-a": true},
		},
		{
			// 2: nothing uses the datastore; a non-primary datastore carries
			// no ordinary operation (buildServiceConfig uses Datastores[0]).
			name: "no user",
			w:    eligibilityWorld([]ServiceSpec{svcSpec("svc-001", "cache", "pg-a")}, []EdgeSpec{syncEdge("svc-000", "svc-001")}),
			want: map[string]bool{"pg-a": false, "pg-b": false},
		},
		{
			// 3: the only path to the user is an asynchronous publish.
			name: "async only",
			w: eligibilityWorld([]ServiceSpec{svcSpec("svc-001"), svcSpec("svc-002", "pg-a")}, []EdgeSpec{
				syncEdge("svc-000", "svc-001"), {From: "svc-001", To: "svc-002", Kind: "async", Queue: "q", Required: true},
			}),
			want: map[string]bool{"pg-a": false, "pg-b": false},
		},
		{
			// 4: the only path is an optional call, skipped under degraded
			// admission.
			name: "optional only",
			w: eligibilityWorld([]ServiceSpec{svcSpec("svc-001"), svcSpec("svc-002", "pg-a")}, []EdgeSpec{
				syncEdge("svc-000", "svc-001"), {From: "svc-001", To: "svc-002", Kind: "sync", Required: false},
			}),
			want: map[string]bool{"pg-a": false, "pg-b": false},
		},
		{
			// 5: the only path is a cache-aside origin call, skipped on a hit.
			name: "cache bypass only",
			w: eligibilityWorld([]ServiceSpec{svcSpec("svc-001", "cache"), svcSpec("svc-002", "pg-a")},
				[]EdgeSpec{syncEdge("svc-000", "svc-001"), syncEdge("svc-001", "svc-002")}, cacheAside),
			want: map[string]bool{"pg-a": false, "pg-b": false},
		},
		{
			// 5: the same origin reached also by an ordinary required call
			// from elsewhere is eligible through that call.
			name: "cache origin also reached directly",
			w: eligibilityWorld([]ServiceSpec{svcSpec("svc-001", "cache"), svcSpec("svc-002", "pg-a")},
				[]EdgeSpec{syncEdge("svc-000", "svc-001"), syncEdge("svc-001", "svc-002"), syncEdge("svc-000", "svc-002")}, cacheAside),
			want: map[string]bool{"pg-a": true, "pg-b": false},
		},
		{
			// 6: a user on a cycle does not establish eligibility, and nothing
			// is forwarded out of the cycle.
			name: "cycle",
			w: eligibilityWorld([]ServiceSpec{svcSpec("svc-001"), svcSpec("svc-002", "pg-a"), svcSpec("svc-003", "pg-b")}, []EdgeSpec{
				syncEdge("svc-000", "svc-001"), syncEdge("svc-001", "svc-002"), syncEdge("svc-002", "svc-001"), syncEdge("svc-002", "svc-003"),
			}),
			want: map[string]bool{"pg-a": false, "pg-b": false},
		},
		{
			// 6: an unreachable cycle manufactures nothing.
			name: "detached cycle",
			w: eligibilityWorld([]ServiceSpec{svcSpec("svc-001", "pg-a"), svcSpec("svc-002", "pg-b")}, []EdgeSpec{
				syncEdge("svc-001", "svc-002"), syncEdge("svc-002", "svc-001"),
			}),
			want: map[string]bool{"pg-a": false, "pg-b": false},
		},
		{
			// A path through a user of the same datastore stops there (that
			// user's own update is the one that waits); a path through a user
			// of another datastore does not.
			name: "stop at a user of the same datastore",
			w: eligibilityWorld([]ServiceSpec{svcSpec("svc-001", "pg-a"), svcSpec("svc-002", "pg-b"), svcSpec("svc-003", "pg-a")}, []EdgeSpec{
				syncEdge("svc-000", "svc-001"), syncEdge("svc-001", "svc-002"), syncEdge("svc-001", "svc-003"),
			}),
			want: map[string]bool{"pg-a": true, "pg-b": true},
		},
		{
			// Only admitted traffic roots a path: a world without entry
			// services has none.
			name: "no entry service",
			w: func() WorldSpec {
				w := eligibilityWorld([]ServiceSpec{svcSpec("svc-001", "pg-a")}, []EdgeSpec{syncEdge("svc-000", "svc-001")})
				w.Traffic.EntryServices = nil

				return w
			}(),
			want: map[string]bool{"pg-a": false, "pg-b": false},
		},
	} {
		got := ContentionReachable(tc.w, 10)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}

	// No admitted traffic, no workload path.
	w := eligibilityWorld([]ServiceSpec{svcSpec("svc-001", "pg-a")}, []EdgeSpec{syncEdge("svc-000", "svc-001")})
	for _, rps := range []int64{0, -1} {
		if got := ContentionReachable(w, rps); got["pg-a"] {
			t.Errorf("rps %d: eligible", rps)
		}
	}
}

// TestContentionReachableStatesNoRate (Repair G tests 7, 8): the static
// result is a flag per PostgreSQL datastore and nothing else. However wide
// the fan-out or however high the traffic rate, no count, bound or rate is
// ever produced or stored, so no physically impossible throughput can be
// claimed.
func TestContentionReachableStatesNoRate(t *testing.T) {
	t.Parallel()
	if typ := reflect.TypeOf(ContentionReachable); typ.NumOut() != 1 || typ.Out(0) != reflect.TypeOf(map[string]bool{}) {
		t.Fatalf("ContentionReachable returns %v; want map[string]bool", typ)
	}

	// 7: a wide fan-out of required calls, all to users of pg-a, plus a
	// diamond back to one of them.
	var services []ServiceSpec
	edges := []EdgeSpec{syncEdge("svc-000", "svc-001")}
	services = append(services, svcSpec("svc-001"))
	for i := 2; i < 40; i++ {
		name := fmt.Sprintf("svc-%03d", i)
		services = append(services, svcSpec(name, "pg-a"))
		edges = append(edges, syncEdge("svc-001", name), syncEdge(name, "svc-002"))
	}
	w := eligibilityWorld(services, edges)

	// 8: whatever the traffic rate, the result is the same flag.
	for _, rps := range []int64{1, 10, 1000, 1 << 30} {
		got := ContentionReachable(w, rps)
		if !reflect.DeepEqual(got, map[string]bool{"pg-a": true, "pg-b": false}) {
			t.Fatalf("rps %d: %v", rps, got)
		}
	}

	// Nothing on the world's evaluator identity or the provider binding can
	// carry a number for it either.
	b, err := Generate(seed161Input())
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"per_minute", "PerMinute", "updates_per", "contention_rate", "guaranteed"} {
		for path, raw := range b.Files {
			if bytes.Contains(raw, []byte(forbidden)) {
				t.Errorf("%s carries %q", path, forbidden)
			}
		}
	}
}

// configReachable is an independent reading of the same question from the
// runtime grammar the world's arena-node processes actually load: starting
// at the traffic entry services' configs, follow front-door round-robin
// routes and required synchronous calls that are not a cache-aside origin,
// and report which PostgreSQL datastores a config that updates them is
// reached for, never continuing past such a config.
func configReachable(t *testing.T, b Bundle) map[string]bool {
	t.Helper()
	kinds := map[string]string{}
	for _, ds := range b.World.Datastores {
		kinds[ds.Name] = ds.Kind
	}
	cfgs := map[string]config.Config{}
	for path, raw := range b.Files {
		if !strings.HasPrefix(path, "configs/") || !strings.HasSuffix(path, ".yaml") {
			continue
		}
		cfg, err := config.Load(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		cfgs[cfg.Service.Name] = cfg
	}

	out := map[string]bool{}
	for ds, kind := range kinds {
		if kind != "postgres" {
			continue
		}
		seen := map[string]bool{}
		queue := append([]string(nil), b.World.Traffic.EntryServices...)
		for len(queue) > 0 && !out[ds] {
			cur := queue[0]
			queue = queue[1:]
			if seen[cur] {
				continue
			}
			seen[cur] = true
			cfg, ok := cfgs[cur]
			if !ok {
				t.Fatalf("no config for %s", cur)
			}
			var next []string
			for _, ep := range cfg.Endpoints {
				for _, op := range ep.Datastore {
					if op.Ref == ds && op.Op == "update" {
						out[ds] = true
					}
				}
				if ep.Routing.Policy == "round_robin" {
					next = append(next, ep.Routing.Targets...)
				}
				for _, c := range ep.Calls {
					if c.Kind == "sync" && c.Required && (ep.Cache == nil || ep.Cache.Origin != c.Target) {
						next = append(next, c.Target)
					}
				}
			}
			if !out[ds] {
				queue = append(queue, next...)
			}
		}
		if !out[ds] {
			out[ds] = false
		}
	}

	return out
}

// TestContentionReachableAgreesWithTheRuntimeGrammar: over generated worlds
// the WorldSpec-level check and the independent config-level reading agree
// on every PostgreSQL datastore, so the eligibility describes the workload
// the world actually runs.
func TestContentionReachableAgreesWithTheRuntimeGrammar(t *testing.T) {
	t.Parallel()
	eligible := 0
	for seed := int64(1); seed <= 40; seed++ {
		for _, regime := range []string{"small_sparse"} {
			b, err := Generate(baseGenerationInput(seed, regime))
			if err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
			got := ContentionReachable(b.World, b.World.Traffic.BaseMilliRPS())
			want := configReachable(t, b)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d: world-level %v, config-level %v", seed, got, want)
			}
			for _, ok := range got {
				if ok {
					eligible++
				}
			}
		}
	}
	if eligible == 0 {
		t.Fatal("no generated PostgreSQL datastore is eligible")
	}
}

// TestSeed161DS001IsEligible (Repair G test 9): the Gate-A seed's intended
// F4 datastore, ds-001, is PostgreSQL and statically eligible, and the path
// that makes it so is traced independently through the world's own runtime
// configs: the front door's round-robin route to a user whose one endpoint
// unconditionally updates ds-001's contention row.
func TestSeed161DS001IsEligible(t *testing.T) {
	t.Parallel()
	b, err := Generate(seed161Input())
	if err != nil {
		t.Fatal(err)
	}
	var kind string
	for _, ds := range b.World.Datastores {
		if ds.Name == "ds-001" {
			kind = ds.Kind
		}
	}
	if kind != "postgres" {
		t.Fatalf("seed 161 ds-001 is %q, not PostgreSQL", kind)
	}
	if !configReachable(t, b)["ds-001"] {
		t.Fatal("no admitted synchronous path of seed 161 reaches an update of ds-001")
	}
	if !ContentionReachable(b.World, b.World.Traffic.BaseMilliRPS())["ds-001"] {
		t.Fatal("ContentionReachable disagrees: seed 161 ds-001 not eligible")
	}

	var users []string
	for _, s := range b.World.Services {
		if len(s.Datastores) > 0 && s.Datastores[0] == "ds-001" {
			users = append(users, s.Name)
		}
	}
	sort.Strings(users)
	t.Logf("seed 161 ds-001 users: %v; entry services: %v", users, b.World.Traffic.EntryServices)
}
