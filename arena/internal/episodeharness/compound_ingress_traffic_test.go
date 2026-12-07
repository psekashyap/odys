package episodeharness

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/factory/guardbridge"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// COMPOUND-IC-V2: the E3 front-door rate override (compound_e3_traffic.go).

// e3icPair is the independent F05 + F09 pair on two different services.
func e3icPair() (FaultChoice, FaultChoice) {
	a := FaultChoice{FaultID: actuator.ActuatorRedisLatency, Target: evaluator.FaultTarget{
		Service: "svc-007", Slot: "d0", ProviderKind: provider.KindRedis, ProviderRef: provider.Ref("target/p000001"),
	}, Params: map[string]int64{"latency_ms": 400}}
	b := FaultChoice{FaultID: actuator.ActuatorMinIOLatency, Target: evaluator.FaultTarget{
		Service: "svc-019", Slot: "d1", ProviderKind: actuator.KindMinIO, ProviderRef: provider.Ref("target/p000002"),
	}, Params: map[string]int64{"latency_ms": 400}}

	return a, b
}

func e3icBase(t *testing.T) Scenario {
	t.Helper()
	a, b := e3icPair()
	s, err := NewE3(a, b)
	if err != nil {
		t.Fatal(err)
	}

	return s
}

func e3icPlan(t *testing.T, p worldgen.HealthyLoadProfile, peak int64) trafficprofile.Profile {
	t.Helper()
	plan, ok := loadPlan(t, p, peak)
	if !ok {
		t.Fatalf("%s at %d is not eligible", p, peak)
	}

	return plan
}

// The ceiling the override enforces is the guard's own front-door ceiling.
func TestE3ICIngressCeilingIsTheGuardCeiling(t *testing.T) {
	if got := guardbridge.Ceilings["ingress_rps_max"]; got != IndependentCompoundIngressCeilingRPS {
		t.Fatalf("guard ingress ceiling %v, override bound %v", got, IndependentCompoundIngressCeilingRPS)
	}
}

// Default unchanged: without the override an E3 is the v4 scenario at the
// 10 rps tier (its digest stays pinned by TestScenarioDigestsArePinned).
func TestE3ICDefaultIsTheTenRPSTier(t *testing.T) {
	s := e3icBase(t)
	if s.Version != Version || s.Plan.Traffic != Traffic || Traffic.BaseRPS != 10 || s.Timing != DefaultTiming {
		t.Fatalf("default E3: version %d traffic %+v timing %+v", s.Version, s.Plan.Traffic, s.Timing)
	}
	if !strings.HasPrefix(s.Plan.ID, fmt.Sprintf("scenario-E3-v%d-", Version)) {
		t.Fatalf("plan id %s", s.Plan.ID)
	}
}

// The override reuses WithFactoryLoadTraffic: only traffic and version change.
func TestE3ICOverrideChangesOnlyTrafficAndVersion(t *testing.T) {
	base := e3icBase(t)
	for _, c := range []struct {
		p    worldgen.HealthyLoadProfile
		peak int64
	}{
		{worldgen.LoadProfileHealthyLow, 5000},    // 1.25 rps
		{worldgen.LoadProfileHealthyNormal, 4000}, // 2.0 rps
		{worldgen.LoadProfileHealthyHigh, 4000},   // 3.0 rps, exactly the ceiling
		{worldgen.LoadProfileHealthyBurst, 4000},  // base 1.2, peak 3.0
	} {
		plan := e3icPlan(t, c.p, c.peak)
		s, err := base.WithFactoryLoadTraffic(plan)
		if err != nil {
			t.Fatalf("%s/%d: %v", c.p, c.peak, err)
		}
		if s.Version != FactoryIndependentCompoundVersion || s.Plan.Traffic != plan || s.Timing != DefaultTiming {
			t.Fatalf("%s/%d: version %d traffic %+v timing %+v", c.p, c.peak, s.Version, s.Plan.Traffic, s.Timing)
		}
		if !strings.HasPrefix(s.Plan.ID, "scenario-E3-v7-") || s.Plan.ID == base.Plan.ID {
			t.Fatalf("plan id %s (base %s)", s.Plan.ID, base.Plan.ID)
		}
		if s.Plan.Relationship != episode.RelationshipIndependent || len(s.Plan.Faults) != 2 {
			t.Fatalf("relationship %s, %d faults", s.Plan.Relationship, len(s.Plan.Faults))
		}
		for i := range s.Plan.Faults {
			if s.Plan.Faults[i] != base.Plan.Faults[i] {
				t.Fatalf("fault %d schedule changed: %+v vs %+v", i, s.Plan.Faults[i], base.Plan.Faults[i])
			}
		}
		if err := s.Validate(); err != nil {
			t.Fatal(err)
		}
		// The onset rule is E3's own: the whole schedule shifts by [0, 60 s].
		lo, hi, ok := onsetBounds(s)
		blo, bhi, bok := onsetBounds(base)
		if lo != blo || hi != bhi || ok != bok || lo != 0 || hi != time.Minute {
			t.Fatalf("onset bounds [%s,%s] (base [%s,%s])", lo, hi, blo, bhi)
		}
		// Idempotent through the other content options.
		if again, err := s.WithTelemetry(s.Telemetry); err != nil || again.Plan.ID != s.Plan.ID {
			t.Fatalf("WithTelemetry: %v %s", err, again.Plan.ID)
		}
	}
}

