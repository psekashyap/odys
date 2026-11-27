package production

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
)

func canaryFixture(t *testing.T) (Sealed, *SealedParametersFile, []Schedule, TargetedCanaryAuthority) {
	t.Helper()
	s := mustLoad(t)
	p := sealedParams(t, s, testRuntime, 0)
	var schedules []Schedule
	var prior *Schedule
	for epoch := int64(1); epoch <= 4; epoch++ {
		sc, _, _ := derive(t, s, p, epoch, prior, &fakeJudge{})
		schedules = append(schedules, sc)
		prior = &schedules[len(schedules)-1]
	}
	ref := func(name string) ArtifactRef { return ArtifactRef{Path: "/immutable/" + name, SHA256: hexOf(name)} }
	a := TargetedCanaryAuthority{Schema: TargetedCanarySchema, CampaignID: TargetedCanaryCampaignID, ProductionAuthoritySHA256: s.SHA256, SelectionMode: factory.SelectionQualificationTarget, QualificationMode: factory.QualificationCanary, TargetRule: CanaryTargetRule, Runtime: testRuntime, SourceAuthority: ref("source-authority"), SourceManifest: ref("manifest"), Build: CanaryBuild{GeneratorSHA: testRuntime.GeneratorSHA, GoVersion: "go1.22.12", ArenaGate: ref("gate"), ArenaCtl: ref("ctl"), ArenaFactoryProduction: ref("production"), ArenaFactoryCanary: ref("canary")}, SealedParameters: ArtifactRef{Path: "/immutable/params.json", SHA256: p.SHA256}, Receipts: map[string]ArtifactRef{}}
	a.QualificationReceipts = map[string]ArtifactRef{}
	for i, sc := range schedules {
		_, h, _ := sc.Encode()
		a.Recipes = append(a.Recipes, ArtifactRef{Path: "/immutable/" + EpochID(int64(i+1)) + ".json", SHA256: h})
	}
	for _, f := range p.Params.Families {
		a.Receipts[f.ActuatorID] = ArtifactRef{Path: "/immutable/receipts/" + f.ActuatorID + ".json", SHA256: f.ReceiptSHA256}
		a.QualificationReceipts[f.ActuatorID] = ArtifactRef{Path: "/immutable/issued/" + f.ActuatorID + ".json", SHA256: hexOf("canonical", f.ActuatorID)}
	}
	var err error
	a.Targets, err = SelectCanaryTargets(s, *p, schedules)
	if err != nil {
		t.Fatal(err)
	}
	return s, p, schedules, a
}

func canaryClaim(t *testing.T, s Sealed, p *SealedParametersFile, sc []Schedule, a TargetedCanaryAuthority) (EpisodeClaim, SlotPlan, string) {
	t.Helper()
	_, h, err := a.Encode()
	if err != nil {
		t.Fatal(err)
	}
	plan, err := BuildTargetedCanaryPlan(s, a, ArtifactRef{Path: "/immutable/canary-authority.json", SHA256: h}, *p, sc, "/bounded-canary", 1, factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty})
	if err != nil {
		t.Fatal(err)
	}
	target := a.Targets[0]
	epoch, _ := EpochOf(target.RecipeSequence)
	slot, _ := sc[epoch-1].SlotFor(target.RecipeSequence)
	f := slot.Fault
	c := EpisodeClaim{Context: plan.Context, EpisodeID: plan.EpisodeID, RunSeed: plan.Seed, World: EpisodeSpec(s.Authority, a.Runtime, slot.Regime, slot.Seed, slot.LoadProfile, slot.EpisodeID), BuildRevision: a.Build.GeneratorSHA, BuildExecutableSHA256: a.Build.ArenaGate.SHA256, BuildGoVersion: a.Build.GoVersion, ScenarioID: plan.ScenarioID, FaultIDs: plan.FaultIDs, FaultService: f.TargetService, FaultSlot: f.TargetSlot, FaultKind: f.ProviderKind, FaultRef: f.ProviderRef, FaultParams: cloneParams(f.Params)}
	return c, plan, h
}

