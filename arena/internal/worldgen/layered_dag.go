package worldgen

import (
	"math/rand"
)

// Bounded-depth request DAG (generation config v4, large_dense).
//
// The chain component model reaches every member through one mandatory
// synchronous chain entry -> layer 1 -> ... -> terminal. In a large dense
// component that chain is 40-100 services long, and because every request
// executes every path, the entry's per-request critical path is the sum of
// the whole chain: no arrival rate, however small, makes it executable, and
// large_dense failed closed almost always.
//
// A large dependency count does not need a long sequential chain. A
// bounded-depth component keeps every member reachable and the graph large
// and dense, but bounds each request's synchronous critical path:
//
//   - its members are placed on BoundedSyncDepth levels: the entry alone on
//     level 0, the rest on a diamond of widths that fans out from the entry
//     and back in towards the leaves (layerWidths);
//   - reachability is a spanning tree of mandatory edges -- every member of
//     level k+1 has one mandatory parent on level k, the children of each
//     parent balanced -- instead of a chain: the same n-1 mandatory edges,
//     so the regime's Zipf fan-out draw keeps its chain-model meaning (one drawn
//     slot is the reachability edge, the others are extra dependencies);
//   - the extra (dense) edges go one or two levels deeper, so the component
//     has fan-out, fan-in and skip edges but every path stays within the
//     depth bound;
//   - every synchronous call is parallel: a member's downstream calls run
//     as one concurrent group (at most RuntimeParallelCallLimit, one wave),
//     so a request's worst-case latency is the sum along one root-to-leaf
//     path, not over the whole component.
//
// Async conversion, provider selection, datastores, pruning of extra edges
// and every fail-closed check are the shared chain-model machinery: mandatory
// tree edges are never pruned, and a component the bounds still cannot
// execute fails closed with ErrWorldInfeasible.

// MotifBoundedDepthRequestDAG is the component motif of a bounded-depth
// component (its actors in level order, entry first); a chain-model component's
// is DirectRequestChain.
const MotifBoundedDepthRequestDAG = "BoundedDepthRequestDAG"

// boundedLayerWeights is the diamond of a bounded-depth component's levels
// below its entry, for the default depth: fan out, then fan back in.
var boundedLayerWeights = map[int][]int{
	2: {1},
	3: {1, 1},
	4: {2, 3, 2},
	5: {2, 3, 3, 2},
	6: {2, 3, 4, 3, 2},
	7: {2, 3, 4, 4, 3, 2},
}

// layerWidths places a component of n members (entry included) on at most
// depth levels: [1, w1, ..., w_{d-1}] by largest-remainder apportionment of
// the diamond weights, then repaired so that no level is empty and no
// level is wider than RuntimeParallelCallLimit times the level above it
// (every member's mandatory children fit in one parallel wave).
func layerWidths(n, depth int) []int {
	if n <= 0 {
		return nil
	}
	if depth > n {
		depth = n
	}
	if depth <= 1 {
		return []int{n}
	}
	weights, ok := boundedLayerWeights[depth]
	if !ok {
		weights = make([]int, depth-1)
		for i := range weights {
			weights[i] = 1
		}
	}
	total := 0
	for _, w := range weights {
		total += w
	}
	rest := n - 1
	widths := make([]int, depth)
	widths[0] = 1
	assigned := 0
	type rem struct{ level, num int }
	rems := make([]rem, 0, len(weights))
	for i, w := range weights {
		share := rest * w / total
		widths[i+1] = share
		assigned += share
		rems = append(rems, rem{level: i + 1, num: rest * w % total})
	}
	// Largest remainders first; ties to the shallower level.
	for assigned < rest {
		best := 0
		for i := 1; i < len(rems); i++ {
			if rems[i].num > rems[best].num {
				best = i
			}
		}
		widths[rems[best].level]++
		rems[best].num = -1
		assigned++
	}
	// No empty level: borrow from the widest.
	for level := 1; level < depth; level++ {
		for widths[level] == 0 {
			widest := 1
			for l := 1; l < depth; l++ {
				if widths[l] > widths[widest] {
					widest = l
				}
			}
			widths[widest]--
			widths[level]++
		}
	}
	// One parallel wave of mandatory children per parent: push any excess
	// of a level down to the next one (the last level absorbs the rest,
	// which the bound then holds by construction of the diamond).
	for level := 1; level < depth-1; level++ {
		limit := RuntimeParallelCallLimit * widths[level-1]
		if widths[level] > limit {
			widths[level+1] += widths[level] - limit
			widths[level] = limit
		}
	}

	return widths
}

