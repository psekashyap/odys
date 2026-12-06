package episodeharness

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/guardbridge"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// WP1 item 1/2: V2 experiment options (experiment_options.go).

func v2Timing(faults ...ExperimentFaultTiming) *ExperimentTiming {
	return &ExperimentTiming{ObservationWindowS: 1500, BaselineS: 300, Faults: faults, OnsetJitterS: 30,
		RecoveryObservationS: 60, RecoveryGraceS: 180}
}

func v2E2(t *testing.T) Scenario {
	t.Helper()
	s, err := NewE2(latencyChoice())
	if err != nil {
		t.Fatal(err)
	}
	if s, err = s.WithFactoryLoadTraffic(e3icPlan(t, worldgen.LoadProfileHealthyLow, 5000)); err != nil {
		t.Fatal(err)
	}

	return s
}

func TestV2ExperimentAbsentKeepsBytes(t *testing.T) {
	for _, s := range []Scenario{v2E2(t), e3icBase(t)} {
		c, err := s.Canonical()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(c), `"experiment"`) || strings.Contains(string(c), `"remediation_catalogue"`) || s.Experiment != nil {
			t.Fatalf("a scenario without options carries an option key: %s", c)
		}
	}
}

func TestV2ExperimentE2TimingIsSealedAndApplied(t *testing.T) {
	base := v2E2(t)
	o := ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: v2Timing(ExperimentFaultTiming{OnsetS: 420, TTLS: 300})}
	s, err := base.WithExperimentOptions(o)
	if err != nil {
		t.Fatal(err)
	}
	f := s.Plan.Faults[0]
	if s.Version != ExperimentVersion || s.Plan.ObservationWindow != 1500*time.Second || f.Offset != 420*time.Second || f.TTL != 300*time.Second ||
		s.Timing != (Timing{RecoveryObservation: time.Minute, RecoveryGrace: 3 * time.Minute, PollInterval: DefaultTiming.PollInterval}) ||
		s.Plan.Traffic != base.Plan.Traffic || !strings.HasPrefix(s.Plan.ID, "scenario-E2-v8-") {
		t.Fatalf("v8 scenario %+v / %+v", s.Plan, s.Timing)
	}
	d0, _ := base.Digest()
	d1, _ := s.Digest()
	c, _ := s.Canonical()
	if d0 == d1 || !strings.Contains(string(c), `"onset_jitter_s":30`) {
		t.Fatalf("options are not in the digest: %s", c)
	}
	// A rebuild re-derives the same scenario from the options.
	again, err := s.WithTelemetry(s.Telemetry)
	if err != nil || again.Plan.ID != s.Plan.ID {
		t.Fatalf("rebuild changed the scenario: %v", err)
	}
	if low, high, ok := onsetBounds(s); !ok || low != 0 || high != 30*time.Second || minPreInjection(s) != 300*time.Second {
		t.Fatalf("onset bounds %s..%s %v, baseline %s", low, high, ok, minPreInjection(s))
	}
	if err := checkOnset(s, shiftSchedule(s.Plan.Faults, 30*time.Second)); err != nil {
		t.Fatal(err)
	}
	// The window is no longer 12 minutes: a v8 scenario with the default
	// window must be explicit too.
	o.Timing.ObservationWindowS = 720
	if _, err := base.WithExperimentOptions(o); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("a 12-minute window that cannot hold onset+TTL+jitter+recovery was admitted: %v", err)
	}
	o.Timing.ObservationWindowS = 810
	if _, err := base.WithExperimentOptions(o); err != nil {
		t.Fatal(err)
	}
}

