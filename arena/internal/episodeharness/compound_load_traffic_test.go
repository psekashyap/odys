package episodeharness_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// COMPOUND-LP (compound_load_traffic.go): the E3 F01-member compound (v10)
// and the E4 causal chain (v11) under their world's own load-profile plan,
// as versions 13 and 14.

// lpWorld is a world whose load profile is p derived at peak milli-rps.
func lpWorld(t *testing.T, p worldgen.HealthyLoadProfile, peak int64) (worldgen.WorldSpec, trafficprofile.Profile) {
	t.Helper()
	req, err := worldgen.DeriveLoadProfile(p, peak)
	if err != nil || !req.Eligible() {
		t.Fatalf("%s at %d: %v (eligible %v)", p, peak, err, req.Eligible())
	}
	plan, err := req.TrafficProfile()
	if err != nil {
		t.Fatal(err)
	}

	return worldgen.WorldSpec{LoadProfile: &req}, plan
}

type lpBase struct {
	name     string
	build    func(t *testing.T) episodeharness.Scenario
	version  int
	planHead string
}

func lpBases() []lpBase {
	return []lpBase{
		{"E3/v10", func(t *testing.T) episodeharness.Scenario { return e3v10(t, f5, f1) }, episodeharness.FactoryIndependentF01MemberVersion, "scenario-E3-v13-"},
		{"E4/v11", func(t *testing.T) episodeharness.Scenario { return e4v11(t, f3, f1) }, episodeharness.FactoryCausalChainVersion, "scenario-E4-v14-"},
	}
}

func TestCompoundLoadVersionsAreNew(t *testing.T) {
	seen := map[int]bool{}
	for _, v := range []int{episodeharness.Version, episodeharness.FactoryFaultVersion, episodeharness.FactoryCompoundVersion,
		episodeharness.FactoryIndependentCompoundVersion, episodeharness.ExperimentVersion, episodeharness.RetiredCausalChainVersion,
		episodeharness.IndependentF01MemberVersion, episodeharness.CausalChainVersion} {
		seen[v] = true
	}
	if episodeharness.FactoryIndependentF01MemberVersion != 13 || episodeharness.FactoryCausalChainVersion != 14 ||
		seen[episodeharness.FactoryIndependentF01MemberVersion] || seen[episodeharness.FactoryCausalChainVersion] {
		t.Fatalf("versions %d / %d collide with %v", episodeharness.FactoryIndependentF01MemberVersion, episodeharness.FactoryCausalChainVersion, seen)
	}
}

// The overlay changes only the traffic plan and the version: shape,
// schedule, timing, telemetry, bindings and the onset draw are the base
// version's; the base version's plan ID is untouched; the scenario deploys
// the world's load-profile spec.
func TestCompoundLoadOverlayChangesOnlyTrafficAndVersion(t *testing.T) {
	for _, b := range lpBases() {
		base := b.build(t)
		baseID := base.Plan.ID
		if base.DrivesWorldLoadProfile() || base.Plan.Traffic != episodeharness.Traffic {
			t.Fatalf("%s base drives %+v (load profile %v)", b.name, base.Plan.Traffic, base.DrivesWorldLoadProfile())
		}
		for _, c := range []struct {
			p    worldgen.HealthyLoadProfile
			peak int64
		}{
			{worldgen.LoadProfileHealthyLow, 2525},   // the cycle's sub-rps worlds
			{worldgen.LoadProfileHealthyLow, 5000},   // 1.25 rps
			{worldgen.LoadProfileHealthyHigh, 4000},  // 3.0 rps, exactly the ceiling
			{worldgen.LoadProfileHealthyBurst, 4000}, // base 1.2, peak 3.0
		} {
			_, plan := lpWorld(t, c.p, c.peak)
			s, err := base.WithFactoryLoadTraffic(plan)
			if err != nil {
				t.Fatalf("%s %s/%d: %v", b.name, c.p, c.peak, err)
			}
			if s.Version != b.version || s.Plan.Traffic != plan || s.Timing != base.Timing || !s.DrivesWorldLoadProfile() ||
				s.ID != base.ID || s.Plan.Relationship != base.Plan.Relationship || s.Edge != base.Edge {
				t.Fatalf("%s %s/%d: %s v%d traffic %+v timing %+v", b.name, c.p, c.peak, s.ID, s.Version, s.Plan.Traffic, s.Timing)
			}
			if !strings.HasPrefix(s.Plan.ID, b.planHead) || s.Plan.ID == baseID {
				t.Fatalf("%s plan id %s (base %s)", b.name, s.Plan.ID, baseID)
			}
			for i := range base.Plan.Faults {
				if s.Plan.Faults[i] != base.Plan.Faults[i] || s.Faults[i].Target != base.Faults[i].Target {
					t.Fatalf("%s fault %d moved: %+v vs %+v", b.name, i, s.Plan.Faults[i], base.Plan.Faults[i])
				}
			}
			if err := s.Validate(); err != nil {
				t.Fatalf("%s: %v", b.name, err)
			}
			for i := 0; i < 50; i++ {
				in := episodeharness.RunInput{EpisodeID: fmt.Sprintf("ep-lp-%016d", i), EpisodeSeed: int64(i*7919 + 3)}
				if a, z := episodeharness.OnsetShiftForTest(base, in), episodeharness.OnsetShiftForTest(s, in); a != z {
					t.Fatalf("%s run %d onset base %s overlay %s", b.name, i, a, z)
				}
			}
			if again, err := s.WithTelemetry(s.Telemetry); err != nil || again.Plan.ID != s.Plan.ID {
				t.Fatalf("%s WithTelemetry: %v %s", b.name, err, again.Plan.ID)
			}
			if _, err := s.WithExperimentOptions(episodeharness.ExperimentOptions{}); err == nil {
				t.Fatalf("%s v%d took experiment options", b.name, s.Version)
			}
			if _, err := s.WithFactoryLoadTraffic(plan); err == nil {
				t.Fatalf("%s v%d was overlaid twice", b.name, s.Version)
			}
		}
		if again := b.build(t); again.Plan.ID != baseID {
			t.Fatalf("%s base plan id moved: %s vs %s", b.name, again.Plan.ID, baseID)
		}
	}
}

