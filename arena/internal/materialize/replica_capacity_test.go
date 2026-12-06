package materialize

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// WP1: a replica override requests one more arena-node pod per extra
// replica; no override counts exactly today's pods.
func TestV2ReplicaOverrideCountsExtraArenaNodePods(t *testing.T) {
	source := gate02Bundle(t)
	profile := gate02Profile()
	base, err := evaluateClusterCapacity(source, profile)
	if err != nil {
		t.Fatal(err)
	}
	if base.WorkloadCounts.ArenaNode != len(source.World.Services) {
		t.Fatalf("arena-node pods %d for %d services", base.WorkloadCounts.ArenaNode, len(source.World.Services))
	}
	source.World.Overrides = &worldgen.WorldOverrides{Schema: worldgen.WorldOverridesSchema,
		Replicas: []worldgen.ReplicaOverride{{Service: source.World.Services[1].Name, Replicas: 3}}}
	got, err := evaluateClusterCapacity(source, profile)
	if err != nil {
		t.Fatal(err)
	}
	if got.WorkloadCounts.ArenaNode != base.WorkloadCounts.ArenaNode+2 || got.Requested.Pods != base.Requested.Pods+2 {
		t.Fatalf("override counts %+v / %+v", got.WorkloadCounts, got.Requested)
	}
}
