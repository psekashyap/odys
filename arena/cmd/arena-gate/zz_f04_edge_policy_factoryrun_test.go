package main

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// F04 edge-policy release candidate, executor handoff: the world the F04
// rule selects on the lab (f04.19 of odys-factory/5e5e0005/F04, the lab's
// world block) regenerated with the rule's world_overrides, bound exactly as
// planner.write_inputs binds an F04 E2 episode.
const f04ePolicyBundle = "78c70ade6d85d2437a9b88af9cfb99358e6c94ea1537097071c4ed40fafb0dda"

func f04eOverrides() *worldgen.WorldOverrides {
	o := &worldgen.WorldOverrides{Schema: worldgen.WorldOverridesSchema,
		LockTimeouts: []worldgen.LockTimeoutOverride{{Datastore: "ds-001", LockTimeoutMs: 400}},
		EdgePolicies: &worldgen.EdgePolicies{Rule: worldgen.EdgePolicyRule}}
	for _, e := range [][2]string{{"svc-003", "svc-005"}, {"svc-004", "svc-001"}, {"svc-005", "svc-007"}, {"svc-006", "svc-003"},
		{"svc-013", "svc-014"}, {"svc-014", "svc-011"}} {
		o.EdgePolicies.Edges = append(o.EdgePolicies.Edges, worldgen.EdgePolicy{From: e[0], To: e[1], RetryCount: 0, TimeoutMs: 2010})
	}

	return o
}

func f04eConfig(o *worldgen.WorldOverrides) live.Config {
	return live.Config{
		Targets: map[provider.Ref]live.Target{
			"target/svc-001": {Kind: provider.KindPostgreSQL, Scope: live.ScopeEpisode, Deployment: "svc-001", Container: "arena-node", Slot: "d0"},
		},
		Episode: &live.EpisodeConfig{
			World: live.EpisodeWorld{
				Seed: 8648443007283873584, Regime: "small_sparse", GeneratorSHA: "c4328fd56fb87f304e30cab39689504cfb269969",
				WorldSchemaVersion: "v1", GenerationConfigVersion: "v4", LoadProfile: "HEALTHY_LOW", ProfileName: "kind-local",
				ArenaImageRepository: "localhost/arena-runtime",
				ArenaImageDigest:     "sha256:c102c6eb847253c17a2919bea5303c5df7d838c99d2012c84023022f14dfb709",
				ClusterCPUMilli:      12000, ClusterMemoryMiB: 48128, ClusterPods: 165,
				WorldOverrides: o,
			},
			Faults: map[string]live.EpisodeFaultBinding{
				actuator.ActuatorPostgresLock: {Ref: "target/svc-001", Service: "svc-001", Slot: "d0",
					Params: map[string]int64{"hold_ms": 240000, "lock_rows": 1}},
			},
		},
	}
}

