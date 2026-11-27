package episodeharness

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// B1: experiment-options.v2 (phase_policy) and the m-3 wall-clock bound.

func b1PP() *ExperimentPhasePolicy {
	return &ExperimentPhasePolicy{Version: ExperimentPhasePolicyVersion, BaselineConsecutive: 2, BaselinePollS: 20, BaselineTimeoutS: 240, HealthyMinObservationS: 180,
		EffectMinEvidenceS: 90, EffectConsecutive: 3, EffectPollS: 10, RecoveryMinEvidenceS: 30, RecoveryConsecutive: 2, RecoveryPollS: 10}
}

func b1Opts(pp *ExperimentPhasePolicy) ExperimentOptions {
	return ExperimentOptions{Schema: ExperimentOptionsSchemaV2, PhasePolicy: pp, Timing: v2Timing(ExperimentFaultTiming{OnsetS: 420, TTLS: 300})}
}

func TestB1OptionsV2PhasePolicyIsSealed(t *testing.T) {
	base := v2E2(t)
	v1, err := base.WithExperimentOptions(ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: v2Timing(ExperimentFaultTiming{OnsetS: 420, TTLS: 300})})
	if err != nil {
		t.Fatal(err)
	}
	v2, err := base.WithExperimentOptions(b1Opts(b1PP()))
	if err != nil {
		t.Fatal(err)
	}
	c1, _ := v1.Canonical()
	c2, _ := v2.Canonical()
	if strings.Contains(string(c1), "phase_policy") || !strings.Contains(string(c2), `"phase_policy":{"version":"arena.phase-policy.v2","baseline_consecutive":2`) {
		t.Fatalf("canonical forms:\n%s\n%s", c1, c2)
	}
	if d1, _ := v1.Digest(); func() bool { d2, _ := v2.Digest(); return d1 == d2 }() {
		t.Fatal("the phase policy is not in the scenario digest")
	}
	if p, ok := v1.ExperimentPhasePolicy(); ok || p != DefaultPhasePolicy {
		t.Fatal("v1 options declare a policy")
	}
	p, ok := v2.ExperimentPhasePolicy()
	if !ok || p.BaselineConsecutive != 2 || p.EffectMinEvidence != 90*time.Second || p.RecoveryPoll != 10*time.Second || p.Version != ExperimentPhasePolicyVersion {
		t.Fatalf("declared policy %+v", p)
	}
	// A rebuild keeps it.
	again, err := v2.WithTelemetry(v2.Telemetry)
	if err != nil || again.Plan.ID != v2.Plan.ID {
		t.Fatalf("rebuild: %v", err)
	}
	// Strict JSON round trip of the options shape.
	raw, _ := json.Marshal(b1Opts(b1PP()))
	var back ExperimentOptions
	if err := json.Unmarshal(raw, &back); err != nil || *back.PhasePolicy != *b1PP() {
		t.Fatalf("round trip: %v", err)
	}
	for name, o := range map[string]ExperimentOptions{
		"v1 with a phase policy":    {Schema: ExperimentOptionsSchema, PhasePolicy: b1PP(), Timing: v2Timing(ExperimentFaultTiming{OnsetS: 420, TTLS: 300})},
		"v2 without a phase policy": b1Opts(nil),
		"unknown schema":            {Schema: "arena.episodeharness.experiment-options.v3", PhasePolicy: b1PP(), Timing: v2Timing(ExperimentFaultTiming{OnsetS: 420, TTLS: 300})},
	} {
		if _, err := base.WithExperimentOptions(o); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestB1PhasePolicyBounds(t *testing.T) {
	base := v2E2(t)
	cases := map[string]func(*ExperimentPhasePolicy){
		"zero consecutive":      func(p *ExperimentPhasePolicy) { p.EffectConsecutive = 0 },
		"consecutive above 60":  func(p *ExperimentPhasePolicy) { p.RecoveryConsecutive = 61 },
		"zero poll":             func(p *ExperimentPhasePolicy) { p.BaselinePollS = 0 },
		"poll below harness":    func(p *ExperimentPhasePolicy) { p.EffectPollS = 1 },
		"zero baseline timeout": func(p *ExperimentPhasePolicy) { p.BaselineTimeoutS = 0 },
		"baseline cannot close": func(p *ExperimentPhasePolicy) {
			p.BaselineConsecutive, p.BaselinePollS, p.BaselineTimeoutS = 5, 61, 240
		},
		"effect not inside TTL": func(p *ExperimentPhasePolicy) { p.EffectMinEvidenceS, p.EffectConsecutive, p.EffectPollS = 280, 3, 10 },
		"recovery after its obs": func(p *ExperimentPhasePolicy) {
			p.RecoveryMinEvidenceS, p.RecoveryConsecutive, p.RecoveryPollS = 50, 2, 11
		},
		"recovery slack 19 s": func(p *ExperimentPhasePolicy) {
			p.RecoveryMinEvidenceS, p.RecoveryConsecutive, p.RecoveryPollS = 31, 2, 10
		},
		"negative min evidence":    func(p *ExperimentPhasePolicy) { p.RecoveryMinEvidenceS = -1 },
		"zero healthy observation": func(p *ExperimentPhasePolicy) { p.HealthyMinObservationS = 0 },
		"default policy version":   func(p *ExperimentPhasePolicy) { p.Version = PhasePolicyVersion },
		"no version":               func(p *ExperimentPhasePolicy) { p.Version = "" },
		// m-3 through the policy: a 1500 s window + a 1700 s baseline
		// timeout cannot fit 3599 s with the declared overheads.
		"baseline timeout over the wall clock": func(p *ExperimentPhasePolicy) { p.BaselineTimeoutS = 1700 },
	}
	for name, mut := range cases {
		p := b1PP()
		mut(p)
		if _, err := base.WithExperimentOptions(b1Opts(p)); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The exact closing edges are admitted: effect closes at TTL - 1 s,
	// recovery exactly at the recovery observation, baseline exactly at its
	// timeout.
	edge := b1PP()
	edge.EffectMinEvidenceS, edge.EffectConsecutive, edge.EffectPollS = 260, 3, 10      // closes 280 = TTL 300 - 20 s stall slack
	edge.RecoveryMinEvidenceS, edge.RecoveryConsecutive, edge.RecoveryPollS = 30, 2, 10 // 30 + 10 + 2 + 18 = 60
	edge.BaselineConsecutive, edge.BaselinePollS, edge.BaselineTimeoutS = 5, 60, 300    // closes 240 + one poll
	if _, err := base.WithExperimentOptions(b1Opts(edge)); err != nil {
		t.Fatalf("edge refused: %v", err)
	}
	// Healthy control: the healthy minimum observation lies inside the window.
	e1, err := NewE1()
	if err != nil {
		t.Fatal(err)
	}
	if e1, err = e1.WithHealthyLoadTraffic(e3icPlan(t, worldgen.LoadProfileHealthyLow, 5000)); err != nil {
		t.Fatal(err)
	}
	ctl := func(healthy int) ExperimentOptions {
		p := b1PP()
		p.HealthyMinObservationS = healthy
		return ExperimentOptions{Schema: ExperimentOptionsSchemaV2, PhasePolicy: p,
			Timing: &ExperimentTiming{ObservationWindowS: 1200, BaselineS: 300, RecoveryObservationS: 60, RecoveryGraceS: 240}}
	}
	if _, err := e1.WithExperimentOptions(ctl(1199)); err != nil {
		t.Fatalf("healthy edge: %v", err)
	}
	if _, err := e1.WithExperimentOptions(ctl(1200)); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("healthy observation = window admitted: %v", err)
	}
}

// m-3: the declared budget is deploy + warm + baseline + span + teardown +
// finalize, and the span covers a fault whose recovery grace runs past the
// window.
func TestB1ExperimentBudget(t *testing.T) {
	s, err := v2E2(t).WithExperimentOptions(b1Opts(b1PP()))
	if err != nil {
		t.Fatal(err)
	}
	b, ok := s.ExperimentBudget()
	// window 1500; fault 420 + 30 + 300 + 180 + 60 = 990 < 1500.
	if !ok || b.Baseline != 260*time.Second || b.Span != 1500*time.Second ||
		b.InRunContext != (300+120+260+1500)*time.Second || b.Total != b.InRunContext+360*time.Second {
		t.Fatalf("budget %+v", b)
	}
	if _, ok := v2E2(t).ExperimentBudget(); ok {
		t.Fatal("a v5 scenario has an experiment budget")
	}
	late := experimentBudget(ExperimentTiming{ObservationWindowS: 1000, OnsetJitterS: 30, RecoveryGraceS: 180, RecoveryObservationS: 60,
		Faults: []ExperimentFaultTiming{{OnsetS: 400, TTLS: 500}}}, DefaultPhasePolicy, 0)
	if late.Span != (400+30+500+180+60)*time.Second {
		t.Fatalf("span %s does not cover the recovery grace", late.Span)
	}
}

// The recovery slack floor is the default policy's own (TestF101).
func TestB1RecoverySlackFloorIsTheDefaults(t *testing.T) {
	if got := defaultRecoverySlack(); got != RecoveryDiscoveryLag+RecoveryMargin {
		t.Fatalf("default recovery slack %s, floor %s", got, RecoveryDiscoveryLag+RecoveryMargin)
	}
	if got := defaultRecoverySlack(); got.Seconds() != 20 {
		t.Fatalf("default recovery slack %s, want 20 s", got)
	}
	p := b1PP()
	p.RecoveryMinEvidenceS = 31
	_, err := v2E2(t).WithExperimentOptions(b1Opts(p))
	if err == nil || !strings.Contains(err.Error(), "discovery lag 2s + margin 18s") {
		t.Fatalf("refusal must state the numbers: %v", err)
	}
}

// Discovery lag (F TestF101 follow-up): recovery_observation_s >= closing +
// max(the default slack 20 s, discovery_lag_s + recovery poll). b1PP closes
// recovery at 30 + (2 - 1) x 10 = 40 s; the recovery observation is 60 s.
func TestB1DiscoveryLagBoundary(t *testing.T) {
	base := v2E2(t)
	lag := func(s float64, prov string) ExperimentOptions {
		p := b1PP()
		p.DiscoveryLagS, p.DiscoveryLagProvenance = s, prov
		return b1Opts(p)
	}
	for name, o := range map[string]ExperimentOptions{
		"lag 10 s + poll 10 s = 20 s: exactly the slack": lag(10, "MEASURED"),
		"lag 9.9 s: the default 20 s still governs":      lag(9.9, "DECLARED"),
		"lag 0.5 s: never below the default slack":       lag(0.5, "ESTIMATE"),
	} {
		if _, err := base.WithExperimentOptions(o); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, o := range map[string]ExperimentOptions{
		"lag 10.5 s + poll 10 s = 20.5 s > 20 s": lag(10.5, "MEASURED"),
		"lag without provenance":                 lag(5, ""),
		"provenance without lag":                 lag(0, "MEASURED"),
		"unknown provenance":                     lag(5, "GUESS"),
		"lag above 60 s":                         lag(61, "MEASURED"),
		"negative lag":                           lag(-1, "MEASURED"),
	} {
		if _, err := base.WithExperimentOptions(o); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A small declared lag never relaxes the default floor: slack 19 s is
	// refused with or without it.
	p := b1PP()
	p.RecoveryMinEvidenceS, p.DiscoveryLagS, p.DiscoveryLagProvenance = 31, 0.5, "MEASURED"
	if _, err := base.WithExperimentOptions(b1Opts(p)); !errors.Is(err, ErrInvalidScenario) || !strings.Contains(err.Error(), "declared lag 0.5s") {
		t.Fatalf("slack 19 s with a 0.5 s lag: %v", err)
	}
	// The lag is a validation input only: the runner policy is unchanged.
	a, _ := base.WithExperimentOptions(b1Opts(b1PP()))
	b, _ := base.WithExperimentOptions(lag(10, "MEASURED"))
	pa, _ := a.ExperimentPhasePolicy()
	pb, _ := b.ExperimentPhasePolicy()
	if pa != pb {
		t.Fatal("the discovery lag changed the runner policy")
	}
	if da, _ := a.Digest(); func() bool { db, _ := b.Digest(); return da == db }() {
		t.Fatal("the discovery lag is not sealed in the scenario digest")
	}
	// The default policy under the default timing meets the rule:
	// 20 + 2 x 10 + max(20, 2 + 10) = 60 <= 60.
	d := DefaultPhasePolicy
	if c := d.RecoveryMinEvidence + time.Duration(d.RecoveryConsecutive-1)*d.RecoveryPoll + recoverySlackNeeded(ExperimentPhasePolicy{RecoveryPollS: 10}); c > DefaultTiming.RecoveryObservation {
		t.Fatalf("the default policy needs %s > %s", c, DefaultTiming.RecoveryObservation)
	}
}

// review MAJOR-2 / MINOR-2 / MINOR-3: structural non-vacuity floors, the
// EFFECT stall slack, and DefaultPhasePolicy checked under v1 timing.
func TestB1NonVacuityFloors(t *testing.T) {
	base := v2E2(t)
	for name, mut := range map[string]func(*ExperimentPhasePolicy){
		"effect evidence 14 s < 3 x 5 s":    func(p *ExperimentPhasePolicy) { p.EffectMinEvidenceS = 14 },
		"recovery evidence 14 s":            func(p *ExperimentPhasePolicy) { p.RecoveryMinEvidenceS = 14 },
		"healthy observation 14 s":          func(p *ExperimentPhasePolicy) { p.HealthyMinObservationS = 14 },
		"effect consecutive 1":              func(p *ExperimentPhasePolicy) { p.EffectConsecutive = 1 },
		"recovery consecutive 1":            func(p *ExperimentPhasePolicy) { p.RecoveryConsecutive = 1 },
		"baseline timeout < closing + poll": func(p *ExperimentPhasePolicy) { p.BaselineTimeoutS = 39 },
		"effect stall slack 19 s":           func(p *ExperimentPhasePolicy) { p.EffectMinEvidenceS = 261; p.EffectConsecutive, p.EffectPollS = 3, 10 },
	} {
		p := b1PP()
		mut(p)
		if _, err := base.WithExperimentOptions(b1Opts(p)); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("%s: %v", name, err)
		}
	}
	p := b1PP()
	p.EffectMinEvidenceS, p.RecoveryMinEvidenceS, p.HealthyMinObservationS = 15, 15, 15
	if _, err := base.WithExperimentOptions(b1Opts(p)); err != nil {
		t.Fatalf("the 15 s floors refused: %v", err)
	}
	// A declared scrape interval moves the floor: 11 s x 3 = 33 s > 30 s.
	o := b1Opts(b1PP())
	o.ScrapeIntervalS = 11
	o.Timing.OnsetJitterS = 30
	if _, err := base.WithExperimentOptions(o); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("recovery evidence 30 s under an 11 s scrape: %v", err)
	}
	// v1: DefaultPhasePolicy must close under the file's timing.
	for name, tm := range map[string]*ExperimentTiming{
		"recovery observation 30 s": {ObservationWindowS: 1500, BaselineS: 300, Faults: []ExperimentFaultTiming{{OnsetS: 420, TTLS: 300}}, OnsetJitterS: 30, RecoveryObservationS: 30, RecoveryGraceS: 180},
		"TTL 60 s":                  {ObservationWindowS: 1500, BaselineS: 300, Faults: []ExperimentFaultTiming{{OnsetS: 420, TTLS: 60}}, OnsetJitterS: 30, RecoveryObservationS: 60, RecoveryGraceS: 180},
	} {
		if _, err := base.WithExperimentOptions(ExperimentOptions{Schema: ExperimentOptionsSchema, Timing: tm}); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("v1 %s: %v", name, err)
		}
	}
}