func TestV2ExperimentTimingBounds(t *testing.T) {
	base := v2E2(t)
	ok := func() *ExperimentTiming { return v2Timing(ExperimentFaultTiming{OnsetS: 420, TTLS: 300}) }
	cases := map[string]func(*ExperimentTiming){
		"window above 3599": func(x *ExperimentTiming) { x.ObservationWindowS = 3600 },
		"window zero":       func(x *ExperimentTiming) { x.ObservationWindowS = 0 },
		"baseline < 120":    func(x *ExperimentTiming) { x.BaselineS = 119; x.Faults[0].OnsetS = 179 },
		"onset < base+60":   func(x *ExperimentTiming) { x.Faults[0].OnsetS = 359 },
		"ttl zero":          func(x *ExperimentTiming) { x.Faults[0].TTLS = 0 },
		"end+recovery":      func(x *ExperimentTiming) { x.Faults[0].TTLS = 1500 - 420 - 30 - 60 + 1 },
		"no recovery obs":   func(x *ExperimentTiming) { x.RecoveryObservationS = 0 },
		"grace too short":   func(x *ExperimentTiming) { x.RecoveryGraceS = 62 },
		"negative jitter":   func(x *ExperimentTiming) { x.OnsetJitterS = -1 },
		"fault count":       func(x *ExperimentTiming) { x.Faults = append(x.Faults, x.Faults[0]) },
	}
	for name, mut := range cases {
		x := ok()
		mut(x)
		if _, err := base.WithExperimentOptions(ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: x}); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The exact edges are admitted: baseline 120, onset 180, end + jitter +
	// recovery == window. B1/m-3: the window is no longer bounded alone; the
	// whole run (deploy 300 + warm 120 + baseline 300+15 + span + teardown
	// 300 + finalize 60 under DefaultPhasePolicy) fits the class-S 3599 s,
	// so the widest window is 2504 s, and a 3599 s window is refused.
	edge := &ExperimentTiming{ObservationWindowS: 2504, BaselineS: 120, Faults: []ExperimentFaultTiming{{OnsetS: 180, TTLS: 2504 - 180 - 30 - 60 - 180}},
		OnsetJitterS: 30, RecoveryObservationS: 60, RecoveryGraceS: 180}
	if _, err := base.WithExperimentOptions(ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: edge}); err != nil {
		t.Fatalf("edge refused: %v", err)
	}
	over := *edge
	over.ObservationWindowS = 2505
	if _, err := base.WithExperimentOptions(ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: &over}); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("a run one second over the class-S wall clock was admitted: %v", err)
	}
	old := &ExperimentTiming{ObservationWindowS: 3599, BaselineS: 120, Faults: []ExperimentFaultTiming{{OnsetS: 180, TTLS: 3599 - 180 - 30 - 60}},
		OnsetJitterS: 30, RecoveryObservationS: 60, RecoveryGraceS: 180}
	if _, err := base.WithExperimentOptions(ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: old}); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("the pre-B1 3599 s window edge (no overhead) was admitted: %v", err)
	}
	for name, o := range map[string]ExperimentOptions{
		"no schema": {Timing: ok()},
		"no timing": {Schema: ExperimentOptionsSchema},
	} {
		if _, err := base.WithExperimentOptions(o); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The 10 rps tier is not a load-profile plan; DC-1 keeps its contract.
	tier, _ := NewE2(latencyChoice())
	if _, err := tier.WithExperimentOptions(ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: ok()}); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("tier traffic admitted: %v", err)
	}
	if _, err := (Scenario{ID: E4, Version: FactoryCompoundVersion}).WithExperimentOptions(ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: ok()}); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("DC-1 admitted: %v", err)
	}
}

func TestV2ExperimentE3AndTargetedLoad(t *testing.T) {
	s7, err := e3icBase(t).WithFactoryLoadTraffic(e3icPlan(t, worldgen.LoadProfileHealthyLow, 5000))
	if err != nil {
		t.Fatal(err)
	}
	a, b := s7.Faults[0].Target.Service, s7.Faults[1].Target.Service
	tm := &ExperimentTiming{ObservationWindowS: 1200, BaselineS: 300, OnsetJitterS: 0, RecoveryObservationS: 60, RecoveryGraceS: 240,
		Faults: []ExperimentFaultTiming{{OnsetS: 360, TTLS: 300}, {OnsetS: 480, TTLS: 300}}}
	// Front door 1.25 rps + 0.86 + 0.80 = 2.91 rps <= the 3.0 ingress ceiling.
	load := []worldgen.TargetedStream{{Service: a, MilliRPS: 860}, {Service: b, MilliRPS: 800}}
	s8, err := s7.WithExperimentOptions(ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: tm, TargetedLoad: load})
	if err != nil {
		t.Fatal(err)
	}
	if len(s8.targetedLoad()) != 2 || s8.Plan.Relationship != s7.Plan.Relationship {
		t.Fatalf("v8 E3 %+v", s8.Experiment)
	}
	if _, _, ok := onsetBounds(s8); ok {
		t.Fatal("jitter 0 must not shift")
	}
	noLoad, _ := s7.WithExperimentOptions(ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: tm})
	if d1, _ := s8.Digest(); func() bool { d2, _ := noLoad.Digest(); return d1 == d2 }() {
		t.Fatal("targeted load is not in the digest")
	}
	bad := map[string][]worldgen.TargetedStream{
		"non-member": {{Service: "svc-001", MilliRPS: 100}},
		"over cap":   {{Service: a, MilliRPS: 3001}},
		"sum":        {{Service: a, MilliRPS: 2000}, {Service: b, MilliRPS: 1001}},
		"unsorted":   {{Service: b, MilliRPS: 1}, {Service: a, MilliRPS: 1}},
		"zero":       {{Service: a, MilliRPS: 0}},
		// 1.25 + 1.0 + 0.8 = 3.05 rps: within the stream caps, over the
		// ingress ceiling once the front door is counted.
		"front door + load over ceiling": {{Service: a, MilliRPS: 1000}, {Service: b, MilliRPS: 800}},
	}
	for name, l := range bad {
		if _, err := s7.WithExperimentOptions(ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: tm, TargetedLoad: l}); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Non-overlapping members are not an E3.
	apart := *tm
	apart.Faults = []ExperimentFaultTiming{{OnsetS: 360, TTLS: 100}, {OnsetS: 480, TTLS: 300}}
	if _, err := s7.WithExperimentOptions(ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: &apart}); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("disjoint E3 admitted: %v", err)
	}
	// The healthy control carries the same window and streams.
	e1, err := NewE1()
	if err != nil {
		t.Fatal(err)
	}
	if e1, err = e1.WithHealthyLoadTraffic(e3icPlan(t, worldgen.LoadProfileHealthyLow, 5000)); err != nil {
		t.Fatal(err)
	}
	ctl := ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: &ExperimentTiming{ObservationWindowS: 1200, BaselineS: 300,
		RecoveryObservationS: 60, RecoveryGraceS: 240}, TargetedLoad: load}
	if c, err := e1.WithExperimentOptions(ctl); err != nil || c.Plan.ObservationWindow != s8.Plan.ObservationWindow {
		t.Fatalf("healthy control: %v", err)
	}
}

