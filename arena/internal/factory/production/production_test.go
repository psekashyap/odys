package production

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

func TestAuthorityLoadsWithPinnedContracts(t *testing.T) {
	s := mustLoad(t)
	a := s.Authority
	if a.CampaignID != "D7F4_CONTINUOUS_PRODUCTION_V1" || a.Epoch.Size != 24 || a.Epoch.HealthySlots != 14 || a.Epoch.ControlledFaultSlots != 10 {
		t.Fatalf("identity/epoch %+v", a.Epoch)
	}
	c := a.Contracts
	if c.DatasetQualityContract != "v2" || c.TelemetryCompletenessSchema != "v2" || c.ProvenanceSchema != "v2" || c.GenerationConfigVersion != "v4" ||
		c.ControlledFaultLoadQualification != "v2" || c.ControlledFaultScenarioVersion != episodeharness.FactoryFaultVersion ||
		c.HealthyScenarioVersion != episodeharness.Version {
		t.Fatalf("contracts %+v", c)
	}
	if a.Execution.MaxConcurrentWorlds != 1 || a.Execution.AutomaticRetry || a.Execution.BoundedByGenerationCount {
		t.Fatal("execution invariants")
	}
	if len(s.Base) != 53+4+36 {
		t.Fatalf("base corpus %d worlds", len(s.Base))
	}
	d := a.Controller.Disk
	if d.WarningFreeGiB != 40 || d.PauseAtBoundaryFreeGiB != 25 || d.HardStopFreeGiB != 12 || d.ObserverMayDelete {
		t.Fatalf("disk floors %+v", d)
	}
	// The episode-timing contract is the harness's own.
	if c.PreInjectionSegmentSeconds != int(episodeharness.FactoryFaultMinPreInjection.Seconds()) ||
		c.FaultActiveSeconds != int(episodeharness.FactoryFaultTTL.Seconds()) ||
		c.ObservationWindowSeconds != int(episodeharness.ObservationWindow.Seconds()) ||
		factory.ControlledFaultMinPreInjection != episodeharness.FactoryFaultMinPreInjection {
		t.Fatal("timing contract disagrees with the harness")
	}
	// Each family's actuator is the real registered actuator, its provider
	// kind and every ladder rung inside the actuator's declared bounds.
	defs := map[string]actuator.Definition{}
	for _, r := range actuator.Registrations() {
		defs[r.Definition.ID] = r.Definition
	}
	for _, f := range a.FaultFamilies {
		def, ok := defs[f.ActuatorID]
		if !ok || string(def.Requirements.Provider) != f.ProviderKind || string(def.Requirements.Operation) != f.Operation || def.AffectedSignal != f.EffectReceipt.AffectedSignal {
			t.Fatalf("family %s is not actuator %s's binding: %+v", f.Family, f.ActuatorID, def)
		}
		for _, rung := range f.Ladder {
			if len(rung) != len(def.Requirements.Params) {
				t.Fatalf("%s rung %v param set", f.Family, rung)
			}
			for k, b := range def.Requirements.Params {
				if v, ok := rung[k]; !ok || v < b.Min || v > b.Max {
					t.Fatalf("%s rung %v outside actuator bound %s %+v", f.Family, rung, k, b)
				}
			}
		}
	}
}

