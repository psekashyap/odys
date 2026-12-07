package factory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// HEALTHY parity: the DQ sidecars of the qualified Factory-v4 fixtures are
// byte-identical to those the unmodified source produced
// (factory-v4-production-v1-authority/golden/GOLDEN-CAPTURE.txt).
// Re-pinned 2026-12-07: the trace sink and the load-evidence rule are sized
// for the 17 min capture window, which changes the generated worlds these
// sidecars record (with the 12 min sizing they still match).
func TestD7F4PHealthySidecarsAreByteIdenticalToQualifiedFactoryV4(t *testing.T) {
	for _, f := range []struct {
		name    string
		seed    int64
		regime  string
		profile worldgen.HealthyLoadProfile
		rpsFrac float64
		infl    float64
		verdict dataset.Disposition
		nilView bool
		golden  string
	}{
		{"normal-095", 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, 0.95, 6, dataset.Trainable, false, "ad4ff7a5621367478a40ffe4214eee66c508d4ac80f982747f85dd2d6778c81d"},
		{"normal-100", 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, 1.0, 2, dataset.Trainable, false, "32e45f6963c11ac921a25bedfedc07136acfec4e02a27c8f5dc5142b578dc98c"},
		{"normal-nt", 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, 1.0, 2, dataset.NotTrainable, false, "f5d6807d1525e76e5a00053f073513d18703caeb6e9f6b8f1960f02ebeb07a2d"},
		{"normal-noview", 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, 1.0, 2, dataset.Trainable, true, "6137ca53ded2e11abb123f30fc5bb6b33fbb20e9473e56027094e3655ba58ac8"},
		{"normal-under", 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, 0.5, 2, dataset.Trainable, false, "3d29871d24927a1790e3636ff66f51c1e0f6071aaa47a1c7dc9a61622b165035"},
		{"low-dense", 41007, "small_dense", worldgen.LoadProfileHealthyLow, 1.0, 1, dataset.Trainable, false, "01449fe0743957292a4c08fa149d9c63154b6156e09441627c93a83229938006"},
	} {
		w := newLiveWorld(t, f.seed, f.regime, f.profile, eligible(4))
		target := float64(w.world.LoadProfile.TargetMilliRPS) / 1000
		var brain []byte
		if !f.nilView {
			brain = view(t, brainview.CaptureComplete, healthySeries(w, f.rpsFrac*target, f.infl, 0.2, 0.1)...)
		}
		s, err := ProduceEpisodeEvidence(liveEvidence(t, w, f.verdict, brain))
		if err != nil {
			t.Fatal(f.name, err)
		}
		raw, err := canonicalIndentedJSON(s)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		if got := hex.EncodeToString(sum[:]); got != f.golden {
			t.Errorf("%s: healthy sidecar %s, qualified golden %s", f.name, got, f.golden)
		}
		if s.ControlledFaultLoad != nil {
			t.Errorf("%s: a healthy sidecar carries a controlled-fault record", f.name)
		}
	}
}

// counterFrom is a counter growing at rate per second from instant from.
func counterFrom(rate float64, from time.Time) func(int) float64 {
	return func(i int) float64 {
		at := liveStart.Add(time.Duration(i) * liveStep)
		if at.Before(from) {
			return 0
		}

		return rate * at.Sub(from).Seconds()
	}
}

