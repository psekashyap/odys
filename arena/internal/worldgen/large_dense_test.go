package worldgen

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"testing"

	"github.com/psekashyap/odys/arena/internal/downstream"
)

// Factory-v4 large_dense: bounded-depth request DAGs keep the
// regime large and dense while every request's synchronous critical path is
// bounded, and every emitted world is executable by construction.

const largeDenseDepth = 6

// syncDepthFromEntry is the longest chain of synchronous calls and
// front-door routes from the traffic entry.
func syncDepthFromEntry(w WorldSpec) int {
	succ := map[string][]string{}
	for _, e := range w.Edges {
		if e.Kind == "sync" {
			succ[e.From] = append(succ[e.From], e.To)
		}
	}
	for _, m := range w.MotifInstances {
		if m.Kind == "FrontDoor" && len(m.Actors) > 1 {
			succ[m.Actors[0]] = append(succ[m.Actors[0]], m.Actors[1:]...)
		}
	}
	memo := map[string]int{}
	var depth func(string) int
	depth = func(n string) int {
		if v, ok := memo[n]; ok {
			return v
		}
		best := 0
		for _, t := range succ[n] {
			best = max(best, 1+depth(t))
		}
		memo[n] = best

		return best
	}

	return depth(w.Traffic.EntryServices[0])
}

// reachableFromEntry is every service a request reaches through calls,
// routes and queue continuations.
func reachableFromEntry(w WorldSpec) map[string]bool {
	consumer := map[string]string{}
	for _, q := range w.Queues {
		consumer[q.Name] = q.Consumer
	}
	succ := map[string][]string{}
	for _, e := range w.Edges {
		switch e.Kind {
		case "sync":
			succ[e.From] = append(succ[e.From], e.To)
		case "async":
			succ[e.From] = append(succ[e.From], consumer[e.Queue])
		}
	}
	for _, m := range w.MotifInstances {
		if m.Kind == "FrontDoor" && len(m.Actors) > 1 {
			succ[m.Actors[0]] = append(succ[m.Actors[0]], m.Actors[1:]...)
		}
	}
	seen := map[string]bool{}
	stack := []string{w.Traffic.EntryServices[0]}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[n] {
			continue
		}
		seen[n] = true
		stack = append(stack, succ[n]...)
	}

	return seen
}

// Every emitted large_dense world of a deterministic seed sample is large,
// dense, depth-bounded and capacity-safe, and carries the whole healthy
// tier ladder; every other seed fails closed with ErrWorldInfeasible.
func TestFactoryV4LargeDenseEmittedWorldsAreLargeDenseAndSafe(t *testing.T) {
	if testing.Short() {
		t.Skip("large_dense property test")
	}
	const seeds = 48
	type outcome struct {
		emitted bool
		err     error
	}
	results := make([]outcome, seeds)
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < runtime.GOMAXPROCS(0); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				results[i] = func() outcome {
					in := baseGenerationInput(int64(5_100_000+7919*i), "large_dense")
					in.TraceSink = true
					b, err := Generate(in)
					if errors.Is(err, ErrWorldInfeasible) {
						return outcome{}
					}
					if err != nil {
						return outcome{err: fmt.Errorf("seed %d: non-fail-closed error: %w", in.Seed, err)}
					}

					return outcome{emitted: true, err: checkLargeDenseWorld(in, b)}
				}()
			}
		}()
	}
	for i := 0; i < seeds; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	emitted := 0
	for _, r := range results {
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.emitted {
			emitted++
		}
	}
	// Required result: large_dense emits, and not as a rare accident.
	if emitted < seeds/4 {
		t.Fatalf("large_dense emitted %d of %d seeds", emitted, seeds)
	}
	t.Logf("large_dense: emitted=%d fail_closed=%d", emitted, seeds-emitted)
}

