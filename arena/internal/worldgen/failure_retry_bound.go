package worldgen

import (
	"fmt"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/config"
)

// Failure-retry bound (release candidate Path A, DC-1 pre-injection gate).
//
// FailureRetryBound is an upper bound K on how many times a failure at
// any of the named services can make one healthy execution of any service
// run, under the runtime's retry rules, over the arena-node configs the
// world actually deploys (runtimeConfigsForWorld):
//
//   - a sync call retries at most its configured count (downstream.Client:
//     a count outside [0, config.MaxRetryCount] runs once);
//   - DBLV-001: a call made inside a retry subtree is attempted once, so
//     along one sync path the retries ADD: a service reached through sync
//     edges e1..ek from a request root executes at most 1 + r1 + ... + rk
//     times per root execution, and every service under it no more;
//   - a front-door route never retries (server.executeRouting);
//   - a queue consumer redelivers at most OnError.Retry times and its
//     redeliveries are retry subtrees, but its first attempt is a NEW root:
//     the retry mark does not cross a queue, so a record published inside
//     a retry subtree is consumed with full retries again. Across an async
//     hop the per-segment bounds therefore MULTIPLY: records published =
//     executions of the producer, each consumed at most 1 + rc + (sync
//     retries below the consumer) times.
//
// Only an edge whose callee subtree contains a failing service retries,
// and a retry re-executes no more than that subtree, so the bound over
// the request paths that END at a failing service bounds every service's
// executions. K is the maximum over those paths of the product, over the
// path's segments (a request root or queue consumer, then sync edges), of
// (1 + consumer redeliveries + the segment's sync retries). A path is
// followed back to a traffic entry, a service with no caller, or a
// consumer whose queue has no publisher, whichever comes first; following
// a path further can only raise K. A cycle, an unknown service or a bound
// above MaxFailureRetryBound is an error (fail closed).
//
// It is a steady per-request multiplier. It does not bound a consumer
// backlog drained after a recovery (bounded separately by the consumer's
// concurrency and the world's async capacity), and it does not model
// anything the runtime does not configure (cache hits only lower it).

// MaxFailureRetryBound is the largest K FailureRetryBound reports.
const MaxFailureRetryBound = 1 << 20

type retryCaller struct {
	from    string
	retries int
}

type retryConsumer struct {
	queue       string
	redelivered int
}

type retryGraph struct {
	callers    map[string][]retryCaller
	publishers map[string][]string
	consumes   map[string][]retryConsumer
	entry      map[string]bool
	memo       map[retryKey]int
	onPath     map[string]bool
}

type retryKey struct {
	service string
	sum     int
}

// runtimeRetries is the runtime's own clamp of a configured retry count.
func runtimeRetries(n int) int {
	if n < 0 || n > config.MaxRetryCount {
		return 0
	}

	return n
}

// FailureRetryBound returns K for failures at the named services of the
// world (see above).
func FailureRetryBound(world WorldSpec, failing ...string) (int, error) {
	if len(failing) == 0 {
		return 0, fmt.Errorf("failure retry bound: no failing service")
	}
	g := retryGraph{
		callers: map[string][]retryCaller{}, publishers: map[string][]string{}, consumes: map[string][]retryConsumer{},
		entry: map[string]bool{}, memo: map[retryKey]int{}, onPath: map[string]bool{},
	}
	known := map[string]bool{}
	for _, s := range world.Services {
		known[s.Name] = true
	}
	for _, e := range world.Traffic.EntryServices {
		g.entry[e] = true
	}
	for _, cfg := range runtimeConfigsForWorld(world) {
		name := cfg.Service.Name
		for _, ep := range cfg.Endpoints {
			for _, t := range ep.Routing.Targets {
				g.callers[t] = append(g.callers[t], retryCaller{from: name})
			}
			for _, call := range ep.Calls {
				switch call.Kind {
				case "sync":
					g.callers[call.Target] = append(g.callers[call.Target], retryCaller{from: name, retries: runtimeRetries(call.Retries.Count)})
				case "async_publish":
					q := strings.TrimPrefix(call.Target, "queue:")
					g.publishers[q] = append(g.publishers[q], name)
				default:
					return 0, fmt.Errorf("failure retry bound: service %q call kind %q is not modelled", name, call.Kind)
				}
			}
		}
		for _, c := range cfg.Consumers {
			g.consumes[name] = append(g.consumes[name], retryConsumer{queue: c.Queue, redelivered: runtimeRetries(c.OnError.Retry)})
		}
	}
	names := append([]string(nil), failing...)
	sort.Strings(names)
	k := 0
	for _, s := range names {
		if !known[s] {
			return 0, fmt.Errorf("failure retry bound: %q is not a service of the world", s)
		}
		v, err := g.best(s, 0)
		if err != nil {
			return 0, err
		}
		k = max(k, v)
	}

	return k, nil
}

// best is the largest bound of a path ending (through sync edges whose
// retries sum to sum) at service s.
func (g *retryGraph) best(s string, sum int) (int, error) {
	if g.onPath[s] {
		return 0, fmt.Errorf("failure retry bound: the call graph has a cycle through %q", s)
	}
	key := retryKey{s, sum}
	if v, ok := g.memo[key]; ok {
		return v, nil
	}
	g.onPath[s] = true
	defer delete(g.onPath, s)
	m := 0
	if g.entry[s] || (len(g.callers[s]) == 0 && len(g.consumes[s]) == 0) {
		m = 1 + sum
	}
	for _, c := range g.callers[s] {
		v, err := g.best(c.from, sum+c.retries)
		if err != nil {
			return 0, err
		}
		m = max(m, v)
	}
	for _, c := range g.consumes[s] {
		seg := 1 + c.redelivered + sum
		if len(g.publishers[c.queue]) == 0 {
			m = max(m, seg)
		}
		for _, p := range g.publishers[c.queue] {
			v, err := g.best(p, 0)
			if err != nil {
				return 0, err
			}
			if v > MaxFailureRetryBound/seg {
				return 0, fmt.Errorf("failure retry bound above %d", MaxFailureRetryBound)
			}
			m = max(m, seg*v)
		}
	}
	if m > MaxFailureRetryBound {
		return 0, fmt.Errorf("failure retry bound above %d", MaxFailureRetryBound)
	}
	g.memo[key] = m

	return m, nil
}
