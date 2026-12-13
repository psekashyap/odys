package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

var prodRuntime = production.Runtime{GeneratorSHA: factoryGeneratorSHA, ArenaImageRepository: "docker.io/library/arena-runtime",
	ArenaImageDigest: "sha256:" + strings.Repeat("a", 64)}

var (
	prodOnce  sync.Once
	prodSched production.Schedule
	prodRaw   []byte
	prodSHA   string
	prodErr   error
)

// prodSchedule is a real SEALED E0001 of this test build's generator.
func prodSchedule(t *testing.T) (production.Sealed, production.Schedule, []byte, string) {
	t.Helper()
	s, err := production.Load()
	if err != nil {
		t.Fatal(err)
	}
	prodOnce.Do(func() {
		p := production.SealedParameters{Schema: production.SealedParametersSchema, CampaignID: production.CampaignID, AuthoritySHA256: s.SHA256,
			ArenaGateSHA256: strings.Repeat("9", 64), GeneratorSHA: factoryGeneratorSHA, KubeContext: "kind-arena-day6", ClusterUID: s.Authority.Cohort.KubeSystemUID,
			SealedBy: "test", SealedAt: time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)}
		for _, f := range []string{"DB_LOCK_CONTENTION", "LATENCY_DEGRADATION", "REDIS_SLOW", "SERVICE_ERROR"} {
			fam, _ := s.Authority.Family(f)
			index := 1
			if len(fam.Ladder) == 1 {
				index = 0
			}
			p.Families = append(p.Families, production.SealedFamily{Family: f, ActuatorID: fam.ActuatorID, Params: fam.Ladder[index], LadderIndex: index,
				ReceiptSHA256: strings.Repeat("1", 64), CalibrationSHA256: strings.Repeat("2", 64)})
		}
		raw, _ := json.Marshal(p)
		var params production.SealedParametersFile
		if params, prodErr = production.DecodeSealedParameters(raw, s); prodErr != nil {
			return
		}
		prodSched, prodErr = production.Derive(production.DeriveInput{Sealed: s, Runtime: prodRuntime, Params: &params, Epoch: 1,
			Judge: production.WorldJudge{Authority: s.Authority, Runtime: prodRuntime}})
		if prodErr == nil {
			prodRaw, prodSHA, prodErr = prodSched.Encode()
		}
	})
	if prodErr != nil {
		t.Fatal(prodErr)
	}

	return s, prodSched, prodRaw, prodSHA
}

// prodRun writes one slot's real plan (schedule, targets, context, private
// roots) and returns the gate's configuration, deps and run identity.
func prodRun(t *testing.T, mode factory.EpisodeMode, mutateCtx func(*factory.CampaignContext), schedBytes func([]byte) []byte) (live.Config, deps, gateRun, production.Slot) {
	t.Helper()
	s, sched, raw, sha := prodSchedule(t)
	var slot production.Slot
	for _, sl := range sched.Slots {
		if sl.EpisodeMode == mode && sl.Runnable() {
			slot = sl

			break
		}
	}
	l := production.Layout{Root: t.TempDir()}
	plan, err := production.BuildSlotPlan(s, sched, sha, l, slot.Sequence, factory.QualificationNone, factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty})
	if err != nil {
		t.Fatal(err)
	}
	if schedBytes != nil {
		raw = schedBytes(raw)
	}
	for _, f := range []struct {
		path string
		raw  []byte
	}{{l.SchedulePath(1), raw}, {plan.TargetsPath, plan.Files[0].Raw}} {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path, f.raw, 0o400); err != nil {
			t.Fatal(err)
		}
	}
	ctx := plan.Context
	if mutateCtx != nil {
		mutateCtx(&ctx)
	}
	ctxRaw, _ := json.Marshal(ctx)
	for _, dir := range []string{ctx.DQSidecarRoot, ctx.ExperimentTruthRoot} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := live.LoadConfig(bytes.NewReader(plan.Files[0].Raw))
	if err != nil {
		t.Fatal(err)
	}
	var called bool
	d := gateBDeps(t, &called)
	base := d.getenv
	ctxPath := filepath.Join(t.TempDir(), "context.json")
	if err := os.WriteFile(ctxPath, ctxRaw, 0o400); err != nil {
		t.Fatal(err)
	}
	d.getenv = func(k string) string {
		if k == EnvFactoryV4Context {
			return ctxPath
		}

		return base(k)
	}

	return cfg, d, gateRun{episodeID: slot.EpisodeID, seed: slot.Seed, build: qualification.BuildIdentity{VCSRevision: factoryGeneratorSHA}}, slot
}

func prodScenario(t *testing.T, id episodeharness.ID, faults []string, cfg live.Config) (episodeharness.Scenario, label) {
	t.Helper()
	sc, err := buildScenario(id, faults, cfg)
	if err != nil {
		t.Fatal(err)
	}

	return sc, label{catalogueID: string(id), healthy: id == episodeharness.E1}
}