func TestTargetedCanaryPositiveAndDeterministicReplay(t *testing.T) {
	s, p, sc, a := canaryFixture(t)
	for seq := int64(1); seq <= 4; seq++ {
		_, h, _ := a.Encode()
		plan, err := BuildTargetedCanaryPlan(s, a, ArtifactRef{Path: "/immutable/canary-authority.json", SHA256: h}, *p, sc, "/bounded-canary", seq, factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty})
		if err != nil {
			t.Fatal(err)
		}
		if plan.Context.SelectionMode != factory.SelectionQualificationTarget || plan.Context.QualificationMode != factory.QualificationCanary || plan.Context.ProductionSelection != nil || plan.ProductionID != "C"+ProductionID(seq)[1:] {
			t.Fatalf("wrong canary provenance: %+v", plan)
		}
		again, err := BuildTargetedCanaryPlan(s, a, ArtifactRef{Path: "/immutable/canary-authority.json", SHA256: h}, *p, sc, "/bounded-canary", seq, factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty})
		if err != nil || !reflect.DeepEqual(plan, again) {
			t.Fatal("plan replay differs", err)
		}
	}
	c, _, h := canaryClaim(t, s, p, sc, a)
	if _, err := VerifyTargetedCanaryEpisode(s, a, h, *p, sc, c, &fakeJudge{}); err != nil {
		t.Fatal(err)
	}
	epoch, _ := EpochOf(a.Targets[0].RecipeSequence)
	_, sha, _ := sc[epoch-1].Encode()
	prod, err := BuildSlotPlan(s, sc[epoch-1], sha, Layout{Root: "/production"}, a.Targets[0].RecipeSequence, factory.QualificationNone, factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty})
	if err != nil {
		t.Fatal(err)
	}
	if prod.Context.SelectionMode != factory.SelectionCampaignSampling || prod.Context.QualificationMode != factory.QualificationNone || prod.Context.CanarySelection != nil {
		t.Fatal("production semantics changed")
	}
	c.Context = prod.Context
	c.ScheduleRaw, _, _ = sc[epoch-1].Encode()
	if _, _, err := VerifyEpisode(s, c, &fakeJudge{}); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildSlotPlan(s, sc[epoch-1], sha, Layout{Root: "/production"}, a.Targets[0].RecipeSequence, factory.QualificationCanary, factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty}); err == nil {
		t.Fatal("hybrid builder accepted")
	}
}

func TestTargetedCanaryRejectsTamperedClaims(t *testing.T) {
	s, p, sc, a := canaryFixture(t)
	original, _, h := canaryClaim(t, s, p, sc, a)
	cases := map[string]func(*EpisodeClaim){
		"CAMPAIGN_SAMPLING_CANARY": func(c *EpisodeClaim) { c.Context.SelectionMode = factory.SelectionCampaignSampling },
		"wrong_target_provenance":  func(c *EpisodeClaim) { c.Context.SelectionMode = factory.SelectionOperatorPinned },
		"production_slot_relabelled_canary": func(c *EpisodeClaim) {
			c.Context.ProductionSelection = &factory.ProductionSelectionRef{SchedulePath: "/prod/schedule", ScheduleSHA256: h, Sequence: a.Targets[0].RecipeSequence}
		},
		"canary_slot_relabelled_production": func(c *EpisodeClaim) {
			c.Context.Schema = factory.CampaignContextSchemaV2
			c.Context.SelectionMode = factory.SelectionCampaignSampling
			c.Context.QualificationMode = factory.QualificationNone
		},
		"missing_canary_authority":    func(c *EpisodeClaim) { c.Context.CanarySelection = nil },
		"wrong_authority_hash":        func(c *EpisodeClaim) { c.Context.CanarySelection.AuthoritySHA256 = hexOf("wrong") },
		"wrong_sealed_parameter_hash": func(c *EpisodeClaim) { c.Context.ControlledFault.SealedParametersSHA256 = hexOf("wrong") },
		"wrong_receipt":               func(c *EpisodeClaim) { c.Context.CanarySelection.GateAReceiptSHA256 = hexOf("wrong") },
		"wrong_fault_family": func(c *EpisodeClaim) {
			c.Context.ControlledFault.Family = "SERVICE_ERROR"
			if original.Context.ControlledFault.Family == "SERVICE_ERROR" {
				c.Context.ControlledFault.Family = "REDIS_SLOW"
			}
		},
		"wrong_target":           func(c *EpisodeClaim) { c.Context.ControlledFault.TargetService = "svc-999"; c.FaultService = "svc-999" },
		"wrong_runtime_digest":   func(c *EpisodeClaim) { c.World.ArenaImageDigest = "sha256:" + hexOf("wrong") },
		"wrong_source_authority": func(c *EpisodeClaim) { c.BuildRevision = "0000000000000000000000000000000000000000" },
		"wrong_build_authority":  func(c *EpisodeClaim) { c.BuildExecutableSHA256 = hexOf("wrong") },
		"dirty_build":            func(c *EpisodeClaim) { c.BuildModified = true },
	}
	raw, _ := json.Marshal(original)
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			var c EpisodeClaim
			if err := json.Unmarshal(raw, &c); err != nil {
				t.Fatal(err)
			}
			mutate(&c)
			if _, err := VerifyTargetedCanaryEpisode(s, a, h, *p, sc, c, &fakeJudge{}); err == nil {
				t.Fatal("tampered claim admitted")
			}
		})
	}
	// A canary claim cannot enter the independent continuous-production
	// verifier even if its schema or mode is relabelled.
	if _, _, err := VerifyEpisode(s, original, &fakeJudge{}); err == nil {
		t.Fatal("canary admitted as production")
	}
}

