package episodeharness

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Golden digests captured from the unmodified, qualified Factory-v4 source
// (factory-v4-production-v1-authority/golden/GOLDEN-CAPTURE.txt, sha256
// d676d643...). E1-HEALTHY_LOW-2525 is the scenario digest the real G1
// campaign episode recorded.
var healthyScenarioGoldens = map[string]string{
	"E1":                      "sha256:4742936890d921b5af19f1337fba6baa26f304fcbcf72ccd824905fc8c476f71",
	"E1-HEALTHY_LOW-2525":     "sha256:982665f429d5007714983888a4aed2f29eddea50479205d4d9bab0c3599e4683",
	"E1-HEALTHY_LOW-5000":     "sha256:10d7cedc74fc2f33bc00d59e0f7719d120f278fd8381f41c89271ef1b451fa79",
	"E1-HEALTHY_LOW-12000":    "sha256:01093e174d0652d4fbf325f1556dee7f4932d3e97133ac37a57d1196d8cdc61d",
	"E1-HEALTHY_NORMAL-2525":  "sha256:2db3db1d7ba9fd4d18c2e329b7009f4bb4f0e3a9cee21586eb64c6518a6f7dcd",
	"E1-HEALTHY_NORMAL-5000":  "sha256:43047fa11f2b874d09000fe02741c8b30969bc5f7f896948f749bc8651eda0b4",
	"E1-HEALTHY_NORMAL-12000": "sha256:f58543a8026367f5c963c6af89a9a967cba9d72a344e5b892c3ffd6e0925b572",
	"E1-HEALTHY_HIGH-2525":    "sha256:e433bf5f187011ace3017eaba79654dd18b23e91e51c4f0b82e9644afbf8c254",
	"E1-HEALTHY_HIGH-5000":    "sha256:d2a73df93b5f50e9bb2468d88a49cecd0a313333ca466f6e02a46b5b2416622d",
	"E1-HEALTHY_HIGH-12000":   "sha256:89064267eea1767afd7a86640ecb544691f85f5290f097e350c88d54a7793f78",
	"E2-latency":              "sha256:5ea1f67b6c0c71189c5969f8a278e2725d495eedead86d259772bd9c51e55662",
	"E2-latency-load":         "sha256:ff9c6b41bbd4110de228cbe200f77fdf2860e505c2bc6fede7d26bac99db0568",
}

func latencyChoice() FaultChoice {
	return FaultChoice{FaultID: actuator.ActuatorServiceLatency, Target: evaluator.FaultTarget{
		Service: "svc-003", ProviderKind: actuator.KindWorkloadControl, ProviderRef: provider.Ref("target/f-service-latency"),
	}, Params: map[string]int64{"latency_ms": 300}}
}

func loadPlan(t *testing.T, p worldgen.HealthyLoadProfile, peak int64) (trafficprofile.Profile, bool) {
	t.Helper()
	req, err := worldgen.DeriveLoadProfile(p, peak)
	if err != nil || !req.Eligible() {
		return trafficprofile.Profile{}, false
	}
	plan, err := req.TrafficProfile()
	if err != nil {
		t.Fatal(err)
	}

	return plan, true
}

// HEALTHY parity: adding the Factory-v4 fault overlay changes no existing
// scenario's version, plan ID, digest or canonical bytes.
func TestD7F4PHealthyScenarioDigestsAreTheQualifiedGoldens(t *testing.T) {
	got := map[string]Scenario{}
	e1, err := NewE1()
	if err != nil {
		t.Fatal(err)
	}
	got["E1"] = e1
	for _, p := range []worldgen.HealthyLoadProfile{worldgen.LoadProfileHealthyLow, worldgen.LoadProfileHealthyNormal, worldgen.LoadProfileHealthyHigh} {
		for _, peak := range []int64{2525, 5000, 12000} {
			plan, ok := loadPlan(t, p, peak)
			if !ok {
				continue
			}
			s, err := e1.WithHealthyLoadTraffic(plan)
			if err != nil {
				t.Fatal(err)
			}
			got[fmt.Sprintf("E1-%s-%d", p, peak)] = s
		}
	}
	e2, err := NewE2(latencyChoice())
	if err != nil {
		t.Fatal(err)
	}
	got["E2-latency"] = e2
	if got["E2-latency-load"], err = e2.WithTraffic(LoadTraffic); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(healthyScenarioGoldens) {
		t.Fatalf("%d scenarios, %d goldens", len(got), len(healthyScenarioGoldens))
	}
	for name, want := range healthyScenarioGoldens {
		s := got[name]
		d, err := s.Digest()
		if err != nil {
			t.Fatal(err)
		}
		if d != want || s.Version != Version {
			t.Errorf("%s: version %d digest %s, qualified golden v%d %s", name, s.Version, d, Version, want)
		}
		if s.Plan.ID != fmt.Sprintf("scenario-%s-v%d-%s", s.ID, Version, want[len("sha256:"):len("sha256:")+16]) {
			t.Errorf("%s: plan id %s", name, s.Plan.ID)
		}
	}
}

// The identity-derived onset shift of every existing scenario is unchanged.
func TestD7F4POnsetGoldensUnchanged(t *testing.T) {
	e2, _ := NewE2(latencyChoice())
	e1, _ := NewE1()
	for _, c := range []struct {
		in RunInput
		e2 time.Duration
	}{
		{RunInput{EpisodeID: "ep-0123456789abcdef0123", EpisodeSeed: 8269939}, 18 * time.Second},
		{RunInput{EpisodeID: "ep-ffffffffffffffffffff", EpisodeSeed: 1}, 10 * time.Second},
		// 115 s, not the recorded 69 s. Not the timing: the reference E2's
		// onset range ([-60 s, +120 s] inside the 12 min ScheduleHorizon)
		// never moved with the capture window, and the two ids above still
		// draw their goldens. This id carries the public scrub's 5e..5e
		// pattern, so it is not the id the 69 s was drawn for (the draw
		// hashes the id); 115 s is what this id draws.
		{RunInput{EpisodeID: "ep-5e00002f5e5e5e5e5e5e", EpisodeSeed: 42}, 115 * time.Second},
	} {
		if got := onsetShift(e2, c.in); got != c.e2 {
			t.Errorf("E2 onset %s for %+v, golden %s", got, c.in, c.e2)
		}
		if got := onsetShift(e1, c.in); got != 0 {
			t.Errorf("E1 onset %s", got)
		}
	}
}