func TestAuthorityTamperingIsRefused(t *testing.T) {
	s := mustLoad(t)
	read := EmbeddedNovelty
	for name, mut := range map[string]func(m map[string]any){
		"12/12 allocation": func(m map[string]any) { ep(m)["healthy_slots"] = 12.0; ep(m)["controlled_fault_slots"] = 12.0 },
		"two worlds":       func(m map[string]any) { m["execution"].(map[string]any)["max_concurrent_worlds"] = 2.0 },
		"automatic retry":  func(m map[string]any) { m["execution"].(map[string]any)["automatic_retry"] = true },
		"bounded":          func(m map[string]any) { m["execution"].(map[string]any)["bounded_by_generation_count"] = true },
		"latency at timeout": func(m map[string]any) {
			fam(m, 0)["ladder"] = []any{map[string]any{"latency_ms": 900.0}, map[string]any{"latency_ms": 1500.0}}
		},
		"non-monotone ladder": func(m map[string]any) {
			fam(m, 1)["ladder"] = []any{map[string]any{"error_ppm": 200000.0}, map[string]any{"error_ppm": 100000.0}}
		},
		"queue backlog admitted": func(m map[string]any) { fam(m, 3)["family"] = "QUEUE_BACKLOG" },
		"dq contract v3":         func(m map[string]any) { m["contracts"].(map[string]any)["dataset_quality_contract"] = "v3" },
		"disk floors moved": func(m map[string]any) {
			m["controller"].(map[string]any)["disk"].(map[string]any)["hard_stop_free_gib"] = 5.0
		},
		"observer may delete": func(m map[string]any) {
			m["controller"].(map[string]any)["disk"].(map[string]any)["observer_may_delete"] = true
		},
		"high in medium":          func(m map[string]any) { cells(m)[7].(map[string]any)["load_profile"] = "HEALTHY_HIGH" },
		"fault profile LOW":       func(m map[string]any) { ep(m)["controlled_fault_load_profile"] = "HEALTHY_LOW" },
		"seed domain overlaps B2": func(m map[string]any) { m["seed_domain"].(map[string]any)["start"] = 8500000.0 },
		"unknown field":           func(m map[string]any) { m["last_generation"] = 40.0 },
		"novelty corpus repinned": func(m map[string]any) {
			m["novelty"].(map[string]any)["corpus_worlds_sha256"] = strings.Repeat("a", 64)
		},
		"window 600s":            func(m map[string]any) { m["contracts"].(map[string]any)["observation_window_seconds"] = 600.0 },
		"remediation under test": func(m map[string]any) { m["contracts"].(map[string]any)["brain_remediation_under_test"] = "YES" },
		"db hold not the window": func(m map[string]any) {
			fam(m, 2)["ladder"] = []any{map[string]any{"hold_ms": 60000.0, "lock_rows": 1.0}, map[string]any{"hold_ms": 60000.0, "lock_rows": 2.0}}
		},
		"refuses itself": func(m map[string]any) {
			m["historical_authority_refusals"].(map[string]any)["campaign_ids"] = []any{CampaignID}
		},
		"default slot policy skip": func(m map[string]any) {
			m["controller"].(map[string]any)["controlled_fault_slot_policy_default"] = "SKIP_RECORDED"
		},
	} {
		var m map[string]any
		if err := json.Unmarshal(s.Raw, &m); err != nil {
			t.Fatal(err)
		}
		mut(m)
		raw, _ := json.Marshal(m)
		if _, err := Decode(raw, read); !errors.Is(err, ErrInvalidAuthority) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
}

func ep(m map[string]any) map[string]any { return m["epoch"].(map[string]any) }
func cells(m map[string]any) []any       { return ep(m)["healthy_cells"].([]any) }
func fam(m map[string]any, i int) map[string]any {
	return m["fault_families"].([]any)[i].(map[string]any)
}

func TestEpochTemplateIsTheSealedAllocation(t *testing.T) {
	a := mustLoad(t).Authority
	healthy, fault := 0, 0
	profiles, regimes, families := map[string]int{}, map[string]int{}, map[string]int{}
	famRegime := map[string]int{}
	for e := int64(1); e <= 12; e++ {
		tpl, err := a.Template(e)
		if err != nil {
			t.Fatal(err)
		}
		h, f := 0, 0
		for i, s := range tpl {
			if s.Sequence != (e-1)*24+int64(i)+1 || s.SlotIndex != i {
				t.Fatalf("E%d slot %d sequence %d", e, i, s.Sequence)
			}
			if IsFaultSlot(i) != (s.EpisodeMode == factory.EpisodeModeControlledFault) {
				t.Fatal("interleave")
			}
			switch s.EpisodeMode {
			case factory.EpisodeModeHealthy:
				h++
				if s.LoadProfile == "HEALTHY_HIGH" && s.Regime == "medium_mixed" {
					t.Fatal("HIGH in medium_mixed")
				}
				if e <= 8 {
					profiles[s.LoadProfile]++
					regimes[s.Regime]++
				}
			case factory.EpisodeModeControlledFault:
				f++
				if !healthyProfiles[s.LoadProfile] || (s.LoadProfile == "HEALTHY_HIGH" && !highRegimes[s.Regime]) || s.FaultFamily == "" {
					t.Fatalf("fault slot %+v", s)
				}
				families[s.FaultFamily]++
				famRegime[s.FaultFamily+"/"+s.Regime]++
			}
		}
		if h != 14 || f != 10 {
			t.Fatalf("E%d %d/%d", e, h, f)
		}
		healthy += h
		fault += f
		if e == 8 && (36+healthy != 148 || fault != 80) {
			t.Fatalf("after 8 epochs healthy %d fault %d, decided 148/80", 36+healthy, fault)
		}
		if e == 2 {
			for fam, n := range families {
				if n != 5 {
					t.Fatalf("after 2 epochs %s has %d fault slots, want 5", fam, n)
				}
			}
		}
	}
	// The sealed weighted strata still exercise every family in every regime.
	if len(famRegime) != 12 {
		t.Fatalf("family x regime coverage %v", famRegime)
	}
	for k, n := range famRegime {
		if n == 0 {
			t.Fatalf("%s %d", k, n)
		}
	}
	if profiles["HEALTHY_LOW"] != 40 || profiles["HEALTHY_NORMAL"] != 40 || profiles["HEALTHY_HIGH"] != 32 {
		t.Fatalf("8-epoch healthy profiles %v", profiles)
	}
	if IsFaultSlot(0) || !IsFaultSlot(2) {
		t.Fatal("interleave positions")
	}
}

func TestEpochDerivationReplaysByteForByte(t *testing.T) {
	s := mustLoad(t)
	p := sealedParams(t, s, testRuntime, 1)
	e1, raw1, sha1 := derive(t, s, p, 1, nil, &fakeJudge{})
	_, raw1b, sha1b := derive(t, s, p, 1, nil, &fakeJudge{})
	if !bytes.Equal(raw1, raw1b) || sha1 != sha1b {
		t.Fatal("E1 replay differs")
	}
	e2, raw2, sha2 := derive(t, s, p, 2, &e1, &fakeJudge{})
	// Same authority + epoch index + prior schedule hash => identical next
	// schedule, re-derived from the decoded prior bytes alone.
	dec, err := DecodeSchedule(raw1, sha1)
	if err != nil {
		t.Fatal(err)
	}
	_, raw2b, sha2b := derive(t, s, p, 2, &dec, &fakeJudge{})
	if !bytes.Equal(raw2, raw2b) || sha2 != sha2b {
		t.Fatal("E2 replay differs")
	}
	if e2.PriorScheduleSHA256 != sha1 || e2.Status != StatusSealed || e2.SealedParametersSHA256 != p.SHA256 {
		t.Fatalf("chain %s %s", e2.PriorScheduleSHA256, e2.Status)
	}
	if len(e2.ProductionCorpus) != len(e1.CorpusAdded)+len(e2.CorpusAdded) {
		t.Fatal("cumulative corpus")
	}
	// No seed is selected twice across epochs.
	seen := map[int64]bool{}
	for _, sc := range []Schedule{e1, e2} {
		for _, sl := range sc.Slots {
			if sl.Empty {
				continue
			}
			if seen[sl.Seed] {
				t.Fatalf("seed %d selected twice", sl.Seed)
			}
			seen[sl.Seed] = true
		}
	}
	if _, err := DecodeSchedule(raw2, sha2); err != nil {
		t.Fatal(err)
	}
}

func TestEpochChainRefusals(t *testing.T) {
	s := mustLoad(t)
	p := sealedParams(t, s, testRuntime, 1)
	e1, _, sha1 := derive(t, s, p, 1, nil, &fakeJudge{})
	for name, in := range map[string]DeriveInput{
		"epoch 1 with prior":    {Sealed: s, Runtime: testRuntime, Params: p, Epoch: 1, Prior: &e1, PriorSHA256: sha1, Judge: &fakeJudge{}},
		"epoch 2 without prior": {Sealed: s, Runtime: testRuntime, Params: p, Epoch: 2, Judge: &fakeJudge{}},
		"wrong prior hash":      {Sealed: s, Runtime: testRuntime, Params: p, Epoch: 2, Prior: &e1, PriorSHA256: strings.Repeat("1", 64), Judge: &fakeJudge{}},
		"skipped epoch":         {Sealed: s, Runtime: testRuntime, Params: p, Epoch: 3, Prior: &e1, PriorSHA256: sha1, Judge: &fakeJudge{}},
		"params changed":        {Sealed: s, Runtime: testRuntime, Params: sealedParams(t, s, testRuntime, 0), Epoch: 2, Prior: &e1, PriorSHA256: sha1, Judge: &fakeJudge{}},
		"preview after sealed":  {Sealed: s, Runtime: testRuntime, Epoch: 2, Prior: &e1, PriorSHA256: sha1, Judge: &fakeJudge{}},
	} {
		if _, err := Derive(in); !errors.Is(err, ErrInvalidSelection) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
	other := testRuntime
	other.GeneratorSHA = strings.Repeat("b", 40)
	if _, err := Derive(DeriveInput{Sealed: s, Runtime: other, Params: p, Epoch: 1, Judge: &fakeJudge{}}); !errors.Is(err, ErrInvalidSelection) {
		t.Errorf("params calibrated on another build accepted: %v", err)
	}
}

func TestSealedParametersAreLadderRungsOnly(t *testing.T) {
	s := mustLoad(t)
	good := sealedParams(t, s, testRuntime, 2)
	for name, mut := range map[string]func(p *SealedParameters){
		"tuned value":     func(p *SealedParameters) { p.Families[1].Params = map[string]int64{"latency_ms": 250} },
		"wrong index":     func(p *SealedParameters) { p.Families[1].LadderIndex = 0 },
		"deferred family": func(p *SealedParameters) { p.Families[0].Family = "BAD_DEPLOY" },
		"other authority": func(p *SealedParameters) { p.AuthoritySHA256 = strings.Repeat("0", 64) },
		"unsorted":        func(p *SealedParameters) { p.Families[0], p.Families[1] = p.Families[1], p.Families[0] },
		"no human":        func(p *SealedParameters) { p.SealedBy = "" },
	} {
		p := good.Params
		p.Families = append([]SealedFamily(nil), good.Params.Families...)
		mut(&p)
		raw, _ := json.Marshal(p)
		if _, err := DecodeSealedParameters(raw, s); !errors.Is(err, ErrInvalidSelection) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
}

// Candidate identity is independent of evaluator truth: the same (P,
// regime, seed, profile) has the same identities whatever its mode, and no
// identity names a mode, family or target.
func TestCandidateIdentityCarriesNoEvaluatorTruth(t *testing.T) {
	s := mustLoad(t)
	sc, _, _ := derive(t, s, sealedParams(t, s, testRuntime, 1), 1, nil, &fakeJudge{})
	for _, sl := range sc.Slots {
		if sl.Empty {
			continue
		}
		cid, eid, key := CandidateKeys(s.Authority, testRuntime, sl.Sequence, sl.Regime, sl.Seed, sl.LoadProfile)
		if cid != sl.CandidateID || eid != sl.EpisodeID || key != sl.DrawKey {
			t.Fatal("identity is not a function of (P, regime, seed, profile)")
		}
		for _, tok := range []string{"CONTROLLED", "FAULT", "HEALTHY_", "LATENCY", "ERROR", "LOCK", "REDIS", "svc-", "target"} {
			if strings.Contains(eid, tok) || strings.Contains(strings.TrimSuffix(cid, "-"+sl.LoadProfile), tok) {
				t.Fatalf("identity %s / %s names %s", cid, eid, tok)
			}
		}
		if sl.Fault != nil && strings.Contains(sl.Fault.ProviderRef, strings.ToLower(sl.Fault.Family)) {
			t.Fatal("provider ref names the family")
		}
	}
}

func TestFaultSlotsCarryEligibleTargetsAtSealedParameters(t *testing.T) {
	s := mustLoad(t)
	p := sealedParams(t, s, testRuntime, 4) // the most severe rungs
	sc, _, _ := derive(t, s, p, 1, nil, &fakeJudge{})
	faults := 0
	for _, sl := range sc.Slots {
		if sl.EpisodeMode != factory.EpisodeModeControlledFault || sl.Empty {
			continue
		}
		faults++
		f := sl.Fault
		sealed, _ := p.For(f.Family)
		if f == nil || !f.ParametersSealed || !sameParams(f.Params, sealed.Params) || f.TargetExpectedRPS < 1 || f.ProviderRef != ProviderRefFor(sl.Sequence) {
			t.Fatalf("fault slot %+v", f)
		}
		if err := provider.ValidateRef(provider.Ref(f.ProviderRef)); err != nil {
			t.Fatal(err)
		}
		if !sl.Runnable() {
			t.Fatal("sealed fault slot not runnable")
		}
	}
	if faults == 0 {
		t.Fatal("no fault slot selected")
	}
	// The latency rule: a target whose worst call plus the rung reaches the
	// caller timeout is never eligible.
	lat, _ := s.Authority.Family("LATENCY_DEGRADATION")
	facts := []TargetFact{
		{Family: "LATENCY_DEGRADATION", Service: "svc-001", ExpectedRPS: 3, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 400},
		{Family: "LATENCY_DEGRADATION", Service: "svc-002", ExpectedRPS: 3, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 300},
		{Family: "LATENCY_DEGRADATION", Service: "svc-003", ExpectedRPS: 0.9, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 10},
		{Family: "LATENCY_DEGRADATION", Service: "svc-004", ExpectedRPS: 3, MinCallerTimeoutMs: 0},
	}
	got := eligibleTargets(lat, map[string]int64{"latency_ms": 600}, facts)
	if len(got) != 1 || got[0].Service != "svc-002" {
		t.Fatalf("latency eligibility %+v", got)
	}
}

func TestPreviewScheduleIsNeverRunnable(t *testing.T) {
	s := mustLoad(t)
	sc, _, _ := derive(t, s, nil, 1, nil, &fakeJudge{})
	if sc.Status != StatusPreview {
		t.Fatal(sc.Status)
	}
	for _, sl := range sc.Slots {
		if sl.EpisodeMode == factory.EpisodeModeControlledFault && sl.Runnable() {
			t.Fatal("a preview fault slot is runnable")
		}
	}
}

func TestEmptySlotsAndNoveltyGate(t *testing.T) {
	s := mustLoad(t)
	p := sealedParams(t, s, testRuntime, 1)
	sc, _, _ := derive(t, s, p, 1, nil, &fakeJudge{ineligAll: true})
	for _, sl := range sc.Slots {
		if !sl.Empty || sl.Runnable() || sl.EvaluatedCount != 16 {
			t.Fatalf("slot %s not empty", sl.ProductionID)
		}
	}
	sc, _, _ = derive(t, s, p, 1, nil, &fakeJudge{noTargets: true})
	for _, sl := range sc.Slots {
		if sl.EpisodeMode == factory.EpisodeModeControlledFault && !sl.Empty {
			t.Fatal("fault slot without targets selected")
		}
		if sl.EpisodeMode == factory.EpisodeModeHealthy && sl.Empty {
			t.Fatal("healthy slot empty")
		}
	}
	// A world duplicating a G1-G36 corpus world is never selected.
	var g1 CorpusMember
	for _, m := range s.Base {
		if m.Source == SourceCorpus {
			g1 = m
		}
	}
	first, _, _ := derive(t, s, p, 1, nil, &fakeJudge{})
	dup := map[int64]factory.TopologyFingerprint{first.Slots[0].Seed: g1.Fingerprint}
	again, _, _ := derive(t, s, p, 1, nil, &fakeJudge{dupOf: dup})
	if again.Slots[0].Seed == first.Slots[0].Seed {
		t.Fatal("a G1-G36 duplicate was selected")
	}
	found := false
	for _, r := range again.Slots[0].RejectedBeforeSelected {
		found = found || (r.Seed == first.Slots[0].Seed && strings.HasPrefix(r.Verdict, "NOVELTY_"))
	}
	if !found {
		t.Fatalf("duplicate not recorded as rejected: %+v", again.Slots[0].RejectedBeforeSelected)
	}
}

// The selection package can read no outcome: it imports no file system,
// ledger, dataset, archive, evaluator or controller package.
func TestProductionPackageImportsNoOutcomeSource(t *testing.T) {
	forbidden := []string{"os", "io/fs", "io/ioutil", "net/http",
		"github.com/psekashyap/odys/arena/internal/dataset",
		"github.com/psekashyap/odys/arena/internal/episodestore",
		"github.com/psekashyap/odys/arena/internal/evaluator",
		"github.com/psekashyap/odys/arena/internal/factory/experimenttruth",
	}
	files, _ := filepath.Glob("*.go")
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		n++
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range af.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			for _, bad := range forbidden {
				if p == bad {
					t.Errorf("%s imports %s", f, p)
				}
			}
		}
	}
	if n < 6 {
		t.Fatalf("only %d source files checked", n)
	}
}

func TestSlotPlanIsAcceptedByTheLiveTargetsLoader(t *testing.T) {
	s := mustLoad(t)
	p := sealedParams(t, s, testRuntime, 1)
	sc, raw, sha := derive(t, s, p, 1, nil, &fakeJudge{})
	l := Layout{Root: "/home/x/arena-day7-state/factory-v4-production-v1"}
	checked := map[factory.EpisodeMode]bool{}
	for _, sl := range sc.Slots {
		if !sl.Runnable() {
			continue
		}
		plan, err := BuildSlotPlan(s, sc, sha, l, sl.Sequence, factory.QualificationNone, factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty})
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := live.LoadConfig(bytes.NewReader(plan.Files[0].Raw))
		if err != nil {
			t.Fatalf("%s targets refused by the live loader: %v", sl.ProductionID, err)
		}
		if sl.Fault != nil {
			target, params, err := cfg.EpisodeBinding(sl.Fault.ActuatorID)
			if err != nil || target.Service != sl.Fault.TargetService || string(target.ProviderRef) != sl.Fault.ProviderRef || !sameParams(params, sl.Fault.Params) {
				t.Fatalf("binding %+v %v: %v", target, params, err)
			}
			if plan.ScenarioID != "E2" || len(plan.FaultIDs) != 1 {
				t.Fatal("fault plan scenario")
			}
		} else if plan.ScenarioID != "E1" || len(cfg.Episode.Faults) != 0 {
			t.Fatal("healthy plan scenario")
		}
		ctx, err := factory.LoadCampaignContextBytes(plan.Files[1].Raw, filepath.Join(plan.RunDir, "archive"))
		if err != nil {
			t.Fatal(err)
		}
		claim := claimFor(ctx, raw, sl, plan, cfg)
		if _, _, err := VerifyEpisode(s, claim, &fakeJudge{}); err != nil {
			t.Fatalf("%s: %v", sl.ProductionID, err)
		}
		checked[sl.EpisodeMode] = true
	}
	if !checked[factory.EpisodeModeHealthy] || !checked[factory.EpisodeModeControlledFault] {
		t.Fatalf("modes checked %v", checked)
	}
}

