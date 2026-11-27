package worldgen

import "fmt"

type regimeConfig struct {
	name                 string
	minServices          int
	maxServices          int
	fanoutS              float64
	asyncRatio           float64
	sharedDatastoreRatio float64
	baselineUtilization  float64
	minComponents        int
	maxComponents        int
	// boundedSyncDepth, when set, generates each component as a
	// bounded-depth request DAG of at most this many levels
	// (layered_dag.go); zero keeps the Day-6 per-component reachability
	// chain.
	boundedSyncDepth int
}

var frozenRegimes = map[string]regimeConfig{
	"small_sparse": {
		name:                 "small_sparse",
		minServices:          15,
		maxServices:          25,
		fanoutS:              2.2,
		asyncRatio:           0.10,
		sharedDatastoreRatio: 0.20,
		baselineUtilization:  0.35,
		minComponents:        1,
		maxComponents:        1,
	},
	// Independent-compound evidence comes from this regime. An independent
	// compound is admitted only when the materialized world's own dependency
	// graph shows the two targets' downstream dependency/resource closures to
	// be disjoint (episodeharness.proveIndependent), so independence is proven
	// structurally rather than inferred from different target names.
	// small_sparse worlds funnel every branch into shared tail services and
	// datastores and admit no such pair; small_dense worlds keep several
	// branches that end in their own leaf services, datastores and queues, so
	// the compound's world is a small_dense one whose graph proves the pair.
	"small_dense": {
		name:                 "small_dense",
		minServices:          25,
		maxServices:          45,
		fanoutS:              1.4,
		asyncRatio:           0.30,
		sharedDatastoreRatio: 0.40,
		baselineUtilization:  0.55,
		minComponents:        1,
		maxComponents:        2,
	},
	"medium_mixed": {
		name:                 "medium_mixed",
		minServices:          45,
		maxServices:          80,
		fanoutS:              1.8,
		asyncRatio:           0.25,
		sharedDatastoreRatio: 0.35,
		baselineUtilization:  0.50,
		minComponents:        2,
		maxComponents:        2,
	},
	"large_sparse": {
		name:                 "large_sparse",
		minServices:          80,
		maxServices:          150,
		fanoutS:              2.0,
		asyncRatio:           0.15,
		sharedDatastoreRatio: 0.25,
		baselineUtilization:  0.45,
		minComponents:        2,
		maxComponents:        3,
	},
	"large_dense": {
		name:                 "large_dense",
		minServices:          120,
		maxServices:          200,
		fanoutS:              1.3,
		asyncRatio:           0.35,
		sharedDatastoreRatio: 0.45,
		baselineUtilization:  0.60,
		minComponents:        2,
		maxComponents:        3,
		// Generation config v4 (D7-FV4-005): six levels -- the entry and
		// five below it -- so a request's synchronous critical path is at
		// most six services however large the component.
		boundedSyncDepth: 6,
	},
}

func resolveRegime(name string) (regimeConfig, error) {
	regime, ok := frozenRegimes[name]
	if !ok {
		return regimeConfig{}, fmt.Errorf("unknown regime %q", name)
	}
	return regime, nil
}
