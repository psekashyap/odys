package main

import (
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Fixed Factory timing (INTERFACES section 6): factory-run's bare E2 runs as
// the FactoryFaultVersion overlay of the world's own load-profile plan, held
// to the 600 s backstop in the 17 min window, and its timeline fits the
// policy's 3599 s maximum run with cleanup.
func TestFactoryRunE2IsTheBackstopOverlay(t *testing.T) {
	cfg := day5EpisodeConfig()
	sc, err := buildScenario(episodeharness.E2, []string{actuator.ActuatorRedisLatency}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		t.Fatal(err)
	}
	if bundle.World.LoadProfile == nil {
		t.Skip("the fixture world has no load profile")
	}
	v5, err := factoryBackstopScenario(sc, bundle.World)
	if err != nil {
		t.Fatal(err)
	}
	f := v5.Plan.Faults[0]
	if v5.Version != episodeharness.FactoryFaultVersion || f.TTL != 600*time.Second || v5.Plan.ObservationWindow != 17*time.Minute ||
		!worldgen.IsHealthyLoadProfileTraffic(v5.Plan.Traffic) {
		t.Fatalf("overlay v%d %+v window %s traffic %+v", v5.Version, f, v5.Plan.ObservationWindow, v5.Plan.Traffic)
	}
	if got := factoryTimeline(v5); got != 21*time.Minute || got+cleanupTimeout > 3599*time.Second {
		t.Fatalf("timeline %s", got)
	}
	noProfile := bundle.World
	noProfile.LoadProfile = nil
	if _, err := factoryBackstopScenario(sc, noProfile); err == nil {
		t.Fatal("a world without a load profile was overlaid")
	}
}

// The backstop overlay drives the world's own load-profile plan, whose rate is
// fractional by design: the plain factory-run path (no Factory-v4 context, no
// options) must deploy it as the load-profile spec, not refuse it as a
// non-whole rate (live smoke F03, 2026-12-07: "traffic rate 0.455 is not a
// whole number of requests per second").
func TestBackstopOverlayDeploysTheWorldLoadProfileEvenAtAFractionalRate(t *testing.T) {
	fractional := func(r worldgen.LoadProfileRequest) bool {
		return r.Eligible() && r.TargetMilliRPS%1000 != 0
	}
	cfg, bundle := factoryConfig(t, worldgen.LoadProfileHealthyLow, fractional)
	sc, err := buildScenario(episodeharness.E2, []string{actuator.ActuatorRedisLatency}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	v5, err := factoryBackstopScenario(sc, bundle.World)
	if err != nil {
		t.Fatal(err)
	}
	if rate := v5.Plan.Traffic.BaseRPS; rate == float64(int(rate)) {
		t.Fatalf("fixture rate %g is not fractional", rate)
	}
	spec, err := episodeSpec(cfg.Episode.World, v5, "ep-backstop-frac", false)
	if err != nil {
		t.Fatalf("the backstop overlay's fractional plan was refused: %v", err)
	}
	if want := cfg.Episode.World.LoadProfileSpec("ep-backstop-frac"); !spec.LoadProfileTraffic || spec.LoadProfile != want.LoadProfile ||
		spec.Validate() != nil {
		t.Fatalf("deploy spec %+v is not the load-profile spec", spec)
	}
}