// generateLayeredEdges builds every component as a bounded-depth request
// DAG. It reorders nothing: members keep the generator's shuffled order and
// are placed on levels in that order (entry first). It sets each member's
// Layer to its level and returns the edges and the mandatory spanning-tree
// edges. Every edge is a parallel synchronous call.
func generateLayeredEdges(
	rng *rand.Rand,
	services []ServiceSpec,
	componentMembers [][]int,
	regime regimeConfig,
) ([]EdgeSpec, map[[2]string]bool) {
	edges := make([]EdgeSpec, 0, len(services)*2)
	mandatory := map[[2]string]bool{}
	seen := map[[2]int]bool{}
	addEdge := func(from, to int) bool {
		if from == to || seen[[2]int{from, to}] {
			return false
		}
		seen[[2]int{from, to}] = true
		edges = append(edges, EdgeSpec{
			From:         services[from].Name,
			To:           services[to].Name,
			Kind:         "sync",
			TimeoutMs:    1000,
			RetryCount:   1,
			BackoffMs:    10,
			Parallel:     true,
			Required:     true,
			PayloadBytes: 128,
		})

		return true
	}

	for _, members := range componentMembers {
		widths := layerWidths(len(members), regime.boundedSyncDepth)
		levels := make([][]int, len(widths))
		next := 0
		for level, width := range widths {
			levels[level] = append([]int(nil), members[next:next+width]...)
			for _, m := range levels[level] {
				services[m].Layer = level
			}
			next += width
		}

		// Mandatory spanning tree: level k+1 members are dealt round-robin
		// to a shuffled order of the level-k members.
		children := map[int][]int{}
		for level := 1; level < len(levels); level++ {
			parents := append([]int(nil), levels[level-1]...)
			rng.Shuffle(len(parents), func(i, j int) { parents[i], parents[j] = parents[j], parents[i] })
			for j, child := range levels[level] {
				parent := parents[j%len(parents)]
				children[parent] = append(children[parent], child)
			}
		}

		// Each member, level by level: its mandatory children first, then
		// its extra dependencies one or two levels deeper, Zipf-drawn
		// exactly as the chain model draws a member's total fan-out (one slot is the
		// reachability edge).
		for level := 0; level < len(levels)-1; level++ {
			for _, from := range levels[level] {
				for _, to := range children[from] {
					addEdge(from, to)
					mandatory[[2]string{services[from].Name, services[to].Name}] = true
				}
				own := map[int]bool{}
				for _, to := range children[from] {
					own[to] = true
				}
				var candidates []int
				for l := level + 1; l <= level+2 && l < len(levels); l++ {
					for _, to := range levels[l] {
						if !own[to] {
							candidates = append(candidates, to)
						}
					}
				}
				room := RuntimeParallelCallLimit - len(children[from])
				if room <= 0 || len(candidates) == 0 {
					continue
				}
				fanout := drawFanout(rng, regime.fanoutS, min(room, len(candidates))+1)
				extra := min(fanout-1, room, len(candidates))
				if extra <= 0 {
					continue
				}
				rng.Shuffle(len(candidates), func(i, j int) { candidates[i], candidates[j] = candidates[j], candidates[i] })
				for _, to := range candidates[:extra] {
					addEdge(from, to)
				}
			}
		}
	}

	return edges, mandatory
}
