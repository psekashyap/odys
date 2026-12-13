package worldgen

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"gopkg.in/yaml.v3"
)

// The public release replaces campaign seeds derived from the private cluster identity, so fixtures recorded from
// the original seeds cannot match here. tools/check/manifest.json lists the same tests as unavailable in the export profile.
const publicSeedSkip = "the recorded world was generated from a campaign seed derived from the private cluster identity; the public release replaces that seed, so this fixture cannot match (tools/check/manifest.json, arena-go)"

// F04 edge-policy release candidate (EdgePolicyRule). The world is f04.19 of
// the lab's F04 candidate list (odys-factory/5e5e0005/F04), generated from
// the lab's world block (release generator_sha c4328fd, HEALTHY_LOW,
// small_sparse, trace plane on: live.EpisodeWorld.GenerationInput), which the
// F04 rule judges eligible WITH the policy below (rule F04-BOUNDED-LOCK,
// docs/SAFETY.md#who-can-start-an-experiment).
const (
	f04eSeed = int64(8648443007283873584)
	// Bundle shas recorded with factory-plan built from 38ae10f (before this
	// change): the base world and the lock_timeouts-only world.
	f04eBaseBundle     = "d78e83662bae8b59acc118fada4003ec3fae518ac7534b043a199e7a5bf5b322"
	f04eLockOnlyBundle = "82312430cad350da97bf0814129371330de8a59dce9fef20afab8b0a7361e79c"
	// The world with the rule's edge policy (this change).
	f04ePolicyBundle = "78c70ade6d85d2437a9b88af9cfb99358e6c94ea1537097071c4ed40fafb0dda"
	// sha256 of the overrides' canonical form, as the Python producer computes
	// it (common.sha256_obj of the rule's world_overrides).
	f04ePolicyOverridesSHA = "c12f4b322b4e24f77f824631b379dea6a1adfbe8ba6fe3c30ab75a53ad963852"
)

func f04eInput(seed int64, o *WorldOverrides) GenerationInput {
	return GenerationInput{Seed: seed, Regime: "small_sparse", GeneratorSHA: "c4328fd56fb87f304e30cab39689504cfb269969",
		WorldSchemaVersion: "v1", GenerationConfigVersion: "v4", LoadProfile: HealthyLoadProfile("HEALTHY_LOW"), TraceSink: true,
		Overrides: o}
}

func f04eLockOnly() *WorldOverrides {
	return &WorldOverrides{Schema: WorldOverridesSchema, LockTimeouts: []LockTimeoutOverride{{Datastore: "ds-001", LockTimeoutMs: 400}}}
}

// f04ePolicy is the F04 rule's emitted override for f04.19 (byte for byte).
func f04ePolicy() *WorldOverrides {
	o := f04eLockOnly()
	o.EdgePolicies = &EdgePolicies{Rule: EdgePolicyRule}
	for _, e := range [][2]string{{"svc-003", "svc-005"}, {"svc-004", "svc-001"}, {"svc-005", "svc-007"}, {"svc-006", "svc-003"},
		{"svc-013", "svc-014"}, {"svc-014", "svc-011"}} {
		o.EdgePolicies.Edges = append(o.EdgePolicies.Edges, EdgePolicy{From: e[0], To: e[1], RetryCount: 0, TimeoutMs: 2010})
	}

	return o
}

func f04eGenerate(t *testing.T, o *WorldOverrides) Bundle {
	t.Helper()
	b, err := Generate(f04eInput(f04eSeed, o))
	if err != nil {
		t.Fatal(err)
	}

	return b
}

// Worlds without edge_policies are byte-identical to the release: the base
// world and the lock_timeouts-only world keep their recorded bundle shas.
func TestF04EdgePolicyAbsentKeepsBundlesByteIdentical(t *testing.T) {
	t.Skip(publicSeedSkip)
	if got := f04eGenerate(t, nil).WorldBundleSHA256; got != f04eBaseBundle {
		t.Fatalf("base world %s, recorded %s", got, f04eBaseBundle)
	}
	if got := f04eGenerate(t, f04eLockOnly()).WorldBundleSHA256; got != f04eLockOnlyBundle {
		t.Fatalf("lock-only world %s, recorded %s", got, f04eLockOnlyBundle)
	}
	raw, err := f04eLockOnly().CanonicalJSON()
	if err != nil || strings.Contains(string(raw), "edge_policies") {
		t.Fatalf("lock-only canonical form %s (%v)", raw, err)
	}
}

