package episodeharness

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/drainprobe"
	"github.com/psekashyap/odys/arena/internal/factory/guardbridge"
)

// drain_policy, pre_injection_screen and recovery_anchor (options v2).

func moreOpts() ExperimentOptions {
	o := b1Opts(b1PP())
	o.DrainPolicy = &ExperimentDrainPolicy{QueueDepthFloor: 8, QueueDepthFactor: 1.6, RateFactor: 1.3, RateSlackRPS: 1.5, LookbackS: 45,
		Derivation: &DrainDerivation{Method: "healthy queue-depth / rate quantile", EvidenceIDs: []string{"w#healthy_episode"}, Quantile: 0.99}}
	o.PreInjectionScreen = &ExperimentScreen{Metric: ScreenMetric, Amplification: 4, Stress: 1.5, CeilingRPS: 300}
	o.RecoveryAnchor = &ExperimentRecoveryAnchor{Mode: RecoveryAnchorModeAfterRestoreTail, TailS: 20, MaxInflightS: 20, MaxInflightProvenance: "DECLARED"}
	o.ScrapeIntervalS = 5

	return o
}

func TestB1MoreOptionsSealedAndBounded(t *testing.T) {
	defer EnableRecoveryAnchorForTest()()
	base := v2E2(t)
	s, err := base.WithExperimentOptions(moreOpts())
	if err != nil {
		t.Fatal(err)
	}
	c, _ := s.Canonical()
	for _, k := range []string{`"drain_policy":{"queue_depth_floor":8`, `"pre_injection_screen":{"metric":"internal_http_rps"`, `"recovery_anchor":{"mode":"after_restore_tail","tail_s":20,"max_inflight_s":20,"max_inflight_provenance":"DECLARED"}`} {
		if !strings.Contains(string(c), k) {
			t.Fatalf("%s not in the canonical scenario:\n%s", k, c)
		}
	}
	if p, ok := s.ExperimentDrainPolicy(); !ok || p != (drainprobe.Policy{QueueDepthFloor: 8, QueueDepthFactor: 1.6, RateFactor: 1.3, RateSlackRPS: 1.5, Lookback: 45 * time.Second}) {
		t.Fatalf("drain policy %+v", p)
	}
	if tail, ok := s.recoveryTail(); !ok || tail != 20*time.Second {
		t.Fatal("recovery tail")
	}
	if b, _ := s.ExperimentBudget(); b.Span != 1500*time.Second {
		t.Fatalf("span %s", b.Span)
	}
	// Absent: none of them (v1 and v2 without the keys).
	plain, _ := base.WithExperimentOptions(b1Opts(b1PP()))
	if _, ok := plain.ExperimentDrainPolicy(); ok {
		t.Fatal("drain policy without the key")
	}
	if _, ok := plain.recoveryTail(); ok {
		t.Fatal("tail without the key")
	}
	cases := map[string]func(*ExperimentOptions){
		"v1 carries them":                 func(o *ExperimentOptions) { o.Schema, o.PhasePolicy = ExperimentOptionsSchema, nil },
		"drain floor > 100":               func(o *ExperimentOptions) { o.DrainPolicy.QueueDepthFloor = 101 },
		"drain factor > 5":                func(o *ExperimentOptions) { o.DrainPolicy.QueueDepthFactor = 5.1 },
		"looser drain without derivation": func(o *ExperimentOptions) { o.DrainPolicy.Derivation = nil },
		"drain derivation quantile 1":     func(o *ExperimentOptions) { o.DrainPolicy.Derivation.Quantile = 1 },
		"drain derivation no evidence":    func(o *ExperimentOptions) { o.DrainPolicy.Derivation.EvidenceIDs = nil },
		"drain factor < 1":                func(o *ExperimentOptions) { o.DrainPolicy.RateFactor = 0.9 },
		"drain slack > 60":                func(o *ExperimentOptions) { o.DrainPolicy.RateSlackRPS = 60.5 },
		"drain lookback < 10 s":           func(o *ExperimentOptions) { o.DrainPolicy.LookbackS = 9 },
		"screen ceiling raised":           func(o *ExperimentOptions) { o.PreInjectionScreen.CeilingRPS = 300.5 },
		"screen ceiling zero":             func(o *ExperimentOptions) { o.PreInjectionScreen.CeilingRPS = 0 },
		"screen amplification < 1":        func(o *ExperimentOptions) { o.PreInjectionScreen.Amplification = 0.5 },
		"screen stress < 1":               func(o *ExperimentOptions) { o.PreInjectionScreen.Stress = 0.99 },
		"screen metric":                   func(o *ExperimentOptions) { o.PreInjectionScreen.Metric = "ingress_rps" },
		"anchor calls after removal":      func(o *ExperimentOptions) { o.RecoveryAnchor.Mode = RecoveryAnchorModeCallsAfterRemoval },
		"anchor mode":                     func(o *ExperimentOptions) { o.RecoveryAnchor.Mode = "x" },
		"anchor tail 0":                   func(o *ExperimentOptions) { o.RecoveryAnchor.TailS = 0 },
		"anchor tail > 300":               func(o *ExperimentOptions) { o.RecoveryAnchor.TailS = 301 },
		// the tail is inside the window rule: 420 + 30 + 300 + tail + 60 <= 1500
		"anchor tail past the window": func(o *ExperimentOptions) { o.RecoveryAnchor.TailS = 300; o.Timing.ObservationWindowS = 1000 },
		"jitter below the scrape":     func(o *ExperimentOptions) { o.ScrapeIntervalS = 31 }, // jitter 30
		"scrape above 60 s":           func(o *ExperimentOptions) { o.ScrapeIntervalS = 61; o.Timing.OnsetJitterS = 61 },
	}
	for name, mut := range cases {
		o := moreOpts()
		mut(&o)
		if _, err := base.WithExperimentOptions(o); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := base.WithExperimentOptions(func() ExperimentOptions {
		o := moreOpts()
		o.RecoveryAnchor.Mode = RecoveryAnchorModeCallsAfterRemoval
		return o
	}()); err == nil || !strings.Contains(err.Error(), "UNSUPPORTED") {
		t.Fatalf("calls_started_after_removal: %v", err)
	}
}

// The screen's ceiling is the guard's adopted internal ceiling, never above.
func TestB1ScreenCeilingIsTheGuardInternalCeiling(t *testing.T) {
	if guardbridge.Ceilings["internal_http_rps_max"] != InternalCeilingRPS {
		t.Fatalf("guard internal ceiling %v, screen %v", guardbridge.Ceilings["internal_http_rps_max"], InternalCeilingRPS)
	}
}

func TestB1ScreenDecision(t *testing.T) {
	defer EnableRecoveryAnchorForTest()()
	s, err := v2E2(t).WithExperimentOptions(moreOpts())
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Unix(1_800_000_000, 0)
	probe := func(b float64, ok bool, perr error) ScreenProbe {
		return func(context.Context, time.Time, time.Time) (float64, bool, error) { return b, ok, perr }
	}
	// 49 x 4 x 1.5 = 294 < 300: admitted; 50 x 6 = 300 >= 300: refused.
	if r, err := screen(context.Background(), s, probe(49, true, nil), t0, t0.Add(time.Minute)); err != nil || r.Verdict != ScreenAdmitted || r.ProjectedRPS != 294 {
		t.Fatalf("admitted: %+v %v", r, err)
	}
	for name, p := range map[string]ScreenProbe{
		"at the ceiling": probe(50, true, nil), "unobserved": probe(0, false, nil), "query error": probe(0, false, errors.New("x")),
		"negative": probe(-1, true, nil), "no probe": nil,
	} {
		r, err := screen(context.Background(), s, p, t0, t0.Add(time.Minute))
		if !errors.Is(err, ErrScreenRefused) || r == nil || r.Verdict != ScreenRefused {
			t.Errorf("%s: %+v %v", name, r, err)
		}
	}
	// No screen declared: nothing, whatever the probe.
	if r, err := screen(context.Background(), v2E2(t), nil, t0, t0.Add(time.Minute)); r != nil || err != nil {
		t.Fatalf("undeclared: %+v %v", r, err)
	}
}

// MAJOR-3: a policy no looser than DefaultPolicy needs no derivation.
func TestB1TighterDrainNeedsNoDerivation(t *testing.T) {
	defer EnableRecoveryAnchorForTest()()
	o := moreOpts()
	o.DrainPolicy = &ExperimentDrainPolicy{QueueDepthFloor: 4, QueueDepthFactor: 1.5, RateFactor: 1.2, RateSlackRPS: 1, LookbackS: 30}
	if _, err := v2E2(t).WithExperimentOptions(o); err != nil {
		t.Fatalf("tighter policy refused: %v", err)
	}
	o.DrainPolicy.LookbackS = 31 // any other lookback is looser
	if _, err := v2E2(t).WithExperimentOptions(o); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("lookback 31 s without a derivation: %v", err)
	}
}

