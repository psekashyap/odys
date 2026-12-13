package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/kubectl"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// TestGateBScenariosCarryTheGateBTelemetryPolicy: every scenario the run
// command can build requires all four observation planes, so an episode
// without a metric (or any other) plane can never be a Gate-B dataset.
func TestGateBScenariosCarryTheGateBTelemetryPolicy(t *testing.T) {
	t.Parallel()
	cfg := day5EpisodeConfig()
	crash, redis := actuator.ActuatorPodCrash, actuator.ActuatorRedisLatency
	want := fmt.Sprint(episodeharness.GateBTelemetry().Required)
	for id, faults := range map[episodeharness.ID][]string{
		episodeharness.E1: nil, episodeharness.E2: {crash}, episodeharness.E3: {crash, redis},
		episodeharness.E4: {crash, redis}, episodeharness.E5: {redis},
	} {
		sc, err := buildScenario(id, faults, cfg)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if got := fmt.Sprint(sc.Telemetry.Required); got != want {
			t.Errorf("%s requires %s, want %s", id, got, want)
		}
	}
}

// TestPostgresLockBindsByLogicalDatastore: F-PG-LOCK-CONTENTION is bound for
// an episode by the service and its local datastore slot only, and E3 (two
// overlapping faults, one of them F4) builds from it. A DSN in the targets
// file, or a fixed qualification target, is refused for an episode.
func TestPostgresLockBindsByLogicalDatastore(t *testing.T) {
	t.Parallel()
	cfg := day5EpisodeConfig()
	cfg.Targets["pg/orders"] = live.Target{Kind: provider.KindPostgreSQL, Scope: live.ScopeEpisode, Deployment: "svc-orders", Slot: "d0", Container: "arena-node"}
	cfg.Episode.Faults[actuator.ActuatorPostgresLock] = live.EpisodeFaultBinding{
		Ref: "pg/orders", Service: "svc-orders", Slot: "d0", Params: map[string]int64{"hold_ms": 120000, "lock_rows": 1},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("an F4 episode binding by logical datastore is refused: %v", err)
	}
	sc, err := buildScenario(episodeharness.E3, []string{actuator.ActuatorPostgresLock, actuator.ActuatorRedisLatency}, cfg)
	if err != nil {
		t.Fatalf("E3 with F4: %v", err)
	}
	if sc.Faults[0].Target.Service != "svc-orders" || sc.Faults[0].Target.Slot != "d0" || sc.Faults[0].Target.ProviderKind != provider.KindPostgreSQL {
		t.Fatalf("F4 evaluator target %+v", sc.Faults[0].Target)
	}

	withDSN := day5EpisodeConfig()
	withDSN.Targets["pg/orders"] = live.Target{Kind: provider.KindPostgreSQL, Scope: live.ScopeEpisode, Deployment: "svc-orders", Slot: "d0", Container: "arena-node", PostgresDSNEnv: "ARENA_QUALIFY_PG_DSN"}
	if err := withDSN.Validate(); err == nil {
		t.Fatal("an episode PostgreSQL target carrying a DSN validated")
	}

	fixed := day5EpisodeConfig()
	fixed.Targets["pg/orders"] = live.Target{Kind: provider.KindPostgreSQL, PostgresDSNEnv: "ARENA_QUALIFY_PG_DSN"}
	fixed.Episode.Faults[actuator.ActuatorPostgresLock] = live.EpisodeFaultBinding{
		Ref: "pg/orders", Service: "svc-orders", Params: map[string]int64{"hold_ms": 120000, "lock_rows": 1},
	}
	if err := fixed.Validate(); err == nil {
		t.Fatal("F4 bound to a fixed qualification target validated for an episode")
	}
}

