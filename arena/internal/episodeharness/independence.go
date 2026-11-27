package episodeharness

import (
	"fmt"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/config"
)

// ErrIndependenceUnproven reports an INDEPENDENT compound whose targets the
// materialized world's own dependency graph does not prove independent. It
// is raised before anything is injected (F1-10).
var ErrIndependenceUnproven = fmt.Errorf("%w: compound independence is not proven by the world's dependency graph", ErrRunner)

// dependencyGraph is the materialized world's downstream graph, built from
// the private per-service slot mapping (evaluator material only): a service
// reaches its callees, routed targets, datastores and the queues it
// publishes to; a queue reaches its consumers.
type dependencyGraph map[string][]string

func serviceNode(s string) string   { return "service:" + s }
func datastoreNode(d string) string { return "datastore:" + d }
func queueNode(q string) string     { return "queue:" + q }

// callNode is the node one call slot targets: a service, or a queue for an
// async publish.
func callNode(target string) string {
	if q, ok := strings.CutPrefix(target, "queue:"); ok {
		return queueNode(q)
	}

	return serviceNode(target)
}

func newDependencyGraph(slots map[string]config.SlotGroundTruth) dependencyGraph {
	g := dependencyGraph{}
	edge := func(from, to string) { g[from] = append(g[from], to) }
	for svc, s := range slots {
		from := serviceNode(svc)
		published := map[string]bool{}
		for _, target := range s.Calls {
			edge(from, callNode(target))
			if q, ok := strings.CutPrefix(target, "queue:"); ok {
				published[q] = true
			}
		}
		for _, targets := range s.Routes {
			for _, target := range targets {
				edge(from, serviceNode(target))
			}
		}
		for _, ds := range s.Datastores {
			edge(from, datastoreNode(ds))
		}
		for _, q := range s.Queues {
			if published[q] {
				edge(from, queueNode(q))
			} else {
				// A queue slot the service does not publish to is one it
				// consumes: the queue's backlog is the service's input.
				edge(queueNode(q), from)
			}
		}
	}

	return g
}

// reach is every node downstream of the roots, the roots included.
func (g dependencyGraph) reach(roots ...string) map[string]bool {
	seen := map[string]bool{}
	stack := append([]string(nil), roots...)
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[n] {
			continue
		}
		seen[n] = true
		stack = append(stack, g[n]...)
	}

	return seen
}

// faultRoots are the graph nodes one fault acts on: its target service and
// the resource its service-local slot names in the materialized world (the
// effective resource, whatever the provider ref is called).
func faultRoots(slots map[string]config.SlotGroundTruth, f FaultChoice) ([]string, error) {
	svc, ok := slots[f.Target.Service]
	if !ok {
		return nil, fmt.Errorf("fault %s targets service %q, which the world does not map", f.FaultID, f.Target.Service)
	}
	roots := []string{serviceNode(f.Target.Service)}
	slot := f.Target.Slot
	if slot == "" {
		return roots, nil
	}
	var (
		node  string
		found bool
	)
	switch slot[0] {
	case 'c':
		var target string
		if target, found = svc.Calls[slot]; found {
			node = callNode(target)
		}
	case 'd':
		var ds string
		if ds, found = svc.Datastores[slot]; found {
			node = datastoreNode(ds)
		}
	case 'q':
		var q string
		if q, found = svc.Queues[slot]; found {
			node = queueNode(q)
		}
	}
	if !found {
		return nil, fmt.Errorf("fault %s targets slot %s of %s, which the world does not map", f.FaultID, slot, f.Target.Service)
	}

	return append(roots, node), nil
}

// proveIndependent proves, from the materialized world's dependency graph,
// that the faults of an INDEPENDENT compound cannot alter each other's
// exposure: the downstream closures of their targets are disjoint. That
// rules out a direct or transitive caller/callee path between the targeted
// paths, a shared downstream service, datastore or queue, and one effective
// resource reached under two different provider refs. Anything the graph
// cannot resolve is unproven. The proof is evaluator material only: it is
// never Brain-visible.
func proveIndependent(slots map[string]config.SlotGroundTruth, faults []FaultChoice) error {
	if len(slots) == 0 {
		return fmt.Errorf("%w: the world carries no dependency graph", ErrIndependenceUnproven)
	}
	g := newDependencyGraph(slots)
	closures := make([]map[string]bool, 0, len(faults))
	for _, f := range faults {
		roots, err := faultRoots(slots, f)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrIndependenceUnproven, err)
		}
		closures = append(closures, g.reach(roots...))
	}
	for i := range closures {
		for j := i + 1; j < len(closures); j++ {
			var shared []string
			for n := range closures[i] {
				if closures[j][n] {
					shared = append(shared, n)
				}
			}
			if len(shared) > 0 {
				sort.Strings(shared)

				return fmt.Errorf("%w: %s and %s both reach %s", ErrIndependenceUnproven,
					faults[i].FaultID, faults[j].FaultID, strings.Join(shared, ", "))
			}
		}
	}

	return nil
}
