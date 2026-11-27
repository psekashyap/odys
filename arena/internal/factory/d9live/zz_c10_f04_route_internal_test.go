package d9live

import (
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// F04-ROUTE-1 (C10): a PostgreSQL episode target runs only over the
// approved loopback port-forward route in a single-fault, single-root slot;
// without it arena-gate would dial the datastore's ClusterIP, which needs
// the forbidden host route. The refusal is fail closed and happens before
// the run directory exists.
func TestC10PostgresEpisodeNeedsTheApprovedRoute(t *testing.T) {
	pg := launchRoot{Actuator: "F-PG-LOCK-CONTENTION", Kind: "postgresql", Service: "svc-001", Slot: "d0"}
	on := &StageRunner{L: &Launcher{Cfg: RunConfig{EpisodePGRoute: EpisodePGRoutePortForward}}}
	off := &StageRunner{L: &Launcher{Cfg: RunConfig{}}}
	one := launchConfig{Roots: []launchRoot{pg}}
	if err := checkEpisodePGRoute(one, on.optIns(faultPlan("F-PG-LOCK-CONTENTION"), "postgresql")); err != nil {
		t.Fatalf("approved single-root PostgreSQL episode refused: %v", err)
	}
	two := launchConfig{Roots: []launchRoot{pg, {Actuator: "F-REDIS-LATENCY", Kind: "redis", Service: "svc-002"}}}
	for name, c := range map[string]struct {
		lc  launchConfig
		opt episodeOptIns
	}{
		"route not approved":        {one, off.optIns(faultPlan("F-PG-LOCK-CONTENTION"), "postgresql")},
		"two roots, route approved": {two, on.optIns(production.SlotPlan{FaultIDs: []string{"F-PG-LOCK-CONTENTION", "F-REDIS-LATENCY"}}, "")},
		"two roots, no route":       {two, off.optIns(production.SlotPlan{FaultIDs: []string{"F-PG-LOCK-CONTENTION", "F-REDIS-LATENCY"}}, "")},
		"route forged to another":   {one, episodeOptIns{PGRoute: "hostroute"}},
	} {
		if err := checkEpisodePGRoute(c.lc, c.opt); err == nil || !strings.Contains(err.Error(), "episode_pg_route") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// Episodes without a PostgreSQL target are unaffected.
	for _, k := range []string{"redis", "workload_control", "kubernetes", "kafka", "minio", "rabbitmq"} {
		if err := checkEpisodePGRoute(launchConfig{Roots: []launchRoot{{Kind: k}}}, episodeOptIns{}); err != nil {
			t.Fatalf("%s: %v", k, err)
		}
	}
	if err := checkEpisodePGRoute(launchConfig{}, episodeOptIns{}); err != nil {
		t.Fatalf("healthy episode: %v", err)
	}
}

// The pilot scope refuses, at build, an authority admitting the PostgreSQL
// family without an approved route; the Gate-A-only and check scopes, a
// configured route, or an authority not admitting it pass.
func TestC10PilotWithPostgresNeedsTheRouteAtBuild(t *testing.T) {
	admit := production.PilotAuthority{Actuators: []production.ActuatorFamily{{ActuatorID: "F-PG-LOCK-CONTENTION", PilotAdmitted: true}}}
	not := production.PilotAuthority{Actuators: []production.ActuatorFamily{{ActuatorID: "F-PG-LOCK-CONTENTION", PilotAdmitted: false}}}
	if err := checkPilotPGRoute(ScopePilot, RunConfig{}, admit); err == nil {
		t.Fatal("a pilot admitting F04 without a route passed")
	}
	for name, c := range map[string]struct {
		scope Scope
		cfg   RunConfig
		a     production.PilotAuthority
	}{
		"route approved":   {ScopePilot, RunConfig{EpisodePGRoute: EpisodePGRoutePortForward}, admit},
		"gate-a only":      {ScopeGateA, RunConfig{}, admit},
		"check":            {ScopeCheck, RunConfig{}, admit},
		"F04 not admitted": {ScopePilot, RunConfig{}, not},
	} {
		if err := checkPilotPGRoute(c.scope, c.cfg, c.a); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