// Above the guard's 3.0 rps front-door ceiling at any instant, or a common
// tier: refused, so a compound never runs faster than the ceiling.
func TestCompoundLoadOverlayRefusesAboveTheIngressCeiling(t *testing.T) {
	for _, b := range lpBases() {
		base := b.build(t)
		for _, c := range []struct {
			p    worldgen.HealthyLoadProfile
			peak int64
		}{
			{worldgen.LoadProfileHealthyNormal, 12000}, // 6.0 rps
			{worldgen.LoadProfileHealthyHigh, 4004},    // 3.003 rps
			{worldgen.LoadProfileHealthyBurst, 5000},   // base 1.5, peak 3.75
		} {
			w, plan := lpWorld(t, c.p, c.peak)
			if _, err := base.WithFactoryLoadTraffic(plan); !errors.Is(err, episodeharness.ErrInvalidScenario) || !strings.Contains(err.Error(), "ingress ceiling") {
				t.Fatalf("%s %s/%d (%+v): %v", b.name, c.p, c.peak, plan, err)
			}
			if _, err := episodeharness.CompoundLoadTraffic(w); err == nil || !strings.Contains(err.Error(), "ingress ceiling") {
				t.Fatalf("%s/%d: CompoundLoadTraffic %v", c.p, c.peak, err)
			}
		}
		for _, tier := range []trafficprofile.Profile{episodeharness.Traffic, episodeharness.LoadTraffic, {Kind: trafficprofile.Normal, BaseRPS: 2.0005}} {
			if _, err := base.WithFactoryLoadTraffic(tier); !errors.Is(err, episodeharness.ErrInvalidScenario) {
				t.Fatalf("%s tier %+v: %v", b.name, tier, err)
			}
		}
	}
}

// CompoundLoadTraffic is exactly the world's load-profile plan, and a
// world without a usable one has none.
func TestCompoundLoadTrafficIsTheWorldPlan(t *testing.T) {
	w, plan := lpWorld(t, worldgen.LoadProfileHealthyLow, 2525)
	got, err := episodeharness.CompoundLoadTraffic(w)
	if err != nil || got != plan || got.Kind != trafficprofile.Low || got.BaseRPS >= 1 {
		t.Fatalf("plan %+v (want %+v): %v", got, plan, err)
	}
	if _, err := episodeharness.CompoundLoadTraffic(worldgen.WorldSpec{}); err == nil || !strings.Contains(err.Error(), "no load profile") {
		t.Fatalf("no load profile: %v", err)
	}
	inel := *w.LoadProfile
	inel.Eligibility, inel.IneligibleReason = "INELIGIBLE", "test"
	if _, err := episodeharness.CompoundLoadTraffic(worldgen.WorldSpec{LoadProfile: &inel}); err == nil {
		t.Fatal("an ineligible load profile has a plan")
	}
}

