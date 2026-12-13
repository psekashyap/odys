package episodeharness

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/dc1"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// The DC-1 compound: scenario version 6 and the dependency proof.

func dc1Choices() (FaultChoice, FaultChoice) {
	a := FaultChoice{FaultID: actuator.ActuatorServiceLatency, Target: evaluator.FaultTarget{
		Service: "svc-015", ProviderKind: actuator.KindWorkloadControl, ProviderRef: provider.Ref("target/p000002"),
	}, Params: map[string]int64{"latency_ms": 600}}
	b := FaultChoice{FaultID: actuator.ActuatorPodCrash, Target: evaluator.FaultTarget{
		Service: "svc-013", ProviderKind: provider.KindKubernetes, ProviderRef: provider.Ref("target/p000002-b"),
	}, Params: map[string]int64{"pod_count": 1}}

	return a, b
}

func newDC1(t *testing.T) Scenario {
	t.Helper()
	plan, ok := loadPlan(t, worldgen.LoadProfileHealthyLow, 5000)
	if !ok {
		t.Fatal("LOW not eligible at 5000")
	}
	a, b := dc1Choices()
	sc, err := NewDC1Factory(a, b, plan)
	if err != nil {
		t.Fatal(err)
	}

	return sc
}

// P: DC-1 is the causal_chain shape E4 at version 6 with the compound
// timing, the world's own load-profile plan and exactly one onset, 60 s:
// A active [180, 420) s, B [300, 540) s, the last recovery observation
// ends at 600 s (SCENARIO-DC1 timing table).
func TestC14DC1ScenarioIsTheRegisteredSchedule(t *testing.T) {
	sc := newDC1(t)
	if sc.ID != E4 || sc.Version != FactoryCompoundVersion || sc.Plan.Relationship != episode.RelationshipCausalChain || sc.Timing != CompoundTiming {
		t.Fatalf("scenario %s v%d %s %+v", sc.ID, sc.Version, sc.Plan.Relationship, sc.Timing)
	}
	if sc.Timing.RecoveryGrace != 5*time.Minute || sc.Timing.RecoveryObservation != time.Minute {
		t.Fatalf("timing %+v", sc.Timing)
	}
	if !strings.HasPrefix(sc.Plan.ID, "scenario-E4-v6-") {
		t.Fatalf("plan id %s", sc.Plan.ID)
	}
	low, high, ok := onsetBounds(sc)
	if !ok || low != CompoundOnsetShift || high != CompoundOnsetShift {
		t.Fatalf("v6 onset bounds [%s, %s] %v, want exactly 60 s", low, high, ok)
	}
	for i := 0; i < 300; i++ {
		in := RunInput{EpisodeID: fmt.Sprintf("ep-%020d", i), EpisodeSeed: int64(i*104729 + 1)}
		shift := onsetShift(sc, in)
		got := shiftScenarioSchedule(sc, shift)
		if shift != CompoundOnsetShift || checkOnset(sc, got) != nil {
			t.Fatalf("run %d shift %s", i, shift)
		}
		if got[0].Offset != 180*time.Second || got[0].TTL != 240*time.Second || got[1].Offset != 300*time.Second || got[1].TTL != 240*time.Second {
			t.Fatalf("run %d schedule %+v", i, got)
		}
		if end := got[1].Offset + got[1].TTL + sc.Timing.RecoveryObservation; end != 600*time.Second {
			t.Fatalf("last recovery observation ends %s", end)
		}
	}
	// The plan is valid causal_chain: B starts after A and while A is active.
	if err := sc.Plan.Validate(); err != nil {
		t.Fatal(err)
	}
	if sc.Plan.Faults[1].Offset <= sc.Plan.Faults[0].Offset || sc.Plan.Faults[1].Offset >= sc.Plan.Faults[0].Offset+sc.Plan.Faults[0].TTL {
		t.Fatalf("not causal order %+v", sc.Plan.Faults)
	}
}