func claimFor(ctx factory.CampaignContext, raw []byte, sl Slot, plan SlotPlan, cfg live.Config) EpisodeClaim {
	c := EpisodeClaim{Context: ctx, ScheduleRaw: raw, EpisodeID: plan.EpisodeID, RunSeed: plan.Seed,
		World: cfg.Episode.World.LoadProfileSpec(plan.EpisodeID), BuildRevision: testRuntime.GeneratorSHA,
		ScenarioID: plan.ScenarioID, FaultIDs: plan.FaultIDs}
	if sl.Fault != nil {
		t, params, _ := cfg.EpisodeBinding(sl.Fault.ActuatorID)
		c.FaultService, c.FaultSlot, c.FaultRef, c.FaultKind, c.FaultParams = t.Service, t.Slot, string(t.ProviderRef), string(t.ProviderKind), params
	}

	return c
}

func TestVerifyEpisodeRefusesEveryDeviation(t *testing.T) {
	s := mustLoad(t)
	p := sealedParams(t, s, testRuntime, 1)
	sc, raw, sha := derive(t, s, p, 1, nil, &fakeJudge{})
	var sl Slot
	for _, x := range sc.Slots {
		if x.EpisodeMode == factory.EpisodeModeControlledFault && x.Runnable() {
			sl = x

			break
		}
	}
	l := Layout{Root: "/home/x/prod"}
	plan, err := BuildSlotPlan(s, sc, sha, l, sl.Sequence, factory.QualificationNone, factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := live.LoadConfig(bytes.NewReader(plan.Files[0].Raw))
	ctx := plan.Context
	base := claimFor(ctx, raw, sl, plan, cfg)
	if _, _, err := VerifyEpisode(s, base, &fakeJudge{}); err != nil {
		t.Fatal(err)
	}
	prev, _, psha := derive(t, s, nil, 1, nil, &fakeJudge{})
	prevRaw, _, _ := prev.Encode()
	for name, c := range map[string]struct {
		mut    func(c *EpisodeClaim)
		reason string
	}{
		"dirty build":       {func(c *EpisodeClaim) { c.BuildModified = true }, RefuseBuildNotClean},
		"other build":       {func(c *EpisodeClaim) { c.BuildRevision = strings.Repeat("c", 40) }, RefuseBuildNotClean},
		"tampered schedule": {func(c *EpisodeClaim) { c.ScheduleRaw = append([]byte(nil), c.ScheduleRaw...); c.ScheduleRaw[10] ^= 1 }, RefuseScheduleInvalid},
		"preview schedule": {func(c *EpisodeClaim) {
			c.ScheduleRaw = prevRaw
			sel := *c.Context.ProductionSelection
			sel.ScheduleSHA256 = psha
			c.Context.ProductionSelection = &sel
		}, RefuseScheduleNotSealed},
		"other episode":        {func(c *EpisodeClaim) { c.EpisodeID = "ep-00000000000000000000" }, RefuseEpisodeMismatch},
		"other seed":           {func(c *EpisodeClaim) { c.RunSeed++ }, RefuseEpisodeMismatch},
		"other world":          {func(c *EpisodeClaim) { c.World.ClusterPods++ }, RefuseWorldMismatch},
		"mode flipped":         {func(c *EpisodeClaim) { c.Context.EpisodeMode = factory.EpisodeModeHealthy }, RefuseModeMismatch},
		"run as healthy":       {func(c *EpisodeClaim) { c.ScenarioID = "E1"; c.FaultIDs = nil }, RefuseFaultPlanMismatch},
		"other actuator":       {func(c *EpisodeClaim) { c.FaultIDs = []string{"F-POD-CRASH"} }, RefuseFaultPlanMismatch},
		"tuned params":         {func(c *EpisodeClaim) { c.FaultParams = map[string]int64{"latency_ms": 999} }, RefuseFaultPlanMismatch},
		"other target":         {func(c *EpisodeClaim) { c.FaultService = "svc-999" }, RefuseFaultPlanMismatch},
		"other campaign":       {func(c *EpisodeClaim) { c.Context.CampaignOrigin = "D7F4_BOUNDED_16VCPU_CAMPAIGN_V1" }, RefuseContextMismatch},
		"world not reproduced": {func(c *EpisodeClaim) {}, RefuseWorldNotReproduced},
	} {
		claim := base
		cf := *base.Context.ControlledFault
		claim.Context.ControlledFault = &cf
		c.mut(&claim)
		judge := Judge(&fakeJudge{})
		if name == "world not reproduced" {
			judge = &fakeJudge{ineligAll: true}
		}
		_, _, err := VerifyEpisode(s, claim, judge)
		var r *Refusal
		if !errors.As(err, &r) || r.Reason != c.reason {
			t.Errorf("%s: %v (want %s)", name, err, c.reason)
		}
	}
}

func TestMain(m *testing.M) {
	os.Exit(m.Run())
}

// TestEmbeddedFilesAreExactlyTheNamedOnes: the two authorities and every
// novelty file are embedded under the names the package uses, every recorded
// novelty name resolves, and no embedded file is unreachable.
func TestEmbeddedFilesAreExactlyTheNamedOnes(t *testing.T) {
	configs, _ := sealedFS.ReadDir("configs")
	got := []string{}
	for _, e := range configs {
		got = append(got, "configs/"+e.Name())
	}
	if want := []string{ConfigFile, PilotConfigFile}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("embedded configs %v, want %v", got, want)
	}
	novelty, _ := sealedFS.ReadDir("novelty")
	named := map[string]bool{}
	for recorded, file := range noveltyFiles {
		if _, err := EmbeddedNovelty(recorded); err != nil {
			t.Error(err)
		}
		named[file] = true
	}
	for _, e := range novelty {
		if !named[e.Name()] {
			t.Errorf("novelty/%s is embedded but no recorded name maps to it", e.Name())
		}
	}
	if len(novelty) != len(noveltyFiles) {
		t.Errorf("%d novelty files embedded, %d named", len(novelty), len(noveltyFiles))
	}
	if _, err := EmbeddedNovelty("historical-worlds.json"); err == nil {
		t.Error("an embedded file name is not a recorded name: it must not resolve")
	}
}