// The external-load ceiling is the guard's adopted ingress ceiling.
func TestV2ExternalLoadCeilingIsTheGuardIngressCeiling(t *testing.T) {
	if got := guardbridge.Ceilings["ingress_rps_max"]; int64(got*1000) != worldgen.IngressCeilingMilliRPS {
		t.Fatalf("guard ingress ceiling %v rps, external-load ceiling %d milli-rps", got, worldgen.IngressCeilingMilliRPS)
	}
	if err := worldgen.CheckExternalLoad(2500, []worldgen.TargetedStream{{Service: "svc-001", MilliRPS: 500}}); err != nil {
		t.Fatalf("exactly at the ceiling: %v", err)
	}
	if err := worldgen.CheckExternalLoad(2500, []worldgen.TargetedStream{{Service: "svc-001", MilliRPS: 501}}); !errors.Is(err, worldgen.ErrExternalLoad) {
		t.Fatalf("over the ceiling: %v", err)
	}
	// No targeted stream: the front door alone is the guard's, unchanged.
	if err := worldgen.CheckExternalLoad(10_000, nil); err != nil {
		t.Fatal(err)
	}
}

// tlEnv reports a world's targeted load (the rest of Environment unused).
type tlEnv struct {
	Environment
	streams []worldgen.TargetedStream
}

func (e tlEnv) TargetedStreams() []worldgen.TargetedStream { return e.streams }

// The runner re-checks the ceiling on what the world drives, whatever the
// scenario records (defence in depth: refused, never clamped).
func TestV2RunnerRefusesExternalLoadOverTheCeiling(t *testing.T) {
	s7, err := e3icBase(t).WithFactoryLoadTraffic(e3icPlan(t, worldgen.LoadProfileHealthyLow, 5000))
	if err != nil {
		t.Fatal(err)
	}
	a := s7.Faults[0].Target.Service
	tm := &ExperimentTiming{ObservationWindowS: 1200, BaselineS: 300, RecoveryObservationS: 60, RecoveryGraceS: 240,
		Faults: []ExperimentFaultTiming{{OnsetS: 360, TTLS: 300}, {OnsetS: 480, TTLS: 300}}}
	ok := []worldgen.TargetedStream{{Service: a, MilliRPS: 1750}}
	s8, err := s7.WithExperimentOptions(ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: tm, TargetedLoad: ok})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkWorldTargetedLoad(s8, tlEnv{streams: ok}); err != nil {
		t.Fatalf("1.25 + 1.75 = 3.0 rps refused: %v", err)
	}
	over := []worldgen.TargetedStream{{Service: a, MilliRPS: 1751}}
	forged := s8
	forged.Experiment = s8.Experiment.clone()
	forged.Experiment.TargetedLoad = over
	if err := checkWorldTargetedLoad(forged, tlEnv{streams: over}); !errors.Is(err, ErrRunner) {
		t.Fatalf("over-ceiling world load admitted: %v", err)
	}
}