func checkLargeDenseWorld(in GenerationInput, b Bundle) error {
	w := b.World
	fail := func(format string, args ...any) error {
		return fmt.Errorf("seed %d: "+format, append([]any{in.Seed}, args...)...)
	}
	regime := frozenRegimes["large_dense"]

	// Large: the regime's service count is kept (the front door is extra).
	if n := len(w.Services) - 1; n < regime.minServices || n > regime.maxServices {
		return fail("%d backend services outside [%d,%d]", n, regime.minServices, regime.maxServices)
	}
	// Bounded depth: the front door's route plus at most five levels.
	if d := syncDepthFromEntry(w); d > largeDenseDepth {
		return fail("synchronous critical path %d hops > %d", d, largeDenseDepth)
	}
	// Reachable: every backend service is reached by every request shape.
	if r := reachableFromEntry(w); len(r) != len(w.Services) {
		return fail("%d of %d services reachable", len(r), len(w.Services))
	}
	// Dense: more dependencies per service than the earlier chain-model
	// large_dense draft that survived (1.39), with fan-out, fan-in and several entries.
	if density := float64(len(w.Edges)) / float64(len(w.Services)); density < 2 {
		return fail("only %.2f edges per service", density)
	}
	fanOut, fanIn := map[string]int{}, map[string]int{}
	for _, e := range w.Edges {
		if e.Kind != "sync" {
			continue
		}
		if !e.Parallel {
			return fail("sync edge %s -> %s is not parallel", e.From, e.To)
		}
		fanOut[e.From]++
		fanIn[e.To]++
	}
	maxOut, maxIn := 0, 0
	for _, n := range fanOut {
		maxOut = max(maxOut, n)
	}
	for _, n := range fanIn {
		maxIn = max(maxIn, n)
	}
	if maxOut > RuntimeParallelCallLimit || maxOut < 3 || maxIn < 3 {
		return fail("fan-out %d / fan-in %d", maxOut, maxIn)
	}
	dags := 0
	for _, m := range w.MotifInstances {
		switch m.Kind {
		case MotifBoundedDepthRequestDAG:
			dags++
		case "DirectRequestChain":
			return fail("a large_dense component is still a Day-6 chain")
		}
	}
	if dags < regime.minComponents || len(w.EntryServices) != dags {
		return fail("%d bounded-depth components, %d entries", dags, len(w.EntryServices))
	}
	if len(w.Queues) == 0 || len(w.Datastores) == 0 {
		return fail("no queues or datastores")
	}

	// Capacity-safe at its own safe peak.
	c, err := EvaluateWorldExecutionCapacity(w)
	if err != nil {
		return fail("%v", err)
	}
	if !c.Feasible || len(c.TimeoutViolations) != 0 || c.RawSafePeakRPS < 1 {
		return fail("not executable: %+v", c.TimeoutViolations)
	}
	if c.SafePeakMilliRPS < LadderMinimumPeakMilliRPS() || c.SafePeakMilliRPS > c.TraceRetainableMilliRPS {
		return fail("safe peak %d below the ladder minimum %d or above trace retention %d", c.SafePeakMilliRPS, LadderMinimumPeakMilliRPS(), c.TraceRetainableMilliRPS)
	}
	rate := float64(c.SafePeakMilliRPS) / 1000
	util := w.Traffic.BaselineUtilizationTarget
	amp := c.Amplification
	for q, m := range amp.QueueMultiplicity {
		if u := rate * m * amp.QueueServiceMs[q] / 1000; u > util+1e-9 {
			return fail("%s utilization %.3f > %.2f at the safe peak", q, u, util)
		}
	}
	for _, cfg := range runtimeConfigsForWorld(w) {
		name := cfg.Service.Name
		inflight := rate * amp.HTTPMultiplicity[name] * amp.HTTPWorstLatencyMs[name] / 1000
		if limit := util * admissionShed(cfg) * float64(cfg.Server.MaxConcurrent); inflight > limit+1e-9 {
			return fail("%s in-flight %.2f > admission %.2f at the safe peak", name, inflight, limit)
		}
	}
	if contract, err := TraceSinkContractForWorld(w); err != nil || contract.MemoryMiB > TraceSinkCeilingMemoryMiB {
		return fail("trace contract: %v", err)
	}
	// The whole ladder is eligible and admitted.
	for _, p := range []HealthyLoadProfile{LoadProfileHealthyLow, LoadProfileHealthyNormal, LoadProfileHealthyHigh} {
		req, err := DeriveWorldLoadProfile(p, w)
		if err != nil || !req.Eligible() {
			return fail("%s: %+v %v", p, req, err)
		}
		if _, err := CheckLoadProfileCapacity(WithLoadProfile(w, req)); err != nil {
			return fail("%s not admitted: %v", p, err)
		}
	}

	return nil
}

// Same complete tuple, same large_dense world.
func TestFactoryV4LargeDenseIsDeterministic(t *testing.T) {
	in, a := d6FirstGenerated(t, baseGenerationInput(5_200_000, "large_dense"), nil)
	b, err := Generate(in)
	if err != nil {
		t.Fatal(err)
	}
	if a.WorldBundleSHA256 != b.WorldBundleSHA256 {
		t.Fatal("the same large_dense tuple produced different bundles")
	}
}

