package episodeharness

import (
	"bytes"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// FC-P3-02: no small_sparse world admits a provably independent compound
// pair (every branch funnels into shared tails). The compound's world is a
// deterministic small_dense world whose own graph proves its pair. These
// tests pin one such world and show the unchanged strict proof accepting a
// genuinely separated pair and rejecting every look-alike.

// fcp302Input is the pinned world: the frozen small_dense regime at a fixed
// generator revision (the provider and datastore-kind draws depend on it;
// the dependency topology does not).
var fcp302Input = worldgen.GenerationInput{
	Seed:                    21,
	Regime:                  "small_dense",
	GeneratorSHA:            "3d2c0cb1232fe169750445cf36522f5fbf5b706e",
	WorldSchemaVersion:      "v1",
	GenerationConfigVersion: "v4",
	LoadProfile:             worldgen.LoadProfileHealthyNormal,
}

// fcp302Slots is the world's private per-service slot ground truth, derived
// exactly as the materialized world's is: from each generated service
// configuration.
func fcp302Slots(t *testing.T) (worldgen.Bundle, map[string]config.SlotGroundTruth) {
	t.Helper()
	bundle, err := worldgen.Generate(fcp302Input)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	slots := map[string]config.SlotGroundTruth{}
	for path, raw := range bundle.Files {
		if !strings.HasPrefix(path, "configs/") {
			continue
		}
		cfg, err := config.Load(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("load %s: %v", path, err)
		}
		slots[cfg.Service.Name] = config.AssignSlots(cfg).GroundTruth()
	}

	return bundle, slots
}

func fcp302Fault(id, service, slot, kind, ref string, params map[string]int64) FaultChoice {
	return FaultChoice{FaultID: id, Target: evaluator.FaultTarget{Service: service, Slot: slot, ProviderKind: provider.Kind(kind), ProviderRef: provider.Ref(ref)}, Params: params}
}

var (
	// Branch A: service latency on svc-014 (callers svc-022, svc-027 and the
	// queue-006 consumer path; private Redis ds-002).
	fcp302Latency = fcp302Fault("F-SERVICE-LATENCY", "svc-014", "", "workload_control", "ctl/svc-014", map[string]int64{"latency_ms": 1500})
	// Branch B: RabbitMQ consumer slowdown on svc-025's queue-014 slot.
	fcp302Rabbit = fcp302Fault("F-RABBIT-CONSUMER-SLOWDOWN", "svc-025", "q1", "rabbitmq", "rabbit/svc-025", map[string]int64{"delay_ms": 3000})
)

func TestFCP302PinnedWorldIsDeterministic(t *testing.T) { // B1
	a, sa := fcp302Slots(t)
	b, sb := fcp302Slots(t)
	if a.WorldBundleSHA256 != b.WorldBundleSHA256 {
		t.Fatalf("same inputs produced bundles %s and %s", a.WorldBundleSHA256, b.WorldBundleSHA256)
	}
	if len(sa) != len(sb) || len(sa) < 25 {
		t.Fatalf("slot graphs of %d and %d services", len(sa), len(sb))
	}
	for svc, s := range sa {
		if !equalGroundTruth(s, sb[svc]) {
			t.Fatalf("%s: slot ground truth differs between identical generations", svc)
		}
	}
}

func equalGroundTruth(a, b config.SlotGroundTruth) bool {
	eq := func(x, y map[string]string) bool {
		if len(x) != len(y) {
			return false
		}
		for k, v := range x {
			if y[k] != v {
				return false
			}
		}

		return true
	}
	if len(a.Routes) != len(b.Routes) {
		return false
	}
	for k, v := range a.Routes {
		w := b.Routes[k]
		if strings.Join(v, ",") != strings.Join(w, ",") {
			return false
		}
	}

	return eq(a.Calls, b.Calls) && eq(a.Datastores, b.Datastores) && eq(a.Queues, b.Queues)
}

func TestFCP302StrictProofAcceptsAGenuinelySeparatedPair(t *testing.T) { // B2, B3
	_, slots := fcp302Slots(t)
	if err := proveIndependent(slots, []FaultChoice{fcp302Latency, fcp302Rabbit}); err != nil {
		t.Fatalf("B2: the strict proof rejected the separated pair: %v", err)
	}

	// B3: the two closures are real branches, each ending in its own
	// resource, and they meet nowhere downstream.
	g := newDependencyGraph(slots)
	rootsA, _ := faultRoots(slots, fcp302Latency)
	rootsB, _ := faultRoots(slots, fcp302Rabbit)
	closureA, closureB := g.reach(rootsA...), g.reach(rootsB...)
	resource := func(c map[string]bool) []string {
		var out []string
		for n := range c {
			if strings.HasPrefix(n, "datastore:") || strings.HasPrefix(n, "queue:") {
				out = append(out, n)
			}
		}
		sort.Strings(out)

		return out
	}
	if ra, rb := resource(closureA), resource(closureB); len(ra) == 0 || len(rb) == 0 {
		t.Fatalf("B3: branch resources A=%v B=%v; each branch must reach its own resource", ra, rb)
	}
	for n := range closureA {
		if closureB[n] {
			t.Fatalf("B3: both branches reach %s", n)
		}
	}
	// Upstream, the branches separate at the front door: no service other
	// than the ingress can reach both targets, so neither fault changes the
	// other's workload through a shared caller.
	reverse := dependencyGraph{}
	for from, tos := range g {
		for _, to := range tos {
			reverse[to] = append(reverse[to], from)
		}
	}
	upA, upB := reverse.reach(rootsA...), reverse.reach(rootsB...)
	for n := range upA {
		if upB[n] && n != serviceNode("svc-000") {
			t.Fatalf("B3: %s is upstream of both targets", n)
		}
	}
}

func TestFCP302StrictProofRejectsLookAlikes(t *testing.T) {
	_, slots := fcp302Slots(t)
	cases := []struct {
		name  string
		pair  []FaultChoice
		wants string
	}{
		// B4: svc-022 calls svc-014 directly.
		{"direct dependency", []FaultChoice{
			fcp302Fault("F-ERROR-RATE", "svc-022", "", "workload_control", "ctl/svc-022", nil), fcp302Latency}, "service:svc-014"},
		// B5: svc-012 and svc-019 both use the MinIO datastore ds-005.
		{"shared downstream datastore", []FaultChoice{
			fcp302Fault("F-SERVICE-LATENCY", "svc-012", "", "workload_control", "ctl/svc-012", nil),
			fcp302Fault("F-MINIO-LATENCY", "svc-019", "d0", "minio", "minio/svc-019", nil)}, "datastore:ds-005"},
		// B6: different services, slots and provider refs, one effective
		// resource: both d0 slots name the MinIO datastore ds-003.
		{"different names, same resource", []FaultChoice{
			fcp302Fault("A", "svc-001", "d0", "minio", "minio/svc-001", nil),
			fcp302Fault("B", "svc-026", "d0", "minio", "minio/svc-026", nil)}, "datastore:ds-003"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := proveIndependent(slots, c.pair)
			if !errors.Is(err, ErrIndependenceUnproven) || !strings.Contains(err.Error(), c.wants) {
				t.Fatalf("proof returned %v, want a refusal naming %s", err, c.wants)
			}
		})
	}
}

func TestFCP302ExistingVariantBindsUnchanged(t *testing.T) { // B7
	entry, ok := LookupCatalogue(SIndependentCompound)
	if !ok {
		t.Fatal("S-INDEPENDENT-COMPOUND is not in the catalogue")
	}
	if n := len(Catalogue()); n != 10 {
		t.Fatalf("catalogue has %d entries, want the frozen 10", n)
	}
	sc, v, err := entry.BuildVariant("IC-4", []FaultChoice{fcp302Latency, fcp302Rabbit})
	if err != nil {
		t.Fatalf("IC-4 did not bind: %v", err)
	}
	if v.Relation != RelationIndependent || !v.Has(RequireRabbitMQ) || sc.ID != E3 {
		t.Fatalf("variant %+v scenario %s", v, sc.ID)
	}
	_, slots := fcp302Slots(t)
	if err := proveIndependent(slots, sc.Faults); err != nil {
		t.Fatalf("the built scenario's faults are not proven independent: %v", err)
	}
}