// MINOR-1: the recovery grace covers the tail as well.
func TestB1GraceCoversTheTail(t *testing.T) {
	defer EnableRecoveryAnchorForTest()()
	o := moreOpts() // tail 20, recovery observation 60, poll 2: grace > 82
	o.Timing.RecoveryGraceS = 82
	if _, err := v2E2(t).WithExperimentOptions(o); !errors.Is(err, ErrInvalidScenario) {
		t.Fatalf("grace 82 admitted: %v", err)
	}
	o.Timing.RecoveryGraceS = 83
	if _, err := v2E2(t).WithExperimentOptions(o); err != nil {
		t.Fatal(err)
	}
}

// N-1: the tail is bounded by the declared world maximum in-flight duration.
func TestB1TailBoundedByMaxInflight(t *testing.T) {
	defer EnableRecoveryAnchorForTest()()
	for name, mut := range map[string]func(*ExperimentRecoveryAnchor){
		"tail 21 > max in-flight 20": func(a *ExperimentRecoveryAnchor) { a.TailS = 21 },
		"no max in-flight":           func(a *ExperimentRecoveryAnchor) { a.MaxInflightS = 0 },
		"max in-flight above 300":    func(a *ExperimentRecoveryAnchor) { a.MaxInflightS = 301 },
		"no provenance":              func(a *ExperimentRecoveryAnchor) { a.MaxInflightProvenance = "" },
	} {
		o := moreOpts()
		mut(o.RecoveryAnchor)
		if _, err := v2E2(t).WithExperimentOptions(o); !errors.Is(err, ErrInvalidScenario) {
			t.Errorf("%s: %v", name, err)
		}
	}
	o := moreOpts()
	o.RecoveryAnchor.TailS, o.RecoveryAnchor.MaxInflightS = 2, 2.53
	if _, err := v2E2(t).WithExperimentOptions(o); err != nil {
		t.Fatalf("tail 2 under a 2.53 s bound: %v", err)
	}
}

// delta-4 G-1: with the gate closed (RecoveryAnchorEnabled false) any
// recovery_anchor is refused, whatever produced the options.
func TestG1AnchorGateClosed(t *testing.T) {
	if RecoveryAnchorEnabled {
		t.Fatal("the anchor gate is open")
	}
	_, err := v2E2(t).WithExperimentOptions(moreOpts())
	if !errors.Is(err, ErrInvalidScenario) || !strings.Contains(err.Error(), "recovery_anchor disabled pending N-5") {
		t.Fatalf("anchor admitted with the gate closed: %v", err)
	}
	o := moreOpts()
	o.RecoveryAnchor = nil
	if _, err := v2E2(t).WithExperimentOptions(o); err != nil {
		t.Fatalf("without the anchor: %v", err)
	}
}