// ErrWorldInfeasible stays valid for genuinely infeasible bounded-depth
// worlds: a mandatory spanning tree that alone violates timeout headroom,
// or whose trace evidence alone cannot be retained, fails closed -- pruning
// never removes a mandatory edge -- while removable extra edges are pruned.
func TestFactoryV4LargeDenseFailClosedIsPreserved(t *testing.T) {
	parallel := func(from, to string) EdgeSpec {
		e := d6SyncEdge(from, to)
		e.Parallel = true

		return e
	}

	// (1) Timeout: a slow mandatory child.
	services := []ServiceSpec{d6BackendService("svc-001", 1, 32), d6BackendService("svc-002", 700, 32)}
	services[0].Role = "entry"
	tree := map[[2]string]bool{{"svc-001", "svc-002"}: true}
	_, _, err := enforceExecutionFeasibility(d6FeasibilityInput(), services, []EdgeSpec{parallel("svc-001", "svc-002")},
		nil, nil, []string{"svc-001"}, tree, 0.5, "", true)
	if !errors.Is(err, ErrWorldInfeasible) {
		t.Fatalf("mandatory timeout violation: %v", err)
	}

	// (2) Trace retention: four complete bipartite levels of fourteen (one
	// parallel wave each), every request executing 1 + 14 + 196 + 2744
	// paths, are fast and admissible but emit far more spans than the sink
	// retains.
	build := func(mandatoryAll bool) ([]ServiceSpec, []EdgeSpec, map[[2]string]bool) {
		svcs := []ServiceSpec{d6BackendService("svc-001", 1, 48)}
		svcs[0].Role = "entry"
		levels := [][]string{{"svc-001"}}
		next := 2
		for l := 1; l <= 3; l++ {
			var level []string
			for i := 0; i < 14; i++ {
				name := fmt.Sprintf("svc-%03d", next)
				next++
				svcs = append(svcs, d6BackendService(name, 1, 48))
				level = append(level, name)
			}
			levels = append(levels, level)
		}
		var edges []EdgeSpec
		mandatory := map[[2]string]bool{}
		for l := 0; l+1 < len(levels); l++ {
			for i, from := range levels[l] {
				for j, to := range levels[l+1] {
					edges = append(edges, parallel(from, to))
					// The spanning tree: each child's first parent.
					if mandatoryAll || i == j%len(levels[l]) {
						mandatory[[2]string{from, to}] = true
					}
				}
			}
		}

		return svcs, edges, mandatory
	}
	svcs, edges, all := build(true)
	_, _, err = enforceExecutionFeasibility(d6FeasibilityInput(), svcs, edges, nil, nil, []string{"svc-001"}, all, 0.5, "", true)
	if !errors.Is(err, ErrWorldInfeasible) || !errors.Is(err, ErrTraceEvidenceUnretainable) {
		t.Fatalf("an unretainable mandatory DAG: %v", err)
	}
	// Without the bounded-depth trace bound the same graph passes the
	// chain-model enforcement (which it never reaches as a chain-model world).
	if _, _, err := enforceExecutionFeasibility(d6FeasibilityInput(), svcs, edges, nil, nil, []string{"svc-001"}, all, 0.5, "", false); err != nil {
		t.Fatalf("Day-6 enforcement: %v", err)
	}
	// With only a spanning tree mandatory, the extra edges are pruned until
	// the evidence is retainable, and every tree edge is kept.
	svcs, edges, tree = build(false)
	kept, _, err := enforceExecutionFeasibility(d6FeasibilityInput(), svcs, edges, nil, nil, []string{"svc-001"}, tree, 0.5, "", true)
	if err != nil {
		t.Fatal(err)
	}
	have := map[[2]string]bool{}
	for _, e := range kept {
		have[[2]string{e.From, e.To}] = true
	}
	for e := range tree {
		if !have[e] {
			t.Fatalf("mandatory tree edge %v pruned", e)
		}
	}
	if len(kept) >= len(edges) {
		t.Fatal("nothing pruned")
	}
}