func TestTargetedCanaryAuthorityRejectsWrongBindings(t *testing.T) {
	s, p, sc, a := canaryFixture(t)
	raw, _, _ := a.Encode()
	cases := map[string]func(*TargetedCanaryAuthority){
		"hybrid":                     func(a *TargetedCanaryAuthority) { a.SelectionMode = factory.SelectionCampaignSampling },
		"qualification_none":         func(a *TargetedCanaryAuthority) { a.QualificationMode = factory.QualificationNone },
		"unknown_mode":               func(a *TargetedCanaryAuthority) { a.QualificationMode = "UNKNOWN" },
		"missing_source":             func(a *TargetedCanaryAuthority) { a.SourceAuthority = ArtifactRef{} },
		"missing_canonical_receipts": func(a *TargetedCanaryAuthority) { a.QualificationReceipts = nil },
		"wrong_parameter_hash":       func(a *TargetedCanaryAuthority) { a.SealedParameters.SHA256 = hexOf("wrong") },
		"wrong_receipt": func(a *TargetedCanaryAuthority) {
			for id, ref := range a.Receipts {
				ref.SHA256 = hexOf("wrong")
				a.Receipts[id] = ref
				break
			}
		},
		"wrong_family":          func(a *TargetedCanaryAuthority) { a.Targets[0].Family = "UNKNOWN" },
		"wrong_selection":       func(a *TargetedCanaryAuthority) { a.Targets[0].RecipeSequence++ },
		"wrong_runtime":         func(a *TargetedCanaryAuthority) { a.Runtime.ArenaImageDigest = "sha256:" + hexOf("wrong") },
		"wrong_build_revision":  func(a *TargetedCanaryAuthority) { a.Build.GeneratorSHA = "0000000000000000000000000000000000000000" },
		"wrong_gate_executable": func(a *TargetedCanaryAuthority) { a.Build.ArenaGate.SHA256 = hexOf("wrong") },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			var changed TargetedCanaryAuthority
			if err := json.Unmarshal(raw, &changed); err != nil {
				t.Fatal(err)
			}
			mutate(&changed)
			if changed.Validate(s, *p, sc) == nil {
				t.Fatal("tampered authority admitted")
			}
		})
	}
}

func TestCanaryCannotPromoteQualificationAcrossSourceRevisions(t *testing.T) {
	s, p, sc, a := canaryFixture(t)
	newRuntime := a.Runtime
	newRuntime.GeneratorSHA = "0000000000000000000000000000000000000000"
	if _, err := Derive(DeriveInput{Sealed: s, Runtime: newRuntime, Params: p, Epoch: 1, Judge: &fakeJudge{}}); err == nil {
		t.Fatal("production selector accepted a different calibrated revision")
	}
	a.Runtime = newRuntime
	a.Build.GeneratorSHA = newRuntime.GeneratorSHA
	if err := a.Validate(s, *p, sc); err == nil {
		t.Fatal("canary authority promoted old-build qualification")
	}
}
