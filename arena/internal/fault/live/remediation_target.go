package live

import (
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/remediationaudit"
)

// RemediationTarget names what an ODYS remediation of ref's fault target
// acts on (episodeharness.RemediationTargeter): the target's namespace -- the
// bound episode namespace for an episode-scoped target -- and its workload
// (the deployment). An episode PostgreSQL target is the world's PostgreSQL
// datastore the target's slot resolves to, so pg_terminate on the world
// PostgreSQL designates it. It reads configuration and the binding only and
// never touches the cluster; a target it cannot name is not attributable.
func (r *Resolver) RemediationTarget(ref provider.Ref) (remediationaudit.Target, bool) {
	t, ok := r.cfg.Targets[ref]
	if !ok {
		return remediationaudit.Target{}, false
	}
	ns := t.Namespace
	ep := r.boundEpisode()
	if t.Scope == ScopeEpisode {
		if ep == nil {
			return remediationaudit.Target{}, false
		}
		ns = ep.namespace
	}
	if t.Kind == provider.KindPostgreSQL {
		if t.Scope != ScopeEpisode {
			return remediationaudit.Target{}, false
		}
		ds, ok := ep.datastores[t.Deployment][t.Slot]
		if !ok || ns == "" {
			return remediationaudit.Target{}, false
		}

		return remediationaudit.Target{Namespace: ns, Workload: ds, Postgres: true}, true
	}
	if ns == "" || t.Deployment == "" {
		return remediationaudit.Target{}, false
	}

	return remediationaudit.Target{Namespace: ns, Workload: t.Deployment}, true
}