// The regenerated world with the edge policy passes every factory-run F04
// check (approval, parameters, provider presence, boundedLockLane incl. the
// no-retry-on-the-lock-path check, timeline). Without the policy, or with an
// excessive policy, it is refused before any cluster call beyond the
// read-only cluster-identity lookup.
func TestF04EdgePolicyHandoffFactoryRunAdmitsAndRefuses(t *testing.T) {
	approval := map[string]string{EnvFactoryF04BoundedLockApproval: "operator.alice"}
	cfg := f04eConfig(f04eOverrides())
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config: %v", err)
	}
	if got := worldBundleOf(t, cfg); got != f04ePolicyBundle {
		t.Fatalf("regenerated world %s, the planner's is %s", got, f04ePolicyBundle)
	}
	// factory-run's own admission sequence between the world and ADMITTED (runFactoryEpisode): the scenario from the
	// bindings, the regenerated world, every fault / F04 lane / relation check, and the timeline under the 3600 s run
	sc, err := buildScenario("E2", []string{actuator.ActuatorPostgresLock}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		t.Fatal(err)
	}
	if p := append(factoryFaultProblems(sc, bundle.World), factoryRelationProblems(sc, bundle.World)...); len(p) > 0 {
		t.Fatalf("F04 admission refused the policy world: %v", p)
	}
	bound := factoryTimeline(sc) + cleanupTimeout
	if bound > time.Hour {
		t.Fatalf("timeline %s above the 3600 s run", bound)
	}
	// and the real command path: with the declared maximum run one second below that bound, factory-run passes every
	// check before it (approval, build, resolver, world sha, F04 lane) and refuses at the timeline, the last check before
	// ADMITTED, so nothing is executed in this offline test
	short := map[string]string{EnvFactoryF04BoundedLockApproval: "operator.alice", EnvFactoryMaxRunSeconds: strconv.Itoa(int(bound/time.Second) - 1)}
	d, k, _ := factoryRunDeps(t, cfg, short)
	code, out, errOut := invoke(t, d, "factory-run", "E2", "ep-f04e-1", "7", actuator.ActuatorPostgresLock)
	if code != exitUsage || out != "" || !strings.Contains(errOut, "the fault timeline, recovery and cleanup need") {
		t.Fatalf("the policy world did not reach the last admission check: exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	for _, c := range k.calls {
		if strings.Join(c, " ") != "get namespace kube-system -o jsonpath={.metadata.uid}" {
			t.Fatalf("a non-read-only kubectl call: %v", c)
		}
	}

	// the same world with lock_timeouts only: a caller retry re-enters the wait -> refused by the lane
	lockOnly := f04eOverrides()
	lockOnly.EdgePolicies = nil
	c2 := f04eConfig(lockOnly)
	d2, k2, called2 := factoryRunDeps(t, c2, approval)
	code, out, errOut = invoke(t, d2, "factory-run", "E2", "ep-f04e-2", "7", actuator.ActuatorPostgresLock)
	if code != exitUsage || out != "" || !strings.Contains(errOut, "retries 1 time(s) on a path to the locked datastore") || len(k2.calls) > 1 {
		t.Fatalf("lock-only: exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if !*called2 {
		t.Fatal("the lock-only refusal came before the world was generated")
	}

	// excessive / malformed policies never generate a world (worldgen refuses; nothing is clamped)
	for name, mut := range map[string]func(o *worldgen.WorldOverrides){
		"timeout above the cap": func(o *worldgen.WorldOverrides) { o.EdgePolicies.Edges[0].TimeoutMs = 2011 },
		"retries added":         func(o *worldgen.WorldOverrides) { o.EdgePolicies.Edges[0].RetryCount = 2 },
		"one retry, longer wait": func(o *worldgen.WorldOverrides) {
			o.EdgePolicies.Edges[0].RetryCount, o.EdgePolicies.Edges[0].TimeoutMs = 1, 1500
		},
		"edge outside the lane": func(o *worldgen.WorldOverrides) {
			o.EdgePolicies.Edges[0].From, o.EdgePolicies.Edges[0].To = "svc-000", "svc-999"
		},
		"wrong rule": func(o *worldgen.WorldOverrides) { o.EdgePolicies.Rule = "edge-policy.v0" },
	} {
		o := f04eOverrides()
		mut(o)
		c3 := f04eConfig(o)
		d3, k3, _ := factoryRunDeps(t, f04eConfig(f04eOverrides()), approval) // expectation = the valid world's sha
		d3.resolver = func(getenv func(string) string) (*live.Resolver, error) {
			return live.NewResolver(c3, live.Deps{Kubectl: k3, Now: time.Now, Getenv: getenv,
				Sleep: func(context.Context, time.Duration) error { return nil }})
		}
		code, out, errOut := invoke(t, d3, "factory-run", "E2", "ep-f04e-3", "7", actuator.ActuatorPostgresLock)
		if code != exitUsage || out != "" || !strings.Contains(errOut, "invalid world overrides") || len(k3.calls) > 1 {
			t.Errorf("%s: exit=%d stdout=%q stderr=%q", name, code, out, errOut)
		}
	}

	// without the operator approval F04 stays refused, edge policy or not
	d4, k4, called4 := factoryRunDeps(t, cfg, nil)
	if code, _, errOut := invoke(t, d4, "factory-run", "E2", "ep-f04e-4", "7", actuator.ActuatorPostgresLock); code != exitUsage ||
		!strings.Contains(errOut, "bounded-lock lane") || *called4 || len(k4.calls) != 0 {
		t.Fatalf("no approval: exit=%d stderr=%q", code, errOut)
	}

	// a misspelled policy field is not silently ignored by the executor's strict live-config decoder
	if _, err := live.LoadConfig(strings.NewReader(`{"targets":{},"qualify":{},"episode":{"world":{"world_overrides":` +
		`{"schema":"arena.worldgen.world-overrides.v1","lock_timeouts":[{"datastore":"ds-001","lock_timeout_ms":400}],` +
		`"edge_policy":{"rule":"arena.worldgen.edge-policy.bounded-lock.v1","edges":[]}}},"faults":{}}}`)); err == nil ||
		!strings.Contains(err.Error(), "edge_policy") {
		t.Fatalf("a misspelled edge_policies field was accepted: %v", err)
	}
}