// faultSeries is a healthy world whose ingress turns 40% errors with 10x
// in-flight after injection, with target carrying targetRPS throughout.
func faultSeries(w liveWorld, rps, targetRPS float64, target string, injection time.Time, preErrors bool) []brainview.RawSeries {
	out := healthySeries(w, rps, 2, 0.2, 0.1)
	// Replace the front door's in-flight with a level that jumps at injection.
	for i, s := range out {
		if s.Labels["__name__"] == "inflight_requests" {
			out[i] = raw("inflight_requests", map[string]string{"service": "svc-000"}, func(i int) float64 {
				if liveStart.Add(time.Duration(i) * liveStep).Before(injection) {
					return 2
				}

				return 500
			})
		}
	}
	errFrom := injection
	if preErrors {
		errFrom = liveStart
	}
	out = append(out,
		raw("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "500"}, counterFrom(0.4*rps, errFrom)),
		raw("http_requests_total", map[string]string{"service": target, "endpoint": "/work", "status": "200"}, counterPerSecond(targetRPS)),
	)

	return out
}

func cfEvidence(t *testing.T, w liveWorld, verdict dataset.Disposition, brain []byte, target string, injection time.Time) LiveEpisodeEvidence {
	in := liveEvidence(t, w, verdict, brain)
	in.ControlledFault = &ControlledFaultEvidence{InjectionAt: injection, TargetService: target}
	// A live production episode always samples CPU/memory.
	in.Resources = resourceFixture(t, in.EpisodeID, w.world, liveStart, liveEnd, nil)

	return in
}

func cfTarget(w liveWorld) string {
	for _, s := range w.world.Services {
		if s.Name != "svc-000" {
			return s.Name
		}
	}

	return ""
}

func hasCF(s DQSidecar, r ControlledFaultLoadReason) bool {
	if s.ControlledFaultLoad == nil {
		return false
	}
	for _, x := range s.ControlledFaultLoad.Reasons {
		if x == r {
			return true
		}
	}

	return false
}

// D1: expected degradation during the fault never fails load
// qualification, while the same evidence judged by the healthy rule would.
func TestD7F4PControlledFaultDegradationDoesNotFailLoadQualification(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	rate := float64(w.world.LoadProfile.TargetMilliRPS) / 1000
	target := cfTarget(w)
	injection := liveStart.Add(200 * time.Second)
	brain := view(t, brainview.CaptureComplete, faultSeries(w, rate, 2.0, target, injection, false)...)

	healthyRule, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, brain))
	if err != nil {
		t.Fatal(err)
	}
	if !hasDQ(healthyRule, DQLoadProfileNotQualified) || !hasLoadReason(healthyRule, LoadReasonNotHealthyErrors) {
		t.Fatalf("the healthy rule should refuse the degraded window: %v %+v", healthyRule.FitnessReasons, healthyRule.LoadProfile.Reasons)
	}

	s, err := ProduceEpisodeEvidence(cfEvidence(t, w, dataset.Trainable, brain, target, injection))
	if err != nil {
		t.Fatal(err)
	}
	cf := s.ControlledFaultLoad
	if cf == nil || cf.Verdict != LoadQualifiedYes || len(cf.Reasons) != 0 || cf.Version != "v2" {
		t.Fatalf("controlled-fault record %+v", cf)
	}
	if hasDQ(s, DQLoadProfileNotQualified) || s.LoadProfile.LoadProfileQualified != LoadQualifiedYes {
		t.Fatalf("degradation during the fault failed load qualification: %v %+v", s.FitnessReasons, s.LoadProfile.Reasons)
	}
	if !cf.SegmentEnd.Equal(injection) || !cf.SegmentStart.Equal(liveStart) || cf.TargetObservedRPS == nil || *cf.TargetObservedRPS < 1.99 {
		t.Fatalf("segment/target %+v", cf)
	}
	if e := s.LoadProfile.Observed.ObservedIngressErrorRatio; e == nil || *e != 0 {
		t.Fatalf("pre-injection error ratio %v", e)
	}
	// Whole-window telemetry completeness is still the sidecar's.
	if s.TelemetryCompleteness == nil || !s.TelemetryCompleteness.Signals[0].ExpectedWindow.End.Equal(liveEnd) {
		t.Fatal("telemetry completeness no longer covers the whole window")
	}
	raw, _ := json.Marshal(s)
	if back, err := DecodeDQSidecar(raw); err != nil || back.ControlledFaultLoad == nil {
		t.Fatalf("round trip: %v", err)
	}
}

