package worldgen

import (
	"fmt"
	"sort"
)

// GenerationConfigVersion is the version of the generation configuration
// semantics this generator implements. v2: every arena-node service carries
// the runtime control capability, and every PostgreSQL-backed request also
// updates the datastore's contention row. v3: the emitted topology is
// executable under the request amplification contract -- forward-skip sync
// edges are pruned (or generation fails closed) until every per-hop
// timeout, admission bound and serialized consumer holds at 1 RPS with
// arrival multiplicity and runtime overhead (D6-RC-01/02/03); and a world
// generated with the trace plane renders a trace sink sized to retain its
// whole observation window through readback, or fails closed (D6-TR-01).
// v4 (Factory-v4): the world's traffic is the explicit, deterministic
// healthy load profile of GenerationInput.LoadProfile (required) rather
// than a PRNG draw, its rate derived from the world's own safe execution
// peak (LoadTargetDerivation) and recorded in the world; a profile the
// world cannot realize as a distinct safe tier, or whose pressure its
// topology cannot carry, is recorded INELIGIBLE with its reason and runs
// only the executable-floor traffic (never a Factory-v4 workload); and
// provider selection hashes only the
// topology identity tuple (selectionIdentity), so the profile never
// perturbs topology or provider realization.
//
// Generate refuses any other label: a world is always labelled with the
// semantics that actually produced it. Historical v1, v2 and v3 worlds are
// reproducible only from their own generator revision.
const GenerationConfigVersion = "v4"

// validGenerationConfigVersion refuses a generation config version other
// than the one this generator implements.
func validGenerationConfigVersion(v string) error {
	if v != GenerationConfigVersion {
		return fmt.Errorf("generation_config_version must be %s (the generation semantics of this generator), got %q",
			GenerationConfigVersion, v)
	}

	return nil
}

// ContentionReachable reports, for every PostgreSQL datastore of the world,
// whether at least one structurally viable path of the world's own admitted
// traffic reaches a service that updates that datastore's contention row
// through its ordinary workload. It is a static eligibility check only: it
// states no rate, count or timing, and a datastore that is reachable may
// still see no operation in a given live episode. Whether a fault's effect
// occurred is decided only by the live episode's passive runtime evidence.
//
// A path counts only when every step of it always executes for an admitted
// request, so the check is conservative:
//
//   - it is rooted only in the traffic profile's entry services, and only
//     when the effective traffic rate admits any request at all (no
//     qualification probe, operator traffic or test helper is a root);
//   - a user of the datastore is a service whose primary datastore it is,
//     since only that datastore carries the endpoint's unconditional
//     query-then-update operations (buildServiceConfig);
//   - it follows required synchronous calls, except a cache-aside origin
//     call (skipped on a cache hit), and front-door round-robin routes (a
//     required route: every target receives one request in each rotation);
//   - optional calls (skipped under degraded admission) and asynchronous
//     publishes (the F4 episode needs a synchronous workload) are never
//     followed;
//   - it never continues past a user of the same datastore: that user's own
//     update is the one that would wait behind the held lock, so nothing
//     downstream of it is certain to run;
//   - a service on a call cycle neither establishes nor forwards
//     reachability unless it is itself an entry service: a cyclic request
//     recurses until a timeout cancels it, which the generator never emits
//     and which is not a viable workload path.
//
// It is evaluator-class world material: it is never Brain-visible.
func ContentionReachable(w WorldSpec, effectiveMilliRPS int64) map[string]bool {
	out := map[string]bool{}
	arcs := workloadArcs(w)
	cyclic := servicesOnCycles(w, arcs)

	for _, ds := range w.Datastores {
		if ds.Kind != "postgres" {
			continue
		}
		out[ds.Name] = false
		if effectiveMilliRPS < 1 {
			continue
		}
		users := map[string]bool{}
		for _, s := range w.Services {
			if len(s.Datastores) > 0 && s.Datastores[0] == ds.Name {
				users[s.Name] = true
			}
		}
		out[ds.Name] = reachesUser(w, arcs, cyclic, users)
	}

	return out
}

// workloadArcs are the caller -> callee steps every admitted request always
// takes: required, non-cache-gated synchronous calls and front-door
// round-robin routes. Each target is listed once per caller, sorted.
func workloadArcs(w WorldSpec) map[string][]string {
	gated := map[[2]string]bool{}
	for _, m := range w.MotifInstances {
		if m.Kind == "CacheAside" && len(m.Actors) == 2 {
			gated[[2]string{m.Actors[0], m.Actors[1]}] = true
		}
	}

	set := map[string]map[string]bool{}
	add := func(from, to string) {
		if set[from] == nil {
			set[from] = map[string]bool{}
		}
		set[from][to] = true
	}
	for _, e := range w.Edges {
		if e.Kind == "sync" && e.Required && !gated[[2]string{e.From, e.To}] {
			add(e.From, e.To)
		}
	}
	routed := map[string]bool{}
	for _, m := range w.MotifInstances {
		// buildServiceConfig routes a front door by its first FrontDoor
		// motif only.
		if m.Kind != "FrontDoor" || len(m.Actors) < 3 || routed[m.Actors[0]] {
			continue
		}
		routed[m.Actors[0]] = true
		for _, to := range m.Actors[1:] {
			add(m.Actors[0], to)
		}
	}

	arcs := make(map[string][]string, len(set))
	for from, tos := range set {
		for to := range tos {
			arcs[from] = append(arcs[from], to)
		}
		sort.Strings(arcs[from])
	}

	return arcs
}

// servicesOnCycles are the services that can reach themselves along arcs.
func servicesOnCycles(w WorldSpec, arcs map[string][]string) map[string]bool {
	cyclic := map[string]bool{}
	for _, s := range w.Services {
		seen := map[string]bool{}
		stack := append([]string(nil), arcs[s.Name]...)
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if cur == s.Name {
				cyclic[s.Name] = true

				break
			}
			if seen[cur] {
				continue
			}
			seen[cur] = true
			stack = append(stack, arcs[cur]...)
		}
	}

	return cyclic
}

// reachesUser walks the arcs from the entry services and reports whether a
// user is reached, never continuing past a user or through a cycle.
func reachesUser(w WorldSpec, arcs map[string][]string, cyclic, users map[string]bool) bool {
	seen := map[string]bool{}
	var queue []string
	for _, e := range w.Traffic.EntryServices {
		if !seen[e] {
			seen[e] = true
			queue = append(queue, e)
		}
	}
	entry := map[string]bool{}
	for _, e := range queue {
		entry[e] = true
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cyclic[cur] && !entry[cur] {
			continue
		}
		if users[cur] {
			return true
		}
		if cyclic[cur] {
			continue
		}
		for _, to := range arcs[cur] {
			if !seen[to] {
				seen[to] = true
				queue = append(queue, to)
			}
		}
	}

	return false
}
