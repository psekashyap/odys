package episodeharness_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// B1: an experiment-options.v2 phase policy is the run's policy.

func b1Policy() *episodeharness.ExperimentPhasePolicy {
	return &episodeharness.ExperimentPhasePolicy{Version: episodeharness.ExperimentPhasePolicyVersion, BaselineConsecutive: 2, BaselinePollS: 20, BaselineTimeoutS: 240, HealthyMinObservationS: 180,
		EffectMinEvidenceS: 90, EffectConsecutive: 3, EffectPollS: 10, RecoveryMinEvidenceS: 30, RecoveryConsecutive: 2, RecoveryPollS: 10}
}

func b1Scenario(t *testing.T) episodeharness.Scenario {
	t.Helper()
	req, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyLow, 5000)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := req.TrafficProfile()
	if err != nil {
		t.Fatal(err)
	}
	sc, err := e2(t, f2).WithFactoryLoadTraffic(plan)
	if err != nil {
		t.Fatal(err)
	}
	sc, err = sc.WithExperimentOptions(episodeharness.ExperimentOptions{Schema: episodeharness.ExperimentOptionsSchemaV2, PhasePolicy: b1Policy(),
		Timing: &episodeharness.ExperimentTiming{ObservationWindowS: 900, BaselineS: 240, OnsetJitterS: 20,
			Faults: []episodeharness.ExperimentFaultTiming{{OnsetS: 300, TTLS: 300}}, RecoveryObservationS: 60, RecoveryGraceS: 180}})
	if err != nil {
		t.Fatal(err)
	}

	return sc
}

func TestB1PhasePolicyRunsAndIsRecorded(t *testing.T) {
	sc := b1Scenario(t)
	want, declared := sc.ExperimentPhasePolicy()
	if !declared {
		t.Fatal("v2 options declare no phase policy")
	}
	r := newRigAtScale(t, adaptiveScale, f2)
	r.phases = want
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res, err := r.runner().Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-b1-policy", EpisodeSeed: episodeSeed})
	archived(t, r, sc, res, err)
	if res.Phases.PolicyDigest != want.Digest() || res.Phases.PolicyDigest == episodeharness.DefaultPhasePolicy.Digest() {
		t.Fatalf("recorded policy %s, declared %s", res.Phases.PolicyDigest, want.Digest())
	}
	if b := res.Phases.Baseline; b == nil || b.Consecutive < 2 {
		t.Fatalf("baseline did not take the declared 2 consecutive admissions: %+v", b)
	}
	if fp := res.Phases.Faults; len(fp) != 1 || fp[0].Effect == nil ||
		(fp[0].Effect.StopReason == episodeharness.StopEffectEstablished && fp[0].Effect.Consecutive < 3) {
		t.Fatalf("effect phase %+v", fp)
	}
	// The live discovery lag is recorded on the recovery phase.
	if r := res.Phases.Faults[0].Recovery; r == nil || r.RecoveryEntryLagS < 0 || r.RecoveryEntryLagS > 60 || res.Phases.Faults[0].ClearedAt.IsZero() {
		t.Fatalf("recovery entry lag %+v", r)
	}
}

func TestB1RunnerRefusesAnotherPhasePolicy(t *testing.T) {
	sc := b1Scenario(t)
	for name, p := range map[string]episodeharness.PhasePolicy{
		"zero (default)": {},
		"default":        episodeharness.DefaultPhasePolicy,
	} {
		r := newRigAtScale(t, adaptiveScale, f2)
		r.phases = p
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, err := r.runner().Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-b1-mismatch", EpisodeSeed: episodeSeed})
		cancel()
		if !errors.Is(err, episodeharness.ErrRunner) {
			t.Errorf("%s: %v", name, err)
		}
		if n := len(r.journalRecords()); n != 0 {
			t.Errorf("%s: %d journal records before the refusal", name, n)
		}
	}
}

// realizedEnv adds a measured front door to the fake environment (liveenv
// reports it from the baseline metric plane).
type realizedEnv struct {
	*harnesstest.Environment
	observed float64
}

func (e realizedEnv) Traffic() episodeharness.TrafficRealization {
	return episodeharness.TrafficRealization{ObservedBaselineRPS: e.observed, TargetedStreams: e.Targeted}
}

// B5 (m-4): the realized front door + the targeted streams stay within the
// ingress ceiling, checked at the end of the baseline, before injection.
func TestB5RealizedFrontDoorPlusStreamsWithinTheCeiling(t *testing.T) {
	svc := harnesstest.Choice(f2).Target.Service
	load := []worldgen.TargetedStream{{Service: svc, MilliRPS: 1700}}
	for name, tc := range map[string]struct {
		observed float64
		report   bool
		ok       bool
	}{
		"planned 1.25 realized 1.25": {1.25, true, true},
		"realized at the ceiling":    {1.3, true, true},
		"realized over the ceiling":  {1.301, true, false},
		"not a rate":                 {-1, true, false},
		"no measured front door":     {0, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRigAtScale(t, adaptiveScale, f2)
			r.env.Targeted = load
			rn := r.runner()
			if tc.report {
				rn.Env = realizedEnv{Environment: r.env, observed: tc.observed}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			res, err := rn.Run(ctx, v2RunnerScenario(t, load), episodeharness.RunInput{EpisodeID: "ep-b5-realized", EpisodeSeed: episodeSeed})
			if tc.ok {
				archived(t, r, v2RunnerScenario(t, load), res, err)

				return
			}
			if !errors.Is(err, episodeharness.ErrRunner) {
				t.Fatalf("err %v", err)
			}
			for _, f := range res.Phases.Faults {
				if f.Effect != nil {
					t.Fatalf("a fault was driven after a refused baseline: %+v", f)
				}
			}
		})
	}
}