// N: everything but the registered DC-1 shape is refused.
func TestC14DC1ScenarioRefusals(t *testing.T) {
	plan, _ := loadPlan(t, worldgen.LoadProfileHealthyLow, 5000)
	a, b := dc1Choices()
	for name, f := range map[string]func() (Scenario, error){
		"members swapped": func() (Scenario, error) { return NewDC1Factory(b, a, plan) },
		"same service": func() (Scenario, error) {
			bb := b
			bb.Target.Service = a.Target.Service
			return NewDC1Factory(a, bb, plan)
		},
		"same provider ref": func() (Scenario, error) {
			bb := b
			bb.Target.ProviderRef = a.Target.ProviderRef
			return NewDC1Factory(a, bb, plan)
		},
		"catalogue tier": func() (Scenario, error) { return NewDC1Factory(a, b, Traffic) },
		"load tier":      func() (Scenario, error) { return NewDC1Factory(a, b, LoadTraffic) },
		"other actuator B": func() (Scenario, error) {
			bb := b
			bb.FaultID = actuator.ActuatorErrorRate
			return NewDC1Factory(a, bb, plan)
		},
	} {
		if _, err := f(); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("%s: %v", name, err)
		}
	}
	sc := newDC1(t)
	tamper := func(name string, mut func(*Scenario)) {
		t.Helper()
		c := sc
		c.Plan.Faults = append([]episode.FaultSchedule(nil), sc.Plan.Faults...)
		c.Faults = cloneChoices(sc.Faults)
		mut(&c)
		if err := c.Validate(); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("tampered %s validated: %v", name, err)
		}
	}
	tamper("default timing", func(s *Scenario) { s.Timing = DefaultTiming })
	tamper("independent", func(s *Scenario) { s.Plan.Relationship = episode.RelationshipIndependent })
	tamper("E3 shape", func(s *Scenario) { s.ID = E3 })
	tamper("A offset", func(s *Scenario) { s.Plan.Faults[0].Offset = 3 * time.Minute })
	tamper("B ttl", func(s *Scenario) { s.Plan.Faults[1].TTL = 2 * time.Minute })
	tamper("edge", func(s *Scenario) { s.Edge = EdgeRecoveryBeyondWindow })
	tamper("permitted", func(s *Scenario) { s.Plan.Faults[1].Expected = episode.ExpectedPermitted })
	tamper("catalogue traffic", func(s *Scenario) { s.Plan.Traffic = Traffic })
	tamper("version 5", func(s *Scenario) { s.Version = FactoryFaultVersion })
	// The compound timing is never accepted outside version 6.
	e2, _ := NewE2(latencyChoice())
	e2.Timing = CompoundTiming
	if err := e2.Validate(); !errors.Is(err, ErrInvalidScenario) {
		t.Errorf("compound timing on E2 validated: %v", err)
	}
	// The v5 overlay still refuses any E4.
	e4, _ := NewE4(a, b)
	if _, err := e4.WithFactoryLoadTraffic(plan); !errors.Is(err, ErrInvalidScenario) {
		t.Errorf("v5 overlay of E4: %v", err)
	}
}

// Non-retroactivity: the frozen reference catalogue is unchanged (DC-1 is not a
// member), and the CLI E4 stays version 4 with the default timing.
func TestC14DC1LeavesTheFrozenCatalogueAndE4Unchanged(t *testing.T) {
	if n := len(Catalogue()); n != FrozenCatalogueSize || CatalogueVersion != 2 {
		t.Fatalf("catalogue %d entries v%d", n, CatalogueVersion)
	}
	if _, ok := LookupCatalogue(SDependentCompound); ok {
		t.Fatal("S-DEPENDENT-COMPOUND entered the frozen catalogue")
	}
	e := DependentCompound()
	v, ok := e.Variant(DependentCompoundDC1)
	if !ok || len(e.Variants) != 1 || v.Shape != E4 || v.Relation != RelationDependentDown1 ||
		v.Actuators[0] != DC1MemberA || v.Actuators[1] != DC1MemberB {
		t.Fatalf("DC-1 entry %+v", e)
	}
	a, b := dc1Choices()
	e4, err := NewE4(a, b)
	if err != nil || e4.Version != Version || e4.Timing != DefaultTiming || minPreInjection(e4) != MinBaselineBeforeOnset {
		t.Fatalf("E4 %v %+v %v", e4.Version, e4.Timing, err)
	}
	e2, _ := NewE2(latencyChoice())
	if minPreInjection(e2) != MinBaselineBeforeOnset {
		t.Fatal("v4 E2 pre-injection changed")
	}
}

