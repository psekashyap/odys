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
// to the 900 s backstop in the 22 min window, and its timeline fits the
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
	if v5.Version != episodeharness.FactoryFaultVersion || f.TTL != 900*time.Second || v5.Plan.ObservationWindow != 22*time.Minute ||
		!worldgen.IsHealthyLoadProfileTraffic(v5.Plan.Traffic) {
		t.Fatalf("overlay v%d %+v window %s traffic %+v", v5.Version, f, v5.Plan.ObservationWindow, v5.Plan.Traffic)
	}
	if got := factoryTimeline(v5); got != 26*time.Minute || got+cleanupTimeout > 3599*time.Second {
		t.Fatalf("timeline %s", got)
	}
	noProfile := bundle.World
	noProfile.LoadProfile = nil
	if _, err := factoryBackstopScenario(sc, noProfile); err == nil {
		t.Fatal("a world without a load profile was overlaid")
	}
}