// TestProviderActuatorsAreNameableButGatedForGateB: the three provider
// actuators start IMPLEMENTED_UNVERIFIED, are nameable by a scenario with
// their declared parameters, may be bound only to an episode target of the
// right grammar, and are admitted only once QUALIFIED by a receipt (pinned by
// the registry and harness admission tests).
func TestProviderActuatorsAreNameableButGatedForGateB(t *testing.T) {
	t.Parallel()
	params := map[string]map[string]int64{
		actuator.ActuatorKafkaConsumerSlowdown:  {"partition": -1},
		actuator.ActuatorRabbitConsumerSlowdown: {"delay_ms": 100},
		actuator.ActuatorMinIOLatency:           {"latency_ms": 100},
	}
	good := map[provider.Kind]live.Target{
		actuator.KindKafka:    {Scope: live.ScopeEpisode, Deployment: "svc-orders", Container: "arena-node", Topic: "orders-events"},
		actuator.KindRabbitMQ: {Scope: live.ScopeEpisode, Deployment: "svc-orders", Container: "arena-node", Slot: "q0"},
		actuator.KindMinIO:    {Scope: live.ScopeEpisode, Deployment: "svc-orders", Container: "arena-node", Slot: "d0"},
	}
	bad := map[provider.Kind]live.Target{
		actuator.KindKafka:    {Scope: live.ScopeEpisode, Deployment: "svc-orders", Container: "arena-node"},
		actuator.KindRabbitMQ: {Scope: live.ScopeEpisode, Deployment: "svc-orders", Container: "arena-node", Slot: "d0"},
		actuator.KindMinIO:    {Scope: live.ScopeEpisode, Deployment: "svc-orders", Container: "arena-node", Slot: "q0", Topic: "t"},
	}
	for _, r := range actuator.UnverifiedRegistrations() {
		id, kind := r.Definition.ID, r.Definition.Requirements.Provider
		if r.Descriptor().Qualification != "IMPLEMENTED_UNVERIFIED" {
			t.Fatalf("%s is %s", id, r.Descriptor().Qualification)
		}
		if _, err := episodeharness.NewE2(episodeharness.FaultChoice{
			FaultID: id, Target: cfgTarget(kind), Params: params[id],
		}); err != nil {
			t.Errorf("%s: scenario with declared params refused: %v", id, err)
		}
		if _, err := episodeharness.NewE2(episodeharness.FaultChoice{
			FaultID: id, Target: cfgTarget(kind), Params: map[string]int64{},
		}); !errors.Is(err, episodeharness.ErrInvalidScenario) {
			t.Errorf("%s: scenario without params accepted (%v)", id, err)
		}
		c := day5EpisodeConfig()
		c.Episode = nil
		g := good[kind]
		g.Kind = kind
		c.Targets = map[provider.Ref]live.Target{"cp4b/x": g}
		if err := c.Validate(); err != nil {
			t.Errorf("%s: a well-formed episode-scoped %s target refused: %v", id, kind, err)
		}
		b := bad[kind]
		b.Kind = kind
		c.Targets = map[provider.Ref]live.Target{"cp4b/x": b}
		if err := c.Validate(); err == nil {
			t.Errorf("%s: a malformed episode-scoped %s target validated", id, kind)
		}
	}
}

func cfgTarget(kind provider.Kind) evaluator.FaultTarget {
	return evaluator.FaultTarget{Service: "svc-orders", ProviderKind: kind, ProviderRef: "cp4b/x"}
}

