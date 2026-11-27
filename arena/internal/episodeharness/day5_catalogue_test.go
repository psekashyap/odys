package episodeharness_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

// catalogueBinding is a real-shaped operator binding for an entry's actuator.
func catalogueBinding(t *testing.T, id string) episodeharness.FaultChoice {
	t.Helper()
	for _, r := range actuator.UnverifiedRegistrations() {
		if r.Definition.ID == id {
			p := map[string]int64{}
			for n, b := range r.Definition.Requirements.Params {
				p[n] = b.Min
			}

			return episodeharness.FaultChoice{FaultID: id, Params: p,
				Target: evaluator.FaultTarget{Service: "svc-orders", Slot: "q0", ProviderKind: r.Definition.Requirements.Provider, ProviderRef: "x/target"}}
		}
	}
	c := harnesstest.Choice(id)
	c.FaultID = id

	return c
}

func TestEveryCatalogueEntryBuildsItsReferenceShape(t *testing.T) {
	tiers := map[episodeharness.CatalogueID]bool{}
	healthyTier := map[string]bool{}
	for _, e := range episodeharness.Catalogue() {
		if e.Family() {
			continue // built per variant (day5_final_catalogue_test.go)
		}
		var b episodeharness.FaultChoice
		if !e.Healthy() {
			b = catalogueBinding(t, e.Actuator)
		}
		sc, err := e.Build(b)
		if err != nil {
			t.Fatalf("%s: %v", e.ID, err)
		}
		if sc.ID != e.Shape || sc.Plan.Traffic != e.Traffic || sc.Version != episodeharness.Version {
			t.Errorf("%s built %s traffic %+v", e.ID, sc.ID, sc.Plan.Traffic)
		}
		if e.Healthy() != (sc.Plan.Arm == episode.ArmHealthy) || (!e.Healthy() && sc.Plan.Faults[0].FaultID != e.Actuator) {
			t.Errorf("%s: arm/actuator mismatch", e.ID)
		}
		for n, v := range e.Params {
			if sc.Faults[0].Params[n] != v {
				t.Errorf("%s: param %s=%d, catalogue says %d", e.ID, n, sc.Faults[0].Params[n], v)
			}
		}
		// The executed scenario carries no catalogue identity: only the
		// reference shape reaches the plan, truth and BrainView paths.
		c, err := sc.Canonical()
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(c, []byte(e.ID)) || bytes.Contains(c, []byte("S-")) {
			t.Errorf("%s: catalogue identity in the scenario content", e.ID)
		}
		tiers[e.ID] = true
		if e.Healthy() {
			healthyTier[string(e.Traffic.Kind)] = true
		}
	}
	for _, id := range []episodeharness.CatalogueID{episodeharness.SHealthy, episodeharness.SKafkaBacklogGrowth,
		episodeharness.SRabbitBacklogGrowth, episodeharness.SDependencyTimeoutCascade} {
		if !tiers[id] {
			t.Errorf("mandatory catalogue scenario %s missing", id)
		}
	}
	// Every tier any faulted entry uses has its own healthy control, so load
	// alone never predicts a fault.
	for _, e := range episodeharness.Catalogue() {
		if !healthyTier[string(e.Traffic.Kind)] {
			t.Errorf("%s runs at tier %s, which has no healthy control", e.ID, e.Traffic.Kind)
		}
	}
}

func TestCatalogueRefusesAMismatchedBinding(t *testing.T) {
	e, ok := episodeharness.LookupCatalogue(episodeharness.SKafkaBacklogGrowth)
	if !ok {
		t.Fatal("missing entry")
	}
	if _, err := e.Build(catalogueBinding(t, actuator.ActuatorRabbitConsumerSlowdown)); !errors.Is(err, episodeharness.ErrInvalidScenario) {
		t.Fatalf("kafka scenario built from a rabbit binding: %v", err)
	}
	h, _ := episodeharness.LookupCatalogue(episodeharness.SHealthy)
	h.Actuator = actuator.ActuatorPodCrash
	if _, err := h.Build(catalogueBinding(t, actuator.ActuatorPodCrash)); !errors.Is(err, episodeharness.ErrInvalidScenario) {
		t.Fatalf("E1 built with an actuator: %v", err)
	}
	if _, ok := episodeharness.LookupCatalogue("S-UNKNOWN"); ok {
		t.Fatal("unknown catalogue id resolved")
	}
	// Mutating a returned entry never changes the catalogue.
	e.Params["partition"] = 7
	again, _ := episodeharness.LookupCatalogue(episodeharness.SKafkaBacklogGrowth)
	if again.Params["partition"] != -1 {
		t.Fatal("catalogue aliased its params")
	}
}

func TestOnlyTheCommonTrafficTiersAreAccepted(t *testing.T) {
	sc, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sc.WithTraffic(episodeharness.LoadTraffic); err != nil {
		t.Fatalf("load tier refused: %v", err)
	}
	odd := episodeharness.Traffic
	odd.BaseRPS = 13
	if _, err := sc.WithTraffic(odd); !errors.Is(err, episodeharness.ErrInvalidScenario) {
		t.Fatalf("arbitrary traffic accepted: %v", err)
	}
}
