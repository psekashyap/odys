package live

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/remediationaudit"
)

// An ODYS remediation of an episode target acts on the bound episode
// namespace and the target's deployment; an episode PostgreSQL target is the
// world PostgreSQL datastore its slot resolves to. Nothing is named before
// the episode is bound, or for an unknown ref.
func TestRemediationTargetNamesTheEpisodeWorkload(t *testing.T) {
	cfg := episodeTargets()
	cfg.Targets["ep/orders-db"] = Target{Kind: provider.KindPostgreSQL, Scope: ScopeEpisode, Deployment: "svc-orders", Container: epContainer, Slot: "d0"}
	g := newEpRig(t, cfg)
	if _, ok := g.r.RemediationTarget("ep/orders-latency"); ok {
		t.Fatal("named a target before the episode was bound")
	}
	w := g.c.world()
	w.Datastores = map[string]map[string]string{"svc-orders": {"d0": "pg-orders"}}
	w.ContentionReachable = map[string]bool{"pg-orders": true}
	if err := g.r.BindEpisode(w); err != nil {
		t.Fatal(err)
	}
	for ref, want := range map[provider.Ref]remediationaudit.Target{
		"ep/orders-latency": {Namespace: epNS, Workload: "svc-orders"},
		"ep/front-pods":     {Namespace: epNS, Workload: "svc-front"},
		"ep/orders-db":      {Namespace: epNS, Workload: "pg-orders", Postgres: true},
	} {
		if got, ok := g.r.RemediationTarget(ref); !ok || got != want {
			t.Errorf("%s: %+v %v, want %+v", ref, got, ok, want)
		}
	}
	if _, ok := g.r.RemediationTarget("ep/unknown"); ok {
		t.Fatal("named an unknown ref")
	}
}