func TestE3ICOverrideRefusesAboveTheIngressCeiling(t *testing.T) {
	base := e3icBase(t)
	for _, c := range []struct {
		p    worldgen.HealthyLoadProfile
		peak int64
	}{
		{worldgen.LoadProfileHealthyNormal, 12000}, // 6.0 rps
		{worldgen.LoadProfileHealthyHigh, 4004},    // 3.003 rps
		{worldgen.LoadProfileHealthyBurst, 5000},   // base 1.5, peak 3.75
	} {
		plan := e3icPlan(t, c.p, c.peak)
		if _, err := base.WithFactoryLoadTraffic(plan); !errors.Is(err, ErrInvalidScenario) || !strings.Contains(err.Error(), "ingress ceiling") {
			t.Fatalf("%s/%d (%+v): %v", c.p, c.peak, plan, err)
		}
	}
	for _, tier := range []trafficprofile.Profile{Traffic, LoadTraffic, {Kind: trafficprofile.Normal, BaseRPS: 2.0005}} { // the tiers, and a rate no load-profile derivation yields
		if _, err := base.WithFactoryLoadTraffic(tier); !errors.Is(err, ErrInvalidScenario) {
			t.Fatalf("tier %+v: %v", tier, err)
		}
	}
}

func TestE3ICValidateRefusesATamperedOverride(t *testing.T) {
	good, err := e3icBase(t).WithFactoryLoadTraffic(e3icPlan(t, worldgen.LoadProfileHealthyLow, 5000))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*Scenario){
		"tier traffic":     func(s *Scenario) { s.Plan.Traffic = Traffic },
		"over ceiling":     func(s *Scenario) { s.Plan.Traffic = e3icPlan(t, worldgen.LoadProfileHealthyNormal, 12000) },
		"moved fault":      func(s *Scenario) { s.Plan.Faults[1].Offset += time.Minute },
		"longer ttl":       func(s *Scenario) { s.Plan.Faults[0].TTL += time.Minute },
		"compound timing":  func(s *Scenario) { s.Timing = CompoundTiming },
		"same service":     func(s *Scenario) { s.Faults[1].Target.Service = s.Faults[0].Target.Service },
		"causal chain":     func(s *Scenario) { s.Plan.Relationship = episode.RelationshipCausalChain },
		"permitted effect": func(s *Scenario) { s.Plan.Faults[0].Expected = episode.ExpectedPermitted },
	}
	for name, mutate := range cases {
		s := good
		s.Plan.Faults = append([]episode.FaultSchedule(nil), good.Plan.Faults...)
		s.Faults = cloneChoices(good.Faults)
		mutate(&s)
		if id, err := s.planID(); err == nil {
			s.Plan.ID = id
		}
		if err := s.Validate(); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// E2 keeps its overlay exactly; every other shape is still refused.
func TestE3ICOtherShapesUnchanged(t *testing.T) {
	plan := e3icPlan(t, worldgen.LoadProfileHealthyLow, 5000)
	e2, err := NewE2(latencyChoice())
	if err != nil {
		t.Fatal(err)
	}
	if s, err := e2.WithFactoryLoadTraffic(plan); err != nil || s.Version != FactoryFaultVersion {
		t.Fatalf("E2 overlay: %v version %d", err, s.Version)
	}
	a, b := e3icPair()
	e4, err := NewE4(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e4.WithFactoryLoadTraffic(plan); err == nil || !strings.Contains(err.Error(), "single-fault E2 scenario only") {
		t.Fatalf("E4: %v", err)
	}
	e1, err := NewE1()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e1.WithFactoryLoadTraffic(plan); err == nil {
		t.Fatal("E1 accepted the fault overlay")
	}
}