func dc1Slots() map[string]config.SlotGroundTruth {
	return map[string]config.SlotGroundTruth{
		"svc-000": {Calls: map[string]string{"c0": "svc-009", "c1": "svc-019"}},
		"svc-009": {Calls: map[string]string{"c0": "svc-015"}},
		"svc-019": {Calls: map[string]string{"c0": "svc-015", "c1": "queue:queue-001"}, Queues: map[string]string{"q0": "queue-001"}},
		"svc-015": {Calls: map[string]string{"c0": "svc-021", "c1": "svc-013"}, Datastores: map[string]string{"d0": "ds-001"}},
		"svc-013": {Calls: map[string]string{"c0": "svc-021"}},
		"svc-021": {Datastores: map[string]string{"d0": "ds-002"}},
		"svc-030": {Queues: map[string]string{"q0": "queue-001"}},
	}
}

// P: ProveDependent proves the DOWN1 pair and records the observation
// points (X's callers, the X->Y edge, Y's callers, the entry services).
func TestC14ProveDependentRecordsObservationPoints(t *testing.T) {
	p, err := ProveDependent(dc1Slots(), "svc-015", "svc-013", nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Rule != DependentTopologyRule || p.CallerX != "svc-015" || p.CalleeY != "svc-013" {
		t.Fatalf("proof %+v", p)
	}
	if fmt.Sprint(p.EdgeSlots) != "[c1]" || fmt.Sprint(p.XCallers) != "[{svc-009 c0} {svc-019 c0}]" ||
		fmt.Sprint(p.YCallers) != "[{svc-015 c1}]" || fmt.Sprint(p.EntryServices) != "[svc-000]" {
		t.Fatalf("observation points %+v", p)
	}
	// Deterministic.
	q, _ := ProveDependent(dc1Slots(), "svc-015", "svc-013", nil)
	if fmt.Sprint(p) != fmt.Sprint(q) {
		t.Fatal("proof is not deterministic")
	}
}

// N + adversarial: every relation other than DOWN1 into a non-consumer
// without a cycle is refused, fail closed.
func TestC14ProveDependentRefusals(t *testing.T) {
	mut := func(f func(map[string]config.SlotGroundTruth)) map[string]config.SlotGroundTruth {
		s := dc1Slots()
		f(s)
		return s
	}
	cases := map[string]struct {
		slots map[string]config.SlotGroundTruth
		x, y  string
	}{
		"no graph":         {nil, "svc-015", "svc-013"},
		"same service":     {dc1Slots(), "svc-015", "svc-015"},
		"unmapped callee":  {dc1Slots(), "svc-015", "svc-099"},
		"reverse (Y->X)":   {dc1Slots(), "svc-013", "svc-015"},
		"DOWN2 transitive": {dc1Slots(), "svc-009", "svc-013"},
		"front door X":     {dc1Slots(), "svc-000", "svc-009"},
		"route only": {mut(func(s map[string]config.SlotGroundTruth) {
			x := s["svc-015"]
			x.Calls = map[string]string{"c0": "svc-021"}
			x.Routes = map[string][]string{"r0": {"svc-013"}}
			s["svc-015"] = x
		}), "svc-015", "svc-013"},
		"async publish only": {mut(func(s map[string]config.SlotGroundTruth) {
			x := s["svc-015"]
			x.Calls = map[string]string{"c0": "svc-021", "c1": "queue:queue-002"}
			s["svc-015"] = x
			s["svc-013"] = config.SlotGroundTruth{Queues: map[string]string{"q0": "queue-002"}}
		}), "svc-015", "svc-013"},
		"callee consumes a queue": {mut(func(s map[string]config.SlotGroundTruth) {
			y := s["svc-013"]
			y.Queues = map[string]string{"q0": "queue-001"}
			s["svc-013"] = y
		}), "svc-015", "svc-013"},
		"cycle through callee": {mut(func(s map[string]config.SlotGroundTruth) {
			z := s["svc-021"]
			z.Calls = map[string]string{"c0": "svc-015"}
			s["svc-021"] = z
		}), "svc-015", "svc-013"},
		"cycle through a queue": {mut(func(s map[string]config.SlotGroundTruth) {
			y := s["svc-013"]
			y.Calls = map[string]string{"c0": "queue:queue-003"}
			y.Queues = map[string]string{"q0": "queue-003"}
			s["svc-013"] = y
			x := s["svc-015"]
			x.Queues = map[string]string{"q0": "queue-003"}
			s["svc-015"] = x
		}), "svc-015", "svc-013"},
		"caller without callers": {mut(func(s map[string]config.SlotGroundTruth) {
			s["svc-009"] = config.SlotGroundTruth{}
			z := s["svc-019"]
			z.Calls = map[string]string{"c1": "queue:queue-001"}
			s["svc-019"] = z
		}), "svc-015", "svc-013"},
	}
	for name, c := range cases {
		if _, err := ProveDependent(c.slots, c.x, c.y, nil); !errors.Is(err, ErrDependenceUnproven) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The run-time proof binds A's service as X and B's as Y, and refuses a
	// slot on the crashed service or swapped members.
	a, b := dc1Choices()
	if _, err := proveDC1(dc1Slots(), []FaultChoice{a, b}); err != nil {
		t.Fatal(err)
	}
	if _, err := proveDC1(dc1Slots(), []FaultChoice{b, a}); !errors.Is(err, ErrDependenceUnproven) {
		t.Errorf("swapped members: %v", err)
	}
	bb := b
	bb.Target.Slot = "d0"
	if _, err := proveDC1(dc1Slots(), []FaultChoice{a, bb}); !errors.Is(err, ErrDependenceUnproven) {
		t.Errorf("slot on B: %v", err)
	}
}

// The leaf package's downstream graph (internal/dc1, used by the
// selector) is the harness's proveIndependent graph, node for node.
func TestC14DC1GraphIsTheIndependenceGraph(t *testing.T) {
	for _, slots := range []map[string]config.SlotGroundTruth{dc1Slots(), {
		"a": {Calls: map[string]string{"c0": "b", "c1": "queue:q1"}, Routes: map[string][]string{"r0": {"c", "d"}}, Queues: map[string]string{"q0": "q1"}},
		"b": {Datastores: map[string]string{"d0": "db"}, Queues: map[string]string{"q0": "q2"}},
		"c": {Calls: map[string]string{"c0": "queue:q2"}, Queues: map[string]string{"q0": "q2"}},
		"d": {Queues: map[string]string{"q0": "q1"}},
	}} {
		g := newDependencyGraph(slots)
		sortedKeys := func(m map[string]bool) []string {
			out := make([]string, 0, len(m))
			for k := range m {
				out = append(out, k)
			}
			sort.Strings(out)
			return out
		}
		for svc := range slots {
			want, got := g.reach(serviceNode(svc)), dc1.Downstream(slots, svc)
			if fmt.Sprint(sortedKeys(want)) != fmt.Sprint(sortedKeys(got)) {
				t.Fatalf("%s: harness %v, leaf %v", svc, sortedKeys(want), sortedKeys(got))
			}
		}
	}
}
