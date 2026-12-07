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
	"E1":                      "sha256:3ce1918618da25d85e81c5e9b38eaa9af4fc09bec686b229410639df15a2aef2",
	"E1-HEALTHY_LOW-2525":     "sha256:17fabfa4f8a4c5bf78e5ea5eed423109eddfc6b1b04a10170d4d83e623310bda",
	"E1-HEALTHY_LOW-5000":     "sha256:2e0646fe6d77b3163067794c48520720450c47aecf8872a6e990da0933b125f4",
	"E1-HEALTHY_LOW-12000":    "sha256:e17a7ae4a5648f49b1056bbd7933de0def4624f776fa1124731db73eea830219",
	"E1-HEALTHY_NORMAL-2525":  "sha256:ebe3150c55005b24d6771c655d0c3d61845173768db642acf6f1c97e02f2dbc5",
	"E1-HEALTHY_NORMAL-5000":  "sha256:c89c35692633ed73cdf87a26f0a80da4899ce69733f2bd320393ad9fc2fcaf98",
	"E1-HEALTHY_NORMAL-12000": "sha256:b94325884f281ab5c423418fd65b7895c69356c793d01d3a6ccb4c38944323dd",
	"E1-HEALTHY_HIGH-2525":    "sha256:a0969b6c07b531a36d6120ddffc00e006d7ee68bda34538f61291527a9b1a99a",
	"E1-HEALTHY_HIGH-5000":    "sha256:679cd0d3b8ed768275726d5c385cc1fec83814f0748e23531698d7a8c5dab2bf",
	"E1-HEALTHY_HIGH-12000":   "sha256:7503abe4fcbad7f2a5916bfbddcd702928f76585d3c1ee6f0672598b093ef1c7",
	"E2-latency":              "sha256:4aea27256aef9f6aeafdabd3e6efbae8ef4b8bdc4bb7c2c1b337951c9c70581f",
	"E2-latency-load":         "sha256:613598348ea72929706c962920961c3dcd6c8a9962339f212bf4b6d10a1e2c1a",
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
// Factory-v4 episode of the same world runs, in the same 1320 s window (the
// fixed Factory timing: onset in [180 s, 240 s], 900 s backstop, >= 180 s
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
	if faulted.Plan.ObservationWindow != 1320*time.Second || healthy.Plan.ObservationWindow != 1320*time.Second {
		t.Fatal("observation window is not 1320 s in both modes")
	}
	if faulted.Telemetry.EdgeTolerance != healthy.Telemetry.EdgeTolerance || len(faulted.Telemetry.Required) != len(healthy.Telemetry.Required) {
		t.Fatal("mode changed the telemetry policy")
	}
	f := faulted.Plan.Faults[0]
	if f.TTL != 900*time.Second || f.Offset != FactoryFaultMinPreInjection {
		t.Fatalf("fault schedule %+v", f)
	}
	if err := faulted.Validate(); err != nil {
		t.Fatal(err)
	}
	// Every run keeps >= 180 s (and at most 240 s) before injection, the
	// 900 s backstop and a recovery observation plus tail inside the window.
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
		if s := shifted[0]; s.Offset < 180*time.Second || s.Offset > 240*time.Second || s.TTL != 900*time.Second ||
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