// RuntimeScrapeInterval is the arena Prometheus global scrape_interval.
func TestB1RuntimeScrapeIntervalIsTheDeployedOne(t *testing.T) {
	raw, err := os.ReadFile("../../../infra/arena-observability/configmap.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "global:\n      scrape_interval: 5s\n") || RuntimeScrapeInterval != 5*time.Second {
		t.Fatal("RuntimeScrapeInterval is not the deployed global scrape_interval (5s)")
	}
}

// N-2 (probe NEWa): a declared scrape interval below the runtime's 5 s never
// lowers the floors: 2 s evidence with consecutive 2 is refused with
// scrape_interval_s 0.5 exactly as without the declaration; 15 s passes.
func TestB1DeclaredScrapeNeverLowersTheFloor(t *testing.T) {
	newa := func(ev int, scrape float64) ExperimentOptions {
		p := b1PP()
		p.EffectMinEvidenceS, p.RecoveryMinEvidenceS, p.HealthyMinObservationS = ev, ev, ev
		p.EffectConsecutive, p.RecoveryConsecutive = 2, 2
		o := b1Opts(p)
		o.ScrapeIntervalS = scrape
		return o
	}
	for _, sc := range []float64{0.5, 3, 0} {
		if _, err := v2E2(t).WithExperimentOptions(newa(2, sc)); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("NEWa scrape %g: 2 s evidence admitted: %v", sc, err)
		}
		if _, err := v2E2(t).WithExperimentOptions(newa(14, sc)); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("scrape %g: 14 s evidence admitted", sc)
		}
		if _, err := v2E2(t).WithExperimentOptions(newa(15, sc)); err != nil {
			t.Errorf("scrape %g: 15 s evidence refused: %v", sc, err)
		}
	}
}