// TestWorldBinderBindsTheResolverToTheMaterializedWorld: the binder passes
// the episode namespace and the private call slots through, the bound
// resolver resolves an episode target into that namespace only, and a
// resolver bound to one world refuses another.
func TestWorldBinderBindsTheResolverToTheMaterializedWorld(t *testing.T) {
	t.Parallel()
	r, err := live.NewResolver(day5EpisodeConfig(), live.Deps{
		Kubectl: kubectl.ExecRunner{Binary: "/nonexistent/kubectl", ContextName: "kind-test", RequireExplicitContext: true},
		Now:     time.Now,
		Sleep:   func(context.Context, time.Duration) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Resolve(context.Background(), "kubernetes/svc-orders"); err == nil {
		t.Fatal("an episode target resolved before any world was bound")
	}

	bind := worldBinder(r)
	world := episodeharness.World{Slots: map[string]config.SlotGroundTruth{
		"svc-front":  {Calls: map[string]string{"c0": "svc-orders", "c1": "queue:events"}, Routes: map[string][]string{"r0": {"svc-cart", "svc-orders"}}},
		"svc-orders": {Calls: map[string]string{}},
	}}
	if err := bind("arena-ep-bind", world); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if err := bind("arena-ep-bind", world); err != nil {
		t.Fatalf("re-binding the same world: %v", err)
	}
	// the routing slots are passed through: the same world without them is another world
	noRoutes := episodeharness.World{Slots: map[string]config.SlotGroundTruth{
		"svc-front":  {Calls: map[string]string{"c0": "svc-orders", "c1": "queue:events"}},
		"svc-orders": {Calls: map[string]string{}},
	}}
	if err := bind("arena-ep-bind", noRoutes); !errors.Is(err, live.ErrEpisodeBinding) {
		t.Fatalf("the binder dropped the routing slots: %v", err)
	}
	if err := bind("arena-ep-other", world); !errors.Is(err, live.ErrEpisodeBinding) {
		t.Fatalf("binding a second world: %v", err)
	}
	// The kube handle resolves without contacting the cluster; any later use
	// addresses the bound namespace (exercised in internal/fault/live).
	if _, err := r.Resolve(context.Background(), "kubernetes/svc-orders"); err != nil {
		t.Fatalf("resolve after binding: %v", err)
	}

	var out bytes.Buffer
	reportResolutions(&out, []live.Resolution{{Ref: "kubernetes/svc-orders", Key: "ep-bind/F-POD-CRASH", Namespace: "arena-ep-bind",
		Service: "svc-orders", Pod: "svc-orders-7d9f", PodUID: "uid-1", Candidates: 1}})
	if got := out.String(); got != "resolved\tep-bind/F-POD-CRASH\tkubernetes/svc-orders\tarena-ep-bind/svc-orders\tsvc-orders-7d9f\tuid-1\tcandidates=1\tdatastore=\n" {
		t.Fatalf("resolution report %q", got)
	}
}

// TestGateBRequiresTheCurrentGenerationConfigVersion (F4 test 18): the world
// generation semantics changed (runtime control, contention workload in v2;
// request-amplification feasibility in v3; the explicit deterministic
// healthy load profile in v4, Factory-v4), so a Gate-B world labelled with
// a historical generation_config_version (v1, v2, v3) is refused, and a v4
// world must name its load profile explicitly. world_schema_version is
// unchanged (v1): v4 adds only the optional load_profile record, which the
// generation config version already identifies.
func TestGateBRequiresTheCurrentGenerationConfigVersion(t *testing.T) {
	t.Parallel()
	if worldgen.GenerationConfigVersion != "v4" {
		t.Fatalf("generation config version %q", worldgen.GenerationConfigVersion)
	}
	cfg := day5EpisodeConfig()
	if cfg.Episode.World.WorldSchemaVersion != "v1" {
		t.Fatalf("world schema version %q; the schema did not change", cfg.Episode.World.WorldSchemaVersion)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a v4 Gate-B world is refused: %v", err)
	}
	for _, historical := range []string{"v1", "v2", "v3"} {
		cfg := day5EpisodeConfig()
		cfg.Episode.World.GenerationConfigVersion = historical
		if err := cfg.Validate(); err == nil {
			t.Fatalf("a Gate-B world claiming the historical %s generation semantics validated", historical)
		}
	}
	for _, profile := range []string{"", "HIGH_SAFE", "healthy_normal"} {
		cfg := day5EpisodeConfig()
		cfg.Episode.World.LoadProfile = profile
		if err := cfg.Validate(); err == nil {
			t.Fatalf("a Gate-B world with load profile %q validated", profile)
		}
	}
}