// A tampered overlay does not validate.
func TestCompoundLoadOverlayValidateRefusesTampering(t *testing.T) {
	_, low := lpWorld(t, worldgen.LoadProfileHealthyLow, 5000)
	_, high := lpWorld(t, worldgen.LoadProfileHealthyNormal, 12000)
	for _, b := range lpBases() {
		good, err := b.build(t).WithFactoryLoadTraffic(low)
		if err != nil {
			t.Fatal(err)
		}
		other := episodeharness.DefaultTiming
		if good.Timing == other {
			other = episodeharness.CompoundTiming
		}
		for name, mut := range map[string]func(*episodeharness.Scenario){
			"tier traffic": func(s *episodeharness.Scenario) { s.Plan.Traffic = episodeharness.Traffic },
			"over ceiling": func(s *episodeharness.Scenario) { s.Plan.Traffic = high },
			"other timing": func(s *episodeharness.Scenario) { s.Timing = other },
			"moved fault": func(s *episodeharness.Scenario) {
				s.Plan.Faults = append([]episode.FaultSchedule(nil), s.Plan.Faults...)
				s.Plan.Faults[1].Offset += time.Second
			},
			"base version": func(s *episodeharness.Scenario) { s.Version = b.build(t).Version },
		} {
			bad := good
			mut(&bad)
			if err := bad.Validate(); err == nil {
				t.Errorf("%s v%d with %s validated", b.name, good.Version, name)
			}
		}
	}
	// A version-13 E4 or a version-14 E3 is not a scenario.
	e4lp, err := e4v11(t, f3, f1).WithFactoryLoadTraffic(low)
	if err != nil {
		t.Fatal(err)
	}
	e4lp.Version = episodeharness.FactoryIndependentF01MemberVersion
	if err := e4lp.Validate(); err == nil {
		t.Error("an E4 v13 validated")
	}
	e3lp, err := e3v10(t, f5, f1).WithFactoryLoadTraffic(low)
	if err != nil {
		t.Fatal(err)
	}
	e3lp.Version = episodeharness.FactoryCausalChainVersion
	if err := e3lp.Validate(); err == nil {
		t.Error("an E3 v14 validated")
	}
}

// The DC-1 v2 chain F02 > F01 stays behind the run-level gate as v14.
func TestCompoundLoadOverlayKeepsTheGateShape(t *testing.T) {
	_, low := lpWorld(t, worldgen.LoadProfileHealthyLow, 2525)
	sc, err := e4v11(t, f2, f1).WithFactoryLoadTraffic(low)
	if err != nil {
		t.Fatal(err)
	}
	if compound, err := episodeharness.GateShape(sc); err != nil || !compound {
		t.Fatalf("v%d gate shape: compound %v %v", sc.Version, compound, err)
	}
	e3lp, err := e3v10(t, f5, f1).WithFactoryLoadTraffic(low)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := episodeharness.GateShape(e3lp); err == nil {
		t.Fatal("the gate applies to an E3 v13")
	}
}

// The run-time rules are the base version's: under v14 the F01 effect
// member's recovery read is deferred to post-cause traffic exactly as under
// v11 (TestE4V11DefersTheF01RecoveryReadUntilTheCauseIsRemoved).
func TestE4V14DefersTheF01RecoveryReadLikeV11(t *testing.T) {
	// The fake environment exercises int(BaseRPS) operations per tick, so the
	// run uses the 3.0 rps plan (the ceiling) to carry traffic at all.
	_, low := lpWorld(t, worldgen.LoadProfileHealthyHigh, 4000)
	sc, err := e4v11(t, f3, f1).WithFactoryLoadTraffic(low)
	if err != nil {
		t.Fatal(err)
	}
	r, _, res, err := runGated(t, sc, "ep-e4v14-defer-0001", noTraffic, recovered)
	archived(t, r, sc, res, err)
	withinTimeline(t, sc, res)
	cause, eff, rep := causeAndEffect(t, res)
	if eff.Effect == nil || eff.Effect.StopReason != episodeharness.StopEffectEstablished || eff.Recovery == nil ||
		eff.RecoveryAnchor != episodeharness.RecoveryAnchorAfterCauseRemoval ||
		!eff.Recovery.Start.Equal(cause.ClearedAt.Add(episodeharness.CausalChainPostCauseOffset).UTC()) ||
		rep.Outcome.Recovery != episode.RecoveryRecovered {
		t.Fatalf("v14 effect %+v outcome %+v (cause cleared %s)", eff, rep.Outcome, cause.ClearedAt)
	}
}

// Under v13 the F01 member keeps the single-family member rule exactly as under v10
// (TestE3V10F01MemberRecoversAfterItsEffect).
func TestE3V13F01MemberRecoversLikeV10(t *testing.T) {
	_, low := lpWorld(t, worldgen.LoadProfileHealthyHigh, 4000) // int(BaseRPS) ops per fake tick
	sc, err := e3v10(t, f5, f1).WithFactoryLoadTraffic(low)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := e3ReplayRig(t, harnesstest.E3PodCrashTimeline())
	res, err := r.run(sc, "ep-e3v13-ic2-0001")
	archived(t, r, sc, res, err)
	_, b, _, repB := memberAB(t, res)
	if b.Effect == nil || b.Effect.StopReason != episodeharness.StopEffectEstablished || b.RecoveryAnchor != episodeharness.RecoveryAnchorEffectEnd ||
		repB.Outcome.Recovery != episode.RecoveryRecovered || res.Verdict.Validity != episode.Valid {
		t.Fatalf("v13 member b %+v outcome %+v verdict %+v", b, repB.Outcome, res.Verdict)
	}
}