// The policy is a sealed world input: part of the bundle sha, recorded in
// world.json, realized in every rendered config, the world edges, the
// amplification model, and never above the generated in-flight bound.
func TestF04EdgePolicySealedAndRealized(t *testing.T) {
	t.Skip(publicSeedSkip)
	o := f04ePolicy()
	b := f04eGenerate(t, o)
	if b.WorldBundleSHA256 != f04ePolicyBundle {
		t.Fatalf("policy world %s, want %s", b.WorldBundleSHA256, f04ePolicyBundle)
	}
	if again := f04eGenerate(t, f04ePolicy()); again.WorldBundleSHA256 != b.WorldBundleSHA256 {
		t.Fatal("the policy world is not deterministic")
	}
	if sha, err := o.CanonicalSHA256(); err != nil || sha != f04ePolicyOverridesSHA {
		t.Fatalf("canonical sha %s (%v), the Python producer's is %s", sha, err, f04ePolicyOverridesSHA)
	}
	base := f04eGenerate(t, f04eLockOnly())
	var w WorldSpec
	if err := json.Unmarshal(b.Files["world.json"], &w); err != nil {
		t.Fatal(err)
	}
	if w.Overrides == nil || w.Overrides.EdgePolicies == nil || len(w.Overrides.EdgePolicies.Edges) != 6 {
		t.Fatalf("world.json does not record the policy: %+v", w.Overrides)
	}
	pol := map[[2]string]bool{}
	for _, e := range o.EdgePolicies.Edges {
		pol[[2]string{e.From, e.To}] = true
	}
	if len(w.Edges) != len(base.World.Edges) {
		t.Fatal("the policy changed the topology")
	}
	for i, e := range w.Edges {
		g := base.World.Edges[i]
		if e.From != g.From || e.To != g.To || e.Kind != g.Kind || e.BackoffMs != g.BackoffMs || e.Parallel != g.Parallel {
			t.Fatalf("edge %d changed beyond retries/timeout: %+v vs %+v", i, e, g)
		}
		want := [2]int{g.RetryCount, g.TimeoutMs}
		if pol[[2]string{e.From, e.To}] {
			want = [2]int{0, 2010}
		}
		if [2]int{e.RetryCount, e.TimeoutMs} != want {
			t.Errorf("%s -> %s: retries %d timeout %d, want %v", e.From, e.To, e.RetryCount, e.TimeoutMs, want)
		}
	}
	// every rendered service config carries the effective values (the runtime reads calls[].retries / timeout_ms)
	for _, s := range b.World.Services {
		var cfg config.Config
		if err := yaml.Unmarshal(b.Files["configs/"+s.Name+".yaml"], &cfg); err != nil {
			t.Fatal(err)
		}
		for _, c := range cfg.Endpoints[0].Calls {
			if c.Kind != "sync" {
				continue
			}
			want := [2]int{1, 1000}
			if pol[[2]string{s.Name, c.Target}] {
				want = [2]int{0, 2010}
			}
			if [2]int{c.Retries.Count, c.TimeoutMs} != want {
				t.Errorf("config %s -> %s: retries %d timeout %d, want %v", s.Name, c.Target, c.Retries.Count, c.TimeoutMs, want)
			}
		}
	}
	amp, err := EvaluateWorldRequestAmplification(b.World)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range amp.Calls {
		if pol[[2]string{c.Caller, c.Target}] != (c.TimeoutMs == 2010) {
			t.Errorf("amplification call %s -> %s timeout %d", c.Caller, c.Target, c.TimeoutMs)
		}
	}
	// the in-flight bound never grows: cap(e) of a policy edge = 2010 = the generated 1000 x 2 + 10
	svcs := make([]string, 0, len(b.World.Services))
	for _, s := range b.World.Services {
		svcs = append(svcs, s.Name)
	}
	with, err1 := MaxInflight(b.World, svcs)
	without, err2 := MaxInflight(base.World, svcs)
	if err1 != nil || err2 != nil || with > without {
		t.Fatalf("MaxInflight with policy %s, without %s (%v %v)", with, without, err1, err2)
	}
}