// arena-gate admits a production episode only as its sealed slot: HEALTHY as
// the qualified v4 E1 load-profile scenario, CONTROLLED_FAULT as the v5 E2
// overlay on the same load-profile mechanism.
func TestProductionEpisodesAreAdmittedOnlyAsTheirSealedSlot(t *testing.T) {
	cfg, d, gr, slot := prodRun(t, factory.EpisodeModeHealthy, nil, nil)
	sc, lbl := prodScenario(t, episodeharness.E1, nil, cfg)
	var out, errOut bytes.Buffer
	run, healthy, _, code := prepareFactoryV4(sc, lbl, cfg, d, gr, &out, &errOut)
	if code != exitOK || run == nil || run.slot == nil || !strings.Contains(out.String(), "PRODUCTION_EPISODE_VERIFIED") || !strings.Contains(out.String(), slot.ProductionID) {
		t.Fatalf("healthy production slot refused: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
	if healthy.Version != episodeharness.Version || !worldgen.IsHealthyLoadProfileTraffic(healthy.Plan.Traffic) || healthy.Plan.Arm != episode.ArmHealthy {
		t.Fatalf("healthy production scenario v%d %+v", healthy.Version, healthy.Plan.Traffic)
	}

	cfg, d, gr, fslot := prodRun(t, factory.EpisodeModeControlledFault, nil, nil)
	sc, lbl = prodScenario(t, episodeharness.E2, []string{fslot.Fault.ActuatorID}, cfg)
	out.Reset()
	errOut.Reset()
	run, faulted, flbl, code := prepareFactoryV4(sc, lbl, cfg, d, gr, &out, &errOut)
	if code != exitOK || run == nil || run.slot == nil || run.slot.EpisodeMode != factory.EpisodeModeControlledFault {
		t.Fatalf("controlled-fault production slot refused: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
	if faulted.Version != episodeharness.FactoryFaultVersion || !worldgen.IsHealthyLoadProfileTraffic(faulted.Plan.Traffic) ||
		faulted.Plan.ObservationWindow != 1020*time.Second || flbl.requiredLoadRPS != 0 {
		t.Fatalf("fault overlay scenario v%d %+v", faulted.Version, faulted.Plan.Traffic)
	}

	refused := func(name, want string, cfg live.Config, d deps, gr gateRun, id episodeharness.ID, faults []string) {
		t.Helper()
		sc, lbl := prodScenario(t, id, faults, cfg)
		var out, errOut bytes.Buffer
		run, _, _, code := prepareFactoryV4(sc, lbl, cfg, d, gr, &out, &errOut)
		if code == exitOK || run != nil || !strings.Contains(out.String(), want) {
			t.Errorf("%s: code=%d out=%q err=%q", name, code, out.String(), errOut.String())
		}
	}
	// A controlled-fault slot run as a healthy episode.
	cfg, d, gr, fslot = prodRun(t, factory.EpisodeModeControlledFault, nil, nil)
	refused("fault slot as E1", "reason="+production.RefuseFaultPlanMismatch, cfg, d, gr, episodeharness.E1, nil)
	// A healthy slot whose context claims CONTROLLED_FAULT.
	cfg, d, gr, _ = prodRun(t, factory.EpisodeModeHealthy, func(c *factory.CampaignContext) {
		c.EpisodeMode = factory.EpisodeModeControlledFault
		c.ControlledFault = &factory.ControlledFaultPlan{Family: "SERVICE_ERROR", ActuatorID: actuator.ActuatorErrorRate, TargetService: "svc-001",
			ProviderKind: "workload_control", ProviderRef: "target/x", Params: map[string]int64{"error_ppm": 100000}, ExpectedCondition: "SERVICE_ERROR_RATE",
			SealedParametersSHA256: strings.Repeat("3", 64)}
	}, nil)
	refused("mode relabel", "reason="+production.RefuseModeMismatch, cfg, d, gr, episodeharness.E1, nil)
	// Tampered schedule bytes under the original pin.
	cfg, d, gr, _ = prodRun(t, factory.EpisodeModeHealthy, nil, func(b []byte) []byte { return append(append([]byte(nil), b...), ' ') })
	refused("tampered schedule", "reason="+production.RefuseScheduleInvalid, cfg, d, gr, episodeharness.E1, nil)
	// Wrong seed / episode / build.
	cfg, d, gr, _ = prodRun(t, factory.EpisodeModeHealthy, nil, nil)
	gr.seed++
	refused("seed", "reason="+production.RefuseEpisodeMismatch, cfg, d, gr, episodeharness.E1, nil)
	cfg, d, gr, _ = prodRun(t, factory.EpisodeModeHealthy, nil, nil)
	gr.build.VCSModified = true
	refused("dirty build", "reason="+production.RefuseBuildNotClean, cfg, d, gr, episodeharness.E1, nil)
	cfg, d, gr, _ = prodRun(t, factory.EpisodeModeHealthy, nil, nil)
	cfg.Episode.World.ClusterPods++
	refused("world", "reason="+production.RefuseWorldMismatch, cfg, d, gr, episodeharness.E1, nil)
}

// HEALTHY parity at the gate: a v1 Factory-v4 context still refuses any
// faulted scenario exactly as before.
func TestV1FactoryContextStillRefusesFaultedScenarios(t *testing.T) {
	cfg, _ := factoryConfig(t, worldgen.LoadProfileHealthyNormal, eligibleAt(4))
	d, _ := factoryDeps(t, nil)
	sc, err := buildScenario(episodeharness.E2, []string{actuator.ActuatorRedisLatency}, day5EpisodeConfig())
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	run, _, _, code := prepareFactoryV4(sc, label{catalogueID: "E2"}, cfg, d, testGateRun, &out, &errOut)
	if code == exitOK || run != nil || !strings.Contains(out.String(), "NOT_A_HEALTHY_SCENARIO") {
		t.Fatalf("v1 context admitted a faulted scenario: %s", out.String())
	}
}

// The evaluator-private experiment truth carries the run's journaled
// instants and lands only under the context's experiment-truth root.
func TestProductionExperimentTruthIsWrittenPrivately(t *testing.T) {
	cfg, d, gr, slot := prodRun(t, factory.EpisodeModeControlledFault, nil, nil)
	sc, lbl := prodScenario(t, episodeharness.E2, []string{slot.Fault.ActuatorID}, cfg)
	var out, errOut bytes.Buffer
	run, sc5, _, code := prepareFactoryV4(sc, lbl, cfg, d, gr, &out, &errOut)
	if code != exitOK {
		t.Fatalf("refused: %s %s", out.String(), errOut.String())
	}
	t0 := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	applied := t0.Add(200 * time.Second)
	res := episodeharness.Result{OnsetShift: 20 * time.Second, Faults: []episodeharness.FaultReport{{
		FaultID: slot.Fault.ActuatorID, RecoveryMode: fault.TargetNativeTTL, AppliedAt: applied, RecoveryRequestedAt: applied.Add(240 * time.Second),
		RemovedAt: applied.Add(240 * time.Second), Outcome: episode.FaultOutcome{Actuation: episode.ActuationApplied, Effect: episode.EffectObserved, Recovery: episode.RecoveryRecovered},
		Steps: []episodeharness.Step{{Name: actuator.StepInject, At: applied}, {Name: actuator.StepObserveActuation, Status: "APPLIED", At: applied.Add(time.Second)},
			{Name: actuator.StepObserveEffect, At: applied.Add(90 * time.Second)}},
		Effect:   &episodeharness.PhaseRecord{Start: applied, End: applied.Add(240 * time.Second)},
		Recovery: &episodeharness.PhaseRecord{Start: applied.Add(240 * time.Second), End: applied.Add(290 * time.Second)},
	}}}
	m := writtenTrainableManifest(t0, slot.EpisodeID)
	path, err := writeExperimentTruth(run, factoryEpisode{episodeID: slot.EpisodeID, scenario: sc5, result: res}, m, strings.Repeat("4", 64))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(path) != run.context.ExperimentTruthRoot {
		t.Fatalf("truth written to %s", path)
	}
	rec, _, err := experimenttruth.Read(run.context.ExperimentTruthRoot, slot.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.EpisodeMode != factory.EpisodeModeControlledFault || rec.FaultFamily != slot.Fault.Family || rec.FaultTarget.Service != slot.Fault.TargetService ||
		!rec.InjectionTime.Equal(applied) || rec.RecoveryComplete == nil || rec.HarnessRecoveryRole != "EXPERIMENT_RESTORATION" ||
		rec.FaultConfig.ScheduledOffsetNS != int64(200*time.Second) || rec.ExpectedExperimentalCondition != slot.Fault.ExpectedCondition {
		t.Fatalf("record %+v", rec)
	}
}

func writtenTrainableManifest(t0 time.Time, episodeID string) dataset.Manifest {
	return dataset.Manifest{Schema: dataset.ManifestSchema, EpisodeID: episodeID, WindowStart: t0, WindowEnd: t0.Add(720 * time.Second),
		TruthSeal: "sha256:t", ScenarioDigest: "sha256:s",
		Phases: &dataset.Phases{Baseline: &dataset.PhaseRecord{Phase: "BASELINE", Start: t0.Add(-157 * time.Second), End: t0.Add(-37 * time.Second)}}}
}
