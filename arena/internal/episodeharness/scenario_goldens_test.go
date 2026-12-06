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
	"E1":                      "sha256:d3967be65e83b11f463d2c049fcf4d570f73b1185ae2931b1fc0f67399b63d83",
	"E1-HEALTHY_LOW-2525":     "sha256:f0ae48285832c03821ad5d6c646448f6e3975d99a2b721ccd2cb744915a92c80",
	"E1-HEALTHY_LOW-5000":     "sha256:03d610ebbca8c2cd508872f1b3dfd9b5e31d275104c198c26240dbcf02cb541f",
	"E1-HEALTHY_LOW-12000":    "sha256:72338b7b26c501d951029671557262ee5e2c82cc053544969c3e3180e748f327",
	"E1-HEALTHY_NORMAL-2525":  "sha256:044a817214ce2dc32bbb59039d40dc8750baa5af497d9da0885849e0c3a789fa",
	"E1-HEALTHY_NORMAL-5000":  "sha256:3024dc2986e90dde0db0aa99387c66ebda161718960590778e251de189c0e619",
	"E1-HEALTHY_NORMAL-12000": "sha256:328666b9d73043406f898fa67639f0df5ff91c58c6f35a6a9f6f8da8b87b643e",
	"E1-HEALTHY_HIGH-2525":    "sha256:b1cc7a22c0d3d980173c4990c3a0bba1e4b77499ac959125bec9fd0772bb9845",
	"E1-HEALTHY_HIGH-5000":    "sha256:cadb93654b94503f5cf9991aefb475dd9ab636f8034659f322ecf9f168b52baf",
	"E1-HEALTHY_HIGH-12000":   "sha256:1e44ab8058c7250a66bd2377db545f5666a1a070b3570aa75564e89c8cf2d85c",
	"E2-latency":              "sha256:7b5175f9a72af8144d8d417063cae3c22ff024fa7a7cbc2ff2d4459c068d7a6c",
	"E2-latency-load":         "sha256:489230b66aced3f3949406601a2922c26d5b1b1e5cde3657d5948bb0ff5dd9ec",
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
		if s.Plan.ID != fmt.Sprintf("scenario-%s-v4-%s", s.ID, want[len("sha256:"):len("sha256:")+16]) {
			t.Errorf("%s: plan id %s", name, s.Plan.ID)
		}
	}
}

// The DB5-012 onset of every existing scenario is unchanged.
func TestD7F4POnsetGoldensUnchanged(t *testing.T) {
	e2, _ := NewE2(latencyChoice())
	e1, _ := NewE1()
	for _, c := range []struct {
		in RunInput
		e2 time.Duration
	}{
		{RunInput{EpisodeID: "ep-0123456789abcdef0123", EpisodeSeed: 8269939}, 18 * time.Second},
		{RunInput{EpisodeID: "ep-ffffffffffffffffffff", EpisodeSeed: 1}, 10 * time.Second},
		{RunInput{EpisodeID: "ep-5e00002f5e5e5e5e5e5e", EpisodeSeed: 42}, 69 * time.Second},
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
// Factory-v4 episode of the same world runs, in the same 720 s window.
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
	if faulted.Plan.ObservationWindow != 720*time.Second || healthy.Plan.ObservationWindow != 720*time.Second {
		t.Fatal("observation window is not 720 s in both modes")
	}
	if faulted.Telemetry.EdgeTolerance != healthy.Telemetry.EdgeTolerance || len(faulted.Telemetry.Required) != len(healthy.Telemetry.Required) {
		t.Fatal("mode changed the telemetry policy")
	}
	f := faulted.Plan.Faults[0]
	if f.TTL != FactoryFaultTTL || f.Offset != FactoryFaultMinPreInjection {
		t.Fatalf("fault schedule %+v", f)
	}
	if err := faulted.Validate(); err != nil {
		t.Fatal(err)
	}
	// Every run keeps >= 180 s before injection, a 240 s active window and a
	// recovery observation inside the window.
	low, high, ok := onsetBounds(faulted)
	if !ok || low != 0 || high != 2*time.Minute {
		t.Fatalf("v5 onset bounds [%s, %s] %v, want [0, 2m]", low, high, ok)
	}
	for i := 0; i < 500; i++ {
		in := RunInput{EpisodeID: fmt.Sprintf("ep-%020d", i), EpisodeSeed: int64(i * 7919)}
		shifted := shiftScenarioSchedule(faulted, onsetShift(faulted, in))
		if err := checkOnset(faulted, shifted); err != nil {
			t.Fatal(err)
		}
		if s := shifted[0]; s.Offset < 180*time.Second || s.Offset > 300*time.Second || s.TTL != 240*time.Second {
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
