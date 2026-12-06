package worldgen

import (
	"strings"
	"testing"
)

// The failure-retry bound's arithmetic on hand-built call graphs (release
// candidate Path A, DC-1 pre-injection gate).

func graph(entries ...string) *retryGraph {
	g := &retryGraph{callers: map[string][]retryCaller{}, publishers: map[string][]string{}, consumes: map[string][]retryConsumer{},
		entry: map[string]bool{}, memo: map[retryKey]int{}, onPath: map[string]bool{}}
	for _, e := range entries {
		g.entry[e] = true
	}

	return g
}

func (g *retryGraph) sync(from, to string, retries int) *retryGraph {
	g.callers[to] = append(g.callers[to], retryCaller{from: from, retries: retries})

	return g
}

func (g *retryGraph) async(producer, queue, consumer string, redelivered int) *retryGraph {
	g.publishers[queue] = append(g.publishers[queue], producer)
	g.consumes[consumer] = append(g.consumes[consumer], retryConsumer{queue: queue, redelivered: redelivered})

	return g
}

func TestFailureRetryBoundArithmetic(t *testing.T) {
	for name, tc := range map[string]struct {
		g      *retryGraph
		failed string
		want   int
	}{
		// DBLV-001: retries add along one sync path (1 + 1 + 1 + 1).
		"sync chain": {graph("a").sync("a", "b", 1).sync("b", "c", 1).sync("c", "d", 1), "d", 4},
		// A route never retries.
		"route": {graph("fd").sync("fd", "a", 0).sync("a", "b", 1), "b", 2},
		// The entry itself failing: one execution per request.
		"entry": {graph("a").sync("a", "b", 1), "a", 1},
		// The worst of two paths.
		"two paths": {graph("a").sync("a", "b", 1).sync("a", "c", 2).sync("b", "d", 1).sync("c", "d", 1), "d", 4},
		// A queue resets the retry mark: segments multiply,
		// (1 + 1 sync) x (1 + 1 redelivery + 1 sync) = 2 x 3.
		"async hop": {graph("a").sync("a", "p", 1).async("p", "q", "c", 1).sync("c", "y", 1), "y", 6},
		// An entry that is also a callee keeps the larger path.
		"entry and callee": {graph("a", "b").sync("a", "b", 2).sync("b", "c", 1), "c", 4},
		// A runtime-clamped count is what the runtime runs.
		"clamped": {graph("a").sync("a", "b", runtimeRetries(1000)), "b", 1},
	} {
		got, err := tc.g.best(tc.failed, 0)
		if err != nil || got != tc.want {
			t.Errorf("%s: K %d (%v), want %d", name, got, err, tc.want)
		}
	}
	cyc := graph("a").sync("a", "b", 1).sync("b", "c", 1).sync("c", "b", 1)
	if _, err := cyc.best("c", 0); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle: %v", err)
	}
	if _, err := FailureRetryBound(WorldSpec{}, "svc-x"); err == nil {
		t.Fatal("unknown service accepted")
	}
	if _, err := FailureRetryBound(WorldSpec{}); err == nil {
		t.Fatal("no failing service accepted")
	}
}

// On generated small_sparse worlds every sync edge retries once and every
// consumer redelivers once, so K for a service is at least 1 + the number
// of sync hops on its longest request path; the bound is computed from the
// deployed configs, never from a hand-written constant.
func TestFailureRetryBoundGeneratedWorld(t *testing.T) {
	b, err := Generate(GenerationInput{Seed: 47001, Regime: "small_sparse", GeneratorSHA: "day5", WorldSchemaVersion: "v1",
		GenerationConfigVersion: "v4", LoadProfile: LoadProfileHealthyNormal})
	if err != nil {
		t.Fatal(err)
	}
	w := b.World
	callers := map[string][]string{}
	for _, e := range w.Edges {
		if e.Kind == "sync" {
			if e.RetryCount != 1 {
				t.Fatalf("generated edge %s -> %s retries %d", e.From, e.To, e.RetryCount)
			}
			callers[e.To] = append(callers[e.To], e.From)
		}
	}
	var depth func(string) int
	depth = func(s string) int {
		d := 0
		for _, c := range callers[s] {
			d = max(d, 1+depth(c))
		}

		return d
	}
	for _, s := range w.Services {
		k, err := FailureRetryBound(w, s.Name)
		if err != nil {
			t.Fatal(err)
		}
		if k < 1+depth(s.Name) {
			t.Fatalf("%s: K %d below 1 + sync depth %d", s.Name, k, depth(s.Name))
		}
	}
}