// Every malformed or excessive policy is refused at generation (never
// clamped), so neither the planner nor factory-run can build such a world.
func TestF04EdgePolicyBounds(t *testing.T) {
	t.Skip(publicSeedSkip)
	base := f04eGenerate(t, f04eLockOnly())
	// an edge outside the lock lane: its callee neither uses ds-001 nor reaches a user of it
	lane := LockLaneServices(base.World, f04eLockOnly().LockTimeouts)
	var outside *EdgeSpec
	for i, e := range base.World.Edges {
		if e.Kind == "sync" && !lane[e.To] {
			outside = &base.World.Edges[i]

			break
		}
	}
	if outside == nil {
		t.Fatal("f04.19 has no edge outside the lock lane (fixture changed)")
	}
	for name, mut := range map[string]func(o *WorldOverrides){
		"wrong rule":            func(o *WorldOverrides) { o.EdgePolicies.Rule = "arena.worldgen.edge-policy.v0" },
		"without lock_timeouts": func(o *WorldOverrides) { o.LockTimeouts = nil },
		"no edges":              func(o *WorldOverrides) { o.EdgePolicies.Edges = nil },
		"not a world edge":      func(o *WorldOverrides) { o.EdgePolicies.Edges[0].To = "svc-016" },
		"outside the lane": func(o *WorldOverrides) {
			o.EdgePolicies.Edges = []EdgePolicy{{From: outside.From, To: outside.To, RetryCount: 0, TimeoutMs: 2010}}
		},
		"retries added": func(o *WorldOverrides) {
			o.EdgePolicies.Edges[0].RetryCount, o.EdgePolicies.Edges[0].TimeoutMs = 2, 1000
		},
		"negative retries":   func(o *WorldOverrides) { o.EdgePolicies.Edges[0].RetryCount = -1 },
		"timeout shortened":  func(o *WorldOverrides) { o.EdgePolicies.Edges[0].TimeoutMs = 999 },
		"timeout above 2010": func(o *WorldOverrides) { o.EdgePolicies.Edges[0].TimeoutMs = 2011 },
		"cap above generated": func(o *WorldOverrides) {
			o.EdgePolicies.Edges[0].RetryCount, o.EdgePolicies.Edges[0].TimeoutMs = 1, 1500
		},
		"no-op entry": func(o *WorldOverrides) {
			o.EdgePolicies.Edges[0].RetryCount, o.EdgePolicies.Edges[0].TimeoutMs = 1, 1000
		},
		"duplicate edge": func(o *WorldOverrides) { o.EdgePolicies.Edges[1] = o.EdgePolicies.Edges[0] },
		"out of order":   func(o *WorldOverrides) { e := o.EdgePolicies.Edges; e[0], e[1] = e[1], e[0] },
		"only edge_policies": func(o *WorldOverrides) {
			o.LockTimeouts = nil
			o.Replicas = []ReplicaOverride{{Service: "svc-016", Replicas: 2}}
		},
	} {
		o := f04ePolicy()
		mut(o)
		if _, err := Generate(f04eInput(f04eSeed, o)); !errors.Is(err, ErrInvalidOverrides) {
			t.Errorf("%s: generated (%v)", name, err)
		}
	}
	// retries lowered without a longer timeout, and a timeout in between, are inside the bounds
	for _, tmo := range []int{1000, 1500, 2010} {
		o := f04ePolicy()
		o.EdgePolicies.Edges[0].TimeoutMs = tmo
		if _, err := Generate(f04eInput(f04eSeed, o)); err != nil {
			t.Errorf("timeout %d refused: %v", tmo, err)
		}
	}
}
