package episodeharness

import (
	"errors"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// E (plan part): a healthy scenario runs the Factory-v4 healthy
// load-profile plans derived from a world's safe peak, the burst plan as a
// BURSTY operating condition; a faulted scenario never does, and nothing
// outside the closed derivable set is a plan.
func TestFactoryV4HealthyScenarioRunsTheLoadProfilePlans(t *testing.T) {
	e1, err := NewE1()
	if err != nil {
		t.Fatal(err)
	}
	// A 40 rps safe peak, and a 2.345 rps one whose plans run at exact
	// fractional rates (LOW 0.586 rps, below one request per second).
	for _, peak := range []int64{40_000, 2345} {
		ids := map[string]bool{}
		for _, p := range worldgen.HealthyLoadProfiles() {
			req, err := worldgen.DeriveLoadProfile(p, peak)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := req.TrafficProfile()
			if err != nil {
				t.Fatal(err)
			}
			s, err := e1.WithHealthyLoadTraffic(plan)
			if err != nil {
				t.Fatalf("%s: %v", p, err)
			}
			if err := s.Validate(); err != nil {
				t.Fatalf("%s: %v", p, err)
			}
			if s.Plan.Traffic != plan {
				t.Fatalf("%s: plan traffic %+v", p, s.Plan.Traffic)
			}
			want := episode.VariantSteady
			switch plan.Kind {
			case trafficprofile.HighSafe:
				want = episode.VariantHigh
			case trafficprofile.Burst:
				want = episode.VariantBursty
			}
			if s.Plan.Variant != want {
				t.Fatalf("%s: variant %s want %s", p, s.Plan.Variant, want)
			}
			ids[s.Plan.ID] = true
		}
		// QUEUE and DB pressure share one plan (HIGH_SAFE at 70%): five
		// distinct plans for six profiles.
		if len(ids) != 5 {
			t.Fatalf("peak %d: %d distinct plan identities for the six profiles", peak, len(ids))
		}
	}

	// NORMAL is at most 50% of the 100 rps driver ceiling: 60 is no plan.
	if _, err := e1.WithHealthyLoadTraffic(trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 60}); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("a plan outside the closed set: %v", err)
	}

	e2, err := NewE2(testChoice(t))
	if err != nil {
		t.Fatal(err)
	}
	burstReq, _ := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyBurst, 40_000)
	burst, _ := burstReq.TrafficProfile()
	if _, err := e2.WithHealthyLoadTraffic(burst); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("a faulted scenario took a healthy load-profile plan: %v", err)
	}
	e2.Plan.Traffic = burst
	if err := e2.Validate(); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("a faulted plan at a healthy load-profile tier validated: %v", err)
	}
}