func TestD7F4PControlledFaultConditionsFailClosed(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	rate := float64(w.world.LoadProfile.TargetMilliRPS) / 1000
	target := cfTarget(w)
	inj := liveStart.Add(200 * time.Second)
	for _, c := range []struct {
		name      string
		brain     []byte
		target    string
		injection time.Time
		verdict   dataset.Disposition
		want      ControlledFaultLoadReason
	}{
		{"target below 1 rps", view(t, brainview.CaptureComplete, faultSeries(w, rate, 0.5, target, inj, false)...), target, inj, dataset.Trainable, CFReasonTargetExerciseBelowMin},
		{"target never exercised", view(t, brainview.CaptureComplete, healthySeries(w, rate, 2, 0.2, 0.1)...), target, inj, dataset.Trainable, CFReasonTargetExerciseMissing},
		{"target not in world", view(t, brainview.CaptureComplete, faultSeries(w, rate, 2, target, inj, false)...), "svc-999", inj, dataset.Trainable, CFReasonTargetNotInWorld},
		{"segment short", view(t, brainview.CaptureComplete, faultSeries(w, rate, 2, target, liveStart.Add(90*time.Second), false)...), target, liveStart.Add(90 * time.Second), dataset.Trainable, CFReasonPreInjectionSegmentShort},
		{"injection outside window", view(t, brainview.CaptureComplete, faultSeries(w, rate, 2, target, inj, false)...), target, liveEnd.Add(time.Minute), dataset.Trainable, CFReasonInjectionOutsideWindow},
		{"degraded before injection", view(t, brainview.CaptureComplete, faultSeries(w, rate, 2, target, inj, true)...), target, inj, dataset.Trainable, CFReasonLoadNotEstablished},
		{"no archived view", nil, target, inj, dataset.Trainable, CFReasonPreInjectionEvidenceMissing},
		{"telemetry missing", view(t, brainview.CaptureComplete, raw("http_requests_total", map[string]string{"service": target, "endpoint": "/work", "status": "200"}, counterPerSecond(2))), target, inj, dataset.Trainable, CFReasonPreInjectionTelemetry},
		{"not trainable keeps no baseline", view(t, brainview.CaptureComplete, faultSeries(w, rate, 2, target, inj, false)...), target, inj, dataset.NotTrainable, CFReasonBaselineNotEstablished},
	} {
		s, err := ProduceEpisodeEvidence(cfEvidence(t, w, c.verdict, c.brain, c.target, c.injection))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !hasCF(s, c.want) || s.ControlledFaultLoad.Verdict != LoadQualifiedNo || !hasDQ(s, DQLoadProfileNotQualified) {
			t.Errorf("%s: reasons %+v fitness %v", c.name, s.ControlledFaultLoad, s.FitnessReasons)
		}
		if c.verdict == dataset.NotTrainable && s.DatasetFitness != FitnessExclude {
			t.Errorf("%s: NOT_TRAINABLE became %s", c.name, s.DatasetFitness)
		}
		if c.name == "telemetry missing" && !hasDQ(s, DQTelemetrySignalMissing) {
			t.Errorf("whole-window telemetry rule relaxed: %v", s.FitnessReasons)
		}
	}
}

