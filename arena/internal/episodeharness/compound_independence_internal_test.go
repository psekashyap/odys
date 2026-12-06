package episodeharness

import (
	"errors"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

func pick(id, service, slot, ref string) FaultChoice {
	return FaultChoice{FaultID: id, Target: evaluator.FaultTarget{Service: service, Slot: slot, ProviderRef: provider.Ref(ref)}}
}

// F1-10: an INDEPENDENT compound is admitted only when the materialized
// world's dependency graph proves the two targeted paths cannot alter each
// other's exposure. Different names are not independence.
func TestF110IndependenceIsProvenFromTheWorldGraph(t *testing.T) {
	separated := map[string]config.SlotGroundTruth{
		"svc-front": {Calls: map[string]string{"c0": "svc-a", "c1": "svc-b"}},
		"svc-a":     {Datastores: map[string]string{"d0": "db-a"}},
		"svc-b":     {Datastores: map[string]string{"d0": "cache-b"}},
	}
	cases := map[string]struct {
		slots  map[string]config.SlotGroundTruth
		faults []FaultChoice
		proven bool
	}{
		"provably separated paths": {separated,
			[]FaultChoice{pick("F-A", "svc-a", "", "workload-control/svc-a"), pick("F-B", "svc-b", "d0", "redis/cache-b")}, true},
		"different names, direct caller/callee": {map[string]config.SlotGroundTruth{
			"svc-a": {Calls: map[string]string{"c0": "svc-b"}},
			"svc-b": {Datastores: map[string]string{"d0": "db-b"}},
		}, []FaultChoice{pick("F-A", "svc-a", "", "workload-control/svc-a"), pick("F-B", "svc-b", "d0", "postgresql/db-b")}, false},
		"different names, transitive path": {map[string]config.SlotGroundTruth{
			"svc-a": {Calls: map[string]string{"c0": "svc-m"}},
			"svc-m": {Routes: map[string][]string{"r0": {"svc-b"}}},
			"svc-b": {},
		}, []FaultChoice{pick("F-A", "svc-a", "", "kubernetes/svc-a"), pick("F-B", "svc-b", "", "workload-control/svc-b")}, false},
		"different names, shared downstream dependency": {map[string]config.SlotGroundTruth{
			"svc-a": {Datastores: map[string]string{"d0": "db-shared"}},
			"svc-b": {Datastores: map[string]string{"d0": "cache-b", "d1": "db-shared"}},
		}, []FaultChoice{pick("F-A", "svc-a", "", "workload-control/svc-a"), pick("F-B", "svc-b", "d0", "redis/cache-b")}, false},
		"same effective resource under different refs": {map[string]config.SlotGroundTruth{
			"svc-a": {Datastores: map[string]string{"d0": "redis-1"}},
			"svc-b": {Datastores: map[string]string{"d0": "redis-1"}},
		}, []FaultChoice{pick("F-A", "svc-a", "d0", "redis/primary"), pick("F-B", "svc-b", "d0", "redis/alias")}, false},
		"producer and consumer of one queue": {map[string]config.SlotGroundTruth{
			"svc-a": {Calls: map[string]string{"c0": "queue:queue-001"}, Queues: map[string]string{"q0": "queue-001"}},
			"svc-b": {Queues: map[string]string{"q0": "queue-001"}},
		}, []FaultChoice{pick("F-A", "svc-a", "", "workload-control/svc-a"), pick("F-B", "svc-b", "q0", "rabbitmq/q")}, false},
		"unmapped target service": {separated,
			[]FaultChoice{pick("F-A", "svc-a", "", "workload-control/svc-a"), pick("F-B", "svc-zzz", "", "workload-control/svc-zzz")}, false},
		"unmapped target slot": {separated,
			[]FaultChoice{pick("F-A", "svc-a", "", "workload-control/svc-a"), pick("F-B", "svc-b", "d7", "redis/cache-b")}, false},
		"no graph at all": {nil,
			[]FaultChoice{pick("F-A", "svc-a", "", "x/a"), pick("F-B", "svc-b", "", "x/b")}, false},
	}
	for name, tc := range cases {
		err := proveIndependent(tc.slots, tc.faults)
		if tc.proven && err != nil {
			t.Fatalf("%s: refused: %v", name, err)
		}
		if !tc.proven && !errors.Is(err, ErrIndependenceUnproven) {
			t.Fatalf("UNPROVEN_COMPOUND_INDEPENDENCE_ADMITTED: %s: %v", name, err)
		}
	}
}