func screenScenario(t *testing.T, x *episodeharness.ExperimentScreen, anchor *episodeharness.ExperimentRecoveryAnchor) episodeharness.Scenario {
	t.Helper()
	req, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyLow, 5000)
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := req.TrafficProfile()
	sc, err := e2(t, f2).WithFactoryLoadTraffic(plan)
	if err != nil {
		t.Fatal(err)
	}
	sc, err = sc.WithExperimentOptions(episodeharness.ExperimentOptions{Schema: episodeharness.ExperimentOptionsSchemaV2, PhasePolicy: b1Policy(),
		PreInjectionScreen: x, RecoveryAnchor: anchor,
		Timing: &episodeharness.ExperimentTiming{ObservationWindowS: 900, BaselineS: 240, OnsetJitterS: 20,
			Faults: []episodeharness.ExperimentFaultTiming{{OnsetS: 300, TTLS: 300}}, RecoveryObservationS: 60, RecoveryGraceS: 180}})
	if err != nil {
		t.Fatal(err)
	}

	return sc
}

// The screen refuses before anything is injected (no fault journal record),
// and records SCREEN_REFUSED; an admitted screen lets the episode run.
func TestB1PreInjectionScreenRefusesBeforeInjection(t *testing.T) {
	x := &episodeharness.ExperimentScreen{Metric: episodeharness.ScreenMetric, Amplification: 10, Stress: 2, CeilingRPS: 200}
	sc := screenScenario(t, x, nil)
	p, _ := sc.ExperimentPhasePolicy()
	r := newRigAtScale(t, adaptiveScale, f2)
	r.phases = p
	rn := r.runner()
	rn.Screen = func(context.Context, time.Time, time.Time) (float64, bool, error) { return 10, true, nil } // 10 x 10 x 2 = 200 >= 200
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := rn.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-b1-screen-no", EpisodeSeed: episodeSeed})
	if !errors.Is(err, episodeharness.ErrScreenRefused) || res.Screen == nil || res.Screen.Verdict != episodeharness.ScreenRefused || res.Screen.ProjectedRPS != 200 {
		t.Fatalf("refusal: %v %+v", err, res.Screen)
	}
	if n := len(r.journalRecords()); n != 0 {
		t.Fatalf("%d fault journal records after a screen refusal", n)
	}

	r2 := newRigAtScale(t, adaptiveScale, f2)
	r2.phases = p
	rn2 := r2.runner()
	rn2.Screen = func(context.Context, time.Time, time.Time) (float64, bool, error) { return 9.9, true, nil }
	ctx2, cancel2 := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel2()
	res2, err := rn2.Run(ctx2, sc, episodeharness.RunInput{EpisodeID: "ep-b1-screen-ok", EpisodeSeed: episodeSeed})
	archived(t, r2, sc, res2, err)
	if res2.Screen == nil || res2.Screen.Verdict != episodeharness.ScreenAdmitted {
		t.Fatalf("admitted screen %+v", res2.Screen)
	}
}

// recovery_anchor after_restore_tail: RECOVERY starts at removal + tail.
func TestB1RecoveryAnchorAfterRestoreTail(t *testing.T) {
	defer episodeharness.EnableRecoveryAnchorForTest()()
	sc := screenScenario(t, nil, &episodeharness.ExperimentRecoveryAnchor{Mode: episodeharness.RecoveryAnchorModeAfterRestoreTail, TailS: 20, MaxInflightS: 20, MaxInflightProvenance: "DECLARED"})
	p, _ := sc.ExperimentPhasePolicy()
	r := newRigAtScale(t, adaptiveScale, f2)
	r.phases = p
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res, err := r.runner().Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-b1-anchor", EpisodeSeed: episodeSeed})
	archived(t, r, sc, res, err)
	if len(res.Phases.Faults) != 1 {
		t.Fatalf("faults %+v", res.Phases.Faults)
	}
	fp := res.Phases.Faults[0]
	if fp.RecoveryAnchor != episodeharness.RecoveryAnchorAfterRestoreTail || fp.RecoveryTailNS != int64(20*time.Second) ||
		fp.Recovery == nil || !fp.Recovery.Start.Equal(fp.ClearedAt.Add(20*time.Second)) {
		t.Fatalf("anchored recovery %+v (cleared %s)", fp.Recovery, fp.ClearedAt)
	}
}