func TestD7F4PControlledFaultRecordValidation(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	rate := float64(w.world.LoadProfile.TargetMilliRPS) / 1000
	inj := liveStart.Add(200 * time.Second)
	brain := view(t, brainview.CaptureComplete, faultSeries(w, rate, 2, cfTarget(w), inj, false)...)
	s, err := ProduceEpisodeEvidence(cfEvidence(t, w, dataset.Trainable, brain, cfTarget(w), inj))
	if err != nil {
		t.Fatal(err)
	}
	tamper := s
	cf := *s.ControlledFaultLoad
	cf.Verdict = LoadQualifiedNo
	tamper.ControlledFaultLoad = &cf
	if err := tamper.Validate(); !errors.Is(err, ErrInvalidDQSidecar) {
		t.Fatalf("NO without reasons accepted: %v", err)
	}
	cf2 := *s.ControlledFaultLoad
	cf2.Version = "v1" // superseded by v2 (D7A-CANARY-DQ-001)
	tamper.ControlledFaultLoad = &cf2
	if err := tamper.Validate(); !errors.Is(err, ErrInvalidDQSidecar) {
		t.Fatalf("unknown version accepted: %v", err)
	}
	if s.DatasetQualityContract != "v2" || DatasetQualityContract != "v2" {
		t.Fatal("dataset_quality_contract moved")
	}
}

func TestD7F4PCampaignContextV2(t *testing.T) {
	gen := int64(7)
	base := CampaignContext{
		Schema: CampaignContextSchemaV2, Program: "autonomous-aiops", CampaignOrigin: "D7F4_CONTINUOUS_PRODUCTION_V1", CampaignGeneration: &gen,
		SelectionMode: SelectionCampaignSampling, QualificationMode: QualificationNone,
		CampaignAuthoritySHA256: sha64("a"), RuntimeCohortID: "kind-arena-day6-16vcpu", DQSidecarRoot: "/p/evaluator-private/P000007/dq-sidecars",
		TopologyReferenceSet: ReferenceSetSelection{Mode: ReferenceSetEmpty},
		EpisodeMode:          EpisodeModeHealthy,
		ProductionSelection:  &ProductionSelectionRef{SchedulePath: "/p/epochs/E0001/SCHEDULE.json", ScheduleSHA256: sha64("b"), Sequence: 7},
		ExperimentTruthRoot:  "/p/evaluator-private/P000007/experiment-truth",
	}
	if err := base.Validate("/p/episodes/P000007/run/x/archive"); err != nil {
		t.Fatal(err)
	}
	cf := base
	cf.EpisodeMode = EpisodeModeControlledFault
	cf.ControlledFault = &ControlledFaultPlan{Family: "LATENCY_DEGRADATION", ActuatorID: "F-SERVICE-LATENCY", TargetService: "svc-003",
		ProviderKind: "workload_control", ProviderRef: "target/p000007", Params: map[string]int64{"latency_ms": 300},
		ExpectedCondition: "SERVICE_LATENCY", SealedParametersSHA256: sha64("c")}
	if err := cf.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(c *CampaignContext){
		"v1 with production fields": func(c *CampaignContext) { c.Schema = CampaignContextSchema },
		"healthy with fault plan":   func(c *CampaignContext) { c.ControlledFault = cf.ControlledFault },
		"fault without plan":        func(c *CampaignContext) { c.EpisodeMode = EpisodeModeControlledFault },
		"unknown mode":              func(c *CampaignContext) { c.EpisodeMode = "FAULTED" },
		"no selection":              func(c *CampaignContext) { c.ProductionSelection = nil },
		"sequence mismatch":         func(c *CampaignContext) { g := int64(8); c.CampaignGeneration = &g },
		"campaign freeze": func(c *CampaignContext) {
			c.CampaignSelection = &CampaignSelectionRef{FreezePath: "/f", FreezeSHA256: sha64("d")}
		},
		"truth root in archive": func(c *CampaignContext) { c.ExperimentTruthRoot = "/p/episodes/P000007/run/x/archive/t" },
		"relative truth root":   func(c *CampaignContext) { c.ExperimentTruthRoot = "truth" },
		"operator pinned":       func(c *CampaignContext) { c.SelectionMode = SelectionOperatorPinned },
	} {
		c := base
		mut(&c)
		if err := c.Validate("/p/episodes/P000007/run/x/archive"); !errors.Is(err, ErrInvalidCampaignContext) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
}

func sha64(c string) string {
	out := ""
	for len(out) < 64 {
		out += c
	}

	return out
}