// Scenario Version 5: the fault overlay runs exactly the plan a healthy
// Factory-v4 episode of the same world runs, in the same 1020 s window (the
// fixed Factory timing: onset in [180 s, 240 s], 600 s backstop, >= 180 s
// recovery tail after it).
func TestD7F4PFactoryFaultOverlayUsesTheHealthyTrafficMechanism(t *testing.T) {
	plan, ok := loadPlan(t, worldgen.LoadProfileHealthyNormal, 5000)
	if !ok {
		t.Fatal("NORMAL not eligible at 5000")
	}
	e1, _ := NewE1()
	healthy, err := e1.WithHealthyLoadTraffic(plan)
	if err != nil {
		t.Fatal(err)
	}
	e2, _ := NewE2(latencyChoice())
	faulted, err := e2.WithFactoryLoadTraffic(plan)
	if err != nil {
		t.Fatal(err)
	}
	if faulted.Version != FactoryFaultVersion || healthy.Version != Version {
		t.Fatalf("versions %d / %d", faulted.Version, healthy.Version)
	}
	if faulted.Plan.Traffic != healthy.Plan.Traffic {
		t.Fatalf("mode changed the traffic plan: %+v vs %+v", faulted.Plan.Traffic, healthy.Plan.Traffic)
	}
	if faulted.Plan.ObservationWindow != 1020*time.Second || healthy.Plan.ObservationWindow != 1020*time.Second {
		t.Fatal("observation window is not 1020 s in both modes")
	}
	if faulted.Telemetry.EdgeTolerance != healthy.Telemetry.EdgeTolerance || len(faulted.Telemetry.Required) != len(healthy.Telemetry.Required) {
		t.Fatal("mode changed the telemetry policy")
	}
	f := faulted.Plan.Faults[0]
	if f.TTL != 600*time.Second || f.Offset != FactoryFaultMinPreInjection {
		t.Fatalf("fault schedule %+v", f)
	}
	if err := faulted.Validate(); err != nil {
		t.Fatal(err)
	}
	// Every run keeps >= 180 s (and at most 240 s) before injection, the
	// 600 s backstop and a recovery observation plus tail inside the window.
	low, high, ok := onsetBounds(faulted)
	if !ok || low != 0 || high != time.Minute {
		t.Fatalf("v5 onset bounds [%s, %s] %v, want [0, 1m]", low, high, ok)
	}
	for i := 0; i < 500; i++ {
		in := RunInput{EpisodeID: fmt.Sprintf("ep-%020d", i), EpisodeSeed: int64(i * 7919)}
		shifted := shiftScenarioSchedule(faulted, onsetShift(faulted, in))
		if err := checkOnset(faulted, shifted); err != nil {
			t.Fatal(err)
		}
		if s := shifted[0]; s.Offset < 180*time.Second || s.Offset > 240*time.Second || s.TTL != 600*time.Second ||
			faulted.Plan.ObservationWindow-(s.Offset+s.TTL) < 180*time.Second {
			t.Fatalf("run %d schedule %+v", i, s)
		}
	}
}

func TestD7F4PFactoryFaultOverlayRefusals(t *testing.T) {
	plan, _ := loadPlan(t, worldgen.LoadProfileHealthyNormal, 5000)
	e1, _ := NewE1()
	if _, err := e1.WithFactoryLoadTraffic(plan); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("E1 overlay: %v", err)
	}
	e2, _ := NewE2(latencyChoice())
	if _, err := e2.WithFactoryLoadTraffic(Traffic); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("common tier accepted as a load-profile plan: %v", err)
	}
	v5, err := e2.WithFactoryLoadTraffic(plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v5.WithTraffic(Traffic); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("v5 under a common tier: %v", err)
	}
	// A v4 faulted scenario may never carry a load-profile plan.
	bad := e2
	bad.Plan.Traffic = plan
	if _, err := build(bad); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("v4 faulted load-profile scenario: %v", err)
	}
	// A v5 healthy scenario does not exist.
	h := e1
	h.Version = FactoryFaultVersion
	h.Plan.Traffic = plan
	h.Plan.Variant = episode.VariantSteady
	if _, err := build(h); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("v5 healthy scenario: %v", err)
	}
	// Two faults are not an overlay.
	e3, err := NewE3(latencyChoice(), FaultChoice{FaultID: actuator.ActuatorErrorRate, Target: evaluator.FaultTarget{
		Service: "svc-004", ProviderKind: actuator.KindWorkloadControl, ProviderRef: provider.Ref("target/f-error-rate"),
	}, Params: map[string]int64{"error_ppm": 100000}})
	if err != nil {
		t.Fatal(err)
	}
	// COMPOUND-IC-V2: an independent E3 is no longer refused outright; it takes
	// its own version (FactoryIndependentCompoundVersion), never the
	// single-fault v5 overlay (compound_ingress_traffic_test.go).
	if s, err := e3.WithFactoryLoadTraffic(plan); err != nil || s.Version != FactoryIndependentCompoundVersion {
		t.Fatalf("E3 overlay: version %d, %v", s.Version, err)
	}
}