// syncCallSpanContribution is exact: removing one call removes exactly its
// contribution from the world's spans per request.
func TestFactoryV4SpanContributionIsExact(t *testing.T) {
	_, b := d6FirstGenerated(t, baseGenerationInput(5_300_000, "large_dense"), nil)
	w := b.World
	contribution, err := syncCallSpanContribution(w)
	if err != nil {
		t.Fatal(err)
	}
	total, _, err := worldSpansPerRequest(w)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for i, e := range w.Edges {
		key := [2]string{e.From, e.To}
		if e.Kind != "sync" || contribution[key] <= 0 || checked >= 12 || i%7 != 0 {
			continue
		}
		cut := w
		cut.Edges = append(append([]EdgeSpec(nil), w.Edges[:i]...), w.Edges[i+1:]...)
		after, _, err := worldSpansPerRequest(cut)
		if err != nil {
			t.Fatal(err)
		}
		if got := total - after; math.Abs(got-contribution[key]) > 1e-6*total {
			t.Fatalf("removing %v saved %v spans, contribution says %v", key, got, contribution[key])
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no edge checked")
	}
}

// The latency model executes a parallel group as the runtime does: one
// wave of up to RuntimeParallelCallLimit concurrent calls, after the
// publishes, its worst case the slowest member per wave; a v1-v3 world
// (no parallel call) sums exactly as before.
func TestFactoryV4ParallelCallLatencyModel(t *testing.T) {
	if got := downstream.New(nil, nil).ParallelLimit; got != RuntimeParallelCallLimit {
		t.Fatalf("runtime parallel limit %d, model %d", got, RuntimeParallelCallLimit)
	}
	lat := map[string]float64{"a": 10, "b": 30, "c": 20}
	l := func(n string) float64 { return lat[n] }
	sync := func(t string, par bool) ampCall { return ampCall{target: t, sync: true, parallel: par, factor: 1} }
	pub := ampCall{queue: "q"}

	_, seq := callLatency([]ampCall{sync("a", false), pub, sync("b", false)}, 2, 5, l, l)
	if seq != 12+5+32 {
		t.Fatalf("sequential %v", seq)
	}
	_, par := callLatency([]ampCall{sync("a", true), pub, sync("b", true), sync("c", true)}, 2, 5, l, l)
	if par != 5+32 {
		t.Fatalf("one parallel group, a publish inside it: %v", par)
	}
	_, mixed := callLatency([]ampCall{sync("a", true), sync("b", false), sync("c", true)}, 2, 5, l, l)
	if mixed != 12+32+22 {
		t.Fatalf("a sequential call splits the groups: %v", mixed)
	}
	var many []ampCall
	for i := 0; i < RuntimeParallelCallLimit+1; i++ {
		many = append(many, sync("b", true))
	}
	if _, waves := callLatency(many, 2, 5, l, l); waves != 2*32 {
		t.Fatalf("%d parallel calls run in two waves: %v", len(many), waves)
	}
}

// layerWidths places every member, never leaves a level empty, and keeps
// every level within one parallel wave of the level above.
func TestFactoryV4LayerWidths(t *testing.T) {
	for depth := 1; depth <= 7; depth++ {
		for n := 1; n <= 260; n++ {
			w := layerWidths(n, depth)
			sum := 0
			for i, x := range w {
				sum += x
				if x < 1 {
					t.Fatalf("n=%d depth=%d: empty level %d in %v", n, depth, i, w)
				}
				if i > 0 && i < len(w)-1 && x > RuntimeParallelCallLimit*w[i-1] {
					t.Fatalf("n=%d depth=%d: level %d wider than a wave of its parents: %v", n, depth, i, w)
				}
			}
			if sum != n || w[0] != 1 && n > 1 && depth > 1 || len(w) > depth {
				t.Fatalf("n=%d depth=%d: widths %v", n, depth, w)
			}
		}
	}
	// The large_dense extremes keep every level within one wave.
	for n := 40; n <= 200; n++ {
		w := layerWidths(n, largeDenseDepth)
		for i := 1; i < len(w); i++ {
			if w[i] > RuntimeParallelCallLimit*w[i-1] {
				t.Fatalf("n=%d: %v", n, w)
			}
		}
	}
}

// The other regimes keep the chain-model topology semantics exactly: chain
// components, no parallel call.
func TestFactoryV4OtherRegimesKeepDay6Topology(t *testing.T) {
	for _, regime := range []string{"small_sparse", "small_dense", "medium_mixed", "large_sparse"} {
		_, b := d6FirstGenerated(t, baseGenerationInput(5_400_000, regime), nil)
		for _, e := range b.World.Edges {
			if e.Parallel {
				t.Fatalf("%s: parallel edge %s -> %s", regime, e.From, e.To)
			}
		}
		for _, m := range b.World.MotifInstances {
			if m.Kind == MotifBoundedDepthRequestDAG {
				t.Fatalf("%s: bounded-depth component", regime)
			}
		}
	}
}
