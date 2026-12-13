package main

import (
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// COMPOUND-LP: factory-run runs the compounds (E3, E3/v10, E4/v11) under
// their world's own load-profile plan, exactly as the bare E2 runs its
// backstop overlay, and deploys that plan as the world's load-profile spec.

func TestFactoryCompoundOverlayTokens(t *testing.T) {
	for _, tc := range []struct {
		id      episodeharness.ID
		version int
		want    bool
	}{
		{episodeharness.E3, 0, true},
		{episodeharness.E3, episodeharness.IndependentF01MemberVersion, true},
		{episodeharness.E4, episodeharness.CausalChainVersion, true},
		{episodeharness.E4, 0, false}, {episodeharness.E2, 0, false}, {episodeharness.E1, 0, false}, {episodeharness.E5, 0, false},
	} {
		if got := factoryCompoundOverlay(tc.id, tc.version); got != tc.want {
			t.Errorf("%s v%d: overlay %v", tc.id, tc.version, got)
		}
	}
}

// Every compound token becomes its load-profile overlay of the world's own
// plan (the plan factory-plan reports): schedule and timing unchanged, and
// the deploy spec is the world's load-profile spec at its fractional rate.
func TestFactoryCompoundRunsTheWorldLoadProfile(t *testing.T) {
	sub := func(r worldgen.LoadProfileRequest) bool { return r.Eligible() && r.TargetMilliRPS < 1000 }
	cfg, bundle := factoryConfig(t, worldgen.LoadProfileHealthyLow, sub)
	cfg = withVersionedBindings(cfg)
	plan, err := episodeharness.CompoundLoadTraffic(bundle.World)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := bundle.World.LoadProfile.TrafficProfile(); plan != want || plan.BaseRPS >= 1 {
		t.Fatalf("plan %+v, world plan %+v", plan, want)
	}
	faults := []string{actuator.ActuatorErrorRate, actuator.ActuatorPodCrash}
	for _, tc := range []struct {
		id      episodeharness.ID
		token   int
		version int
	}{
		{episodeharness.E3, 0, episodeharness.FactoryIndependentCompoundVersion},
		{episodeharness.E3, episodeharness.IndependentF01MemberVersion, episodeharness.FactoryIndependentF01MemberVersion},
		{episodeharness.E4, episodeharness.CausalChainVersion, episodeharness.FactoryCausalChainVersion},
	} {
		bare, err := buildScenario(tc.id, faults, cfg)
		if err != nil {
			t.Fatal(err)
		}
		base, err := factoryVersioned(bare, tc.token)
		if err != nil {
			t.Fatal(err)
		}
		sc, err := factoryCompoundLoadScenario(base, bundle.World)
		if err != nil {
			t.Fatalf("%s v%d: %v", tc.id, tc.token, err)
		}
		if sc.Version != tc.version || sc.Plan.Traffic != plan || sc.Timing != base.Timing || !sc.DrivesWorldLoadProfile() {
			t.Fatalf("%s v%d: overlay v%d traffic %+v timing %+v", tc.id, tc.token, sc.Version, sc.Plan.Traffic, sc.Timing)
		}
		for i := range base.Plan.Faults {
			if sc.Plan.Faults[i] != base.Plan.Faults[i] {
				t.Fatalf("%s v%d schedule moved", tc.id, tc.token)
			}
		}
		if factoryTimeline(sc) != factoryTimeline(base) {
			t.Fatalf("%s v%d timeline %s vs %s", tc.id, tc.token, factoryTimeline(sc), factoryTimeline(base))
		}
		spec, err := episodeSpec(cfg.Episode.World, sc, "ep-compound-lp", false)
		if err != nil {
			t.Fatalf("%s v%d: the load-profile plan was refused: %v", tc.id, tc.token, err)
		}
		if want := cfg.Episode.World.LoadProfileSpec("ep-compound-lp"); !spec.LoadProfileTraffic || spec.LoadProfile != want.LoadProfile ||
			spec.Validate() != nil {
			t.Fatalf("%s v%d deploy spec %+v is not the load-profile spec", tc.id, tc.token, spec)
		}
		// The tier scenario still deploys its whole-number steady plan.
		if spec, err := episodeSpec(cfg.Episode.World, base, "ep-compound-tier", false); err != nil || spec.LoadProfileTraffic {
			t.Fatalf("%s v%d tier spec %+v %v", tc.id, tc.token, spec, err)
		}
	}
	noProfile := bundle.World
	noProfile.LoadProfile = nil
	if _, err := factoryCompoundLoadScenario(episodeharness.Scenario{}, noProfile); err == nil || !strings.Contains(err.Error(), "no load profile") {
		t.Fatalf("no load profile: %v", err)
	}
}

// A world whose load-profile plan exceeds the guard's 3.0 rps ingress
// ceiling is refused by factory-run before anything is touched.
func TestFactoryCompoundRefusesAPlanAboveTheIngressCeiling(t *testing.T) {
	fast := func(r worldgen.LoadProfileRequest) bool { return r.Eligible() && r.TargetMilliRPS > 3000 }
	cfg, _ := factoryConfig(t, worldgen.LoadProfileHealthyNormal, fast)
	cfg = withVersionedBindings(cfg)
	d, k, _ := factoryRunDeps(t, cfg, nil)
	code, out, errOut := invoke(t, d, "factory-run", "E4/v11", "ep-f-lp-fast", "7", actuator.ActuatorErrorRate, actuator.ActuatorPodCrash)
	if code == exitOK || out != "" || !strings.Contains(errOut, "ingress ceiling") || len(k.calls) != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q kubectl %v", code, out, errOut, k.calls)
	}
}

// withVersionedBindings binds F-ERROR-RATE on svc-001 and F-POD-CRASH on
// svc-002 (two services: E3, E3/v10; a direct callee or not, the E4 relation
// rule is the executor's own and judged separately).
func withVersionedBindings(cfg live.Config) live.Config {
	v := versionedWorldConfig("svc-002")
	v.Episode.World = cfg.Episode.World

	return v
}
