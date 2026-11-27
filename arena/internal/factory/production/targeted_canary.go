package production

import (
	"fmt"
	"path/filepath"
	"reflect"
	"sort"

	"github.com/psekashyap/odys/arena/internal/factory"
)

const TargetedCanarySchema = "arena.factory.targeted-fault-canary-authority.v1"
const TargetedCanaryCampaignID = "D7A_TARGETED_FOUR_FAMILY_CANARY_V1"
const CanaryTargetRule = "FIRST_RUNNABLE_NORMAL_PER_FAMILY_IN_FOUR_DETERMINISTIC_EPOCHS"

// ArtifactRef pins immutable bytes, never a mutable operational log.
type ArtifactRef struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

func (r ArtifactRef) valid() bool {
	return filepath.IsAbs(r.Path) && filepath.Clean(r.Path) == r.Path && sha256Pattern.MatchString(r.SHA256)
}

type CanaryBuild struct {
	GeneratorSHA           string      `json:"generator_sha"`
	GoVersion              string      `json:"go_version"`
	ArenaGate              ArtifactRef `json:"arena_gate"`
	ArenaCtl               ArtifactRef `json:"arena_ctl"`
	ArenaFactoryProduction ArtifactRef `json:"arena_factory_production"`
	ArenaFactoryCanary     ArtifactRef `json:"arena_factory_canary"`
}

// CanaryTarget is a deliberate qualification selection. RecipeSequence is
// an input to the pure selector, not consumption of a production P slot.
type CanaryTarget struct {
	Sequence       int64  `json:"sequence"`
	RecipeSequence int64  `json:"recipe_sequence"`
	Family         string `json:"fault_family"`
	ReceiptSHA256  string `json:"gate_a_receipt_sha256"`
}

type TargetedCanaryAuthority struct {
	Schema                    string                    `json:"schema"`
	CampaignID                string                    `json:"campaign_id"`
	ProductionAuthoritySHA256 string                    `json:"production_authority_sha256"`
	SelectionMode             factory.SelectionMode     `json:"provenance_source"`
	QualificationMode         factory.QualificationMode `json:"execution_mode"`
	TargetRule                string                    `json:"target_rule"`
	Runtime                   Runtime                   `json:"runtime"`
	SourceAuthority           ArtifactRef               `json:"source_authority"`
	SourceManifest            ArtifactRef               `json:"source_manifest"`
	Build                     CanaryBuild               `json:"build"`
	SealedParameters          ArtifactRef               `json:"sealed_parameters"`
	Receipts                  map[string]ArtifactRef    `json:"gate_a_receipts"`
	// Gate A hashes the compact receipt inside its attempt envelope. The
	// episode registry loads the separately issued canonical receipt file.
	// Pin both raw-byte identities; neither representation replaces the other.
	QualificationReceipts map[string]ArtifactRef `json:"canonical_qualification_receipts"`
	Recipes               []ArtifactRef          `json:"deterministic_recipe_schedules"`
	Targets               []CanaryTarget         `json:"targets"`
}

// SelectCanaryTargets is outcome-independent. It accepts only four sealed,
// consecutive deterministic recipe schedules and picks the first runnable
// NORMAL recipe for each family. No live outcome is an input.
func SelectCanaryTargets(s Sealed, params SealedParametersFile, schedules []Schedule) ([]CanaryTarget, error) {
	if len(schedules) != 4 {
		return nil, fmt.Errorf("canary: exactly four recipe epochs required")
	}
	picked := map[string]Slot{}
	prior := Genesis
	var runtime Runtime
	for i, sc := range schedules {
		if i == 0 {
			runtime = sc.Runtime
		}
		if sc.Epoch != int64(i+1) || sc.Status != StatusSealed || sc.AuthoritySHA256 != s.SHA256 || sc.SealedParametersSHA256 != params.SHA256 || sc.Runtime != runtime || sc.PriorScheduleSHA256 != prior {
			return nil, fmt.Errorf("canary: recipe epoch %d binding mismatch", i+1)
		}
		_, h, err := sc.Encode()
		if err != nil {
			return nil, err
		}
		prior = h
		for _, sl := range sc.Slots {
			if sl.EpisodeMode == factory.EpisodeModeControlledFault && sl.LoadProfile == "HEALTHY_NORMAL" && sl.Runnable() {
				if _, exists := picked[sl.FaultFamily]; !exists {
					picked[sl.FaultFamily] = sl
				}
			}
		}
	}
	if len(picked) != 4 || len(params.Params.Families) != 4 {
		return nil, fmt.Errorf("canary: four qualified NORMAL families required")
	}
	var slots []Slot
	for _, family := range params.Params.Families {
		sl, ok := picked[family.Family]
		if !ok {
			return nil, fmt.Errorf("canary: family %s missing", family.Family)
		}
		slots = append(slots, sl)
	}
	sort.Slice(slots, func(i, j int) bool { return slots[i].Sequence < slots[j].Sequence })
	var targets []CanaryTarget
	for i, sl := range slots {
		p, _ := params.For(sl.FaultFamily)
		if sl.Fault.TargetExpectedRPS < 1 || !sameParams(sl.Fault.Params, p.Params) || sl.Fault.ActuatorID != p.ActuatorID || sl.Fault.LadderIndex != p.LadderIndex {
			return nil, fmt.Errorf("canary: recipe %d has invalid target/parameter binding", sl.Sequence)
		}
		targets = append(targets, CanaryTarget{Sequence: int64(i + 1), RecipeSequence: sl.Sequence, Family: sl.FaultFamily, ReceiptSHA256: p.ReceiptSHA256})
	}
	return targets, nil
}

func (a TargetedCanaryAuthority) Encode() ([]byte, string, error) {
	raw, err := encodeIndented(a)
	return raw, sha256Hex(raw), err
}

func DecodeTargetedCanaryAuthority(raw []byte, want string) (TargetedCanaryAuthority, error) {
	if sha256Hex(raw) != want {
		return TargetedCanaryAuthority{}, fmt.Errorf("canary: authority hash mismatch")
	}
	var a TargetedCanaryAuthority
	if err := strictDecode(raw, &a); err != nil {
		return a, err
	}
	return a, nil
}

// Validate retains distinct origin and executing build identities. Receipt
// validity for the executing binary is an additional mandatory admission
// check; this authority cannot override qualification.Store.Load.
func (a TargetedCanaryAuthority) Validate(s Sealed, params SealedParametersFile, schedules []Schedule) error {
	if a.Schema != TargetedCanarySchema || a.CampaignID != TargetedCanaryCampaignID || a.ProductionAuthoritySHA256 != s.SHA256 || a.SelectionMode != factory.SelectionQualificationTarget || a.QualificationMode != factory.QualificationCanary || a.TargetRule != CanaryTargetRule {
		return fmt.Errorf("canary: authority contract mismatch")
	}
	if err := params.Params.Validate(s); err != nil {
		return err
	}
	if params.Params.GeneratorSHA != a.Runtime.GeneratorSHA || params.Params.ArenaGateSHA256 != a.Build.ArenaGate.SHA256 {
		return fmt.Errorf("CANARY_QUALIFICATION_BUILD_MISMATCH: sealed qualification build %s/%s, executing build %s/%s; canary authority cannot supersede receipt binding", params.Params.GeneratorSHA, params.Params.ArenaGateSHA256, a.Runtime.GeneratorSHA, a.Build.ArenaGate.SHA256)
	}
	if !a.SourceAuthority.valid() || !a.SourceManifest.valid() || !a.SealedParameters.valid() || a.SealedParameters.SHA256 != params.SHA256 || !a.Build.ArenaGate.valid() || !a.Build.ArenaCtl.valid() || !a.Build.ArenaFactoryProduction.valid() || !a.Build.ArenaFactoryCanary.valid() || !gitSHAPattern.MatchString(a.Build.GeneratorSHA) || a.Build.GoVersion == "" || a.Build.GeneratorSHA != a.Runtime.GeneratorSHA {
		return fmt.Errorf("canary: source/build/parameter authority incomplete")
	}
	if err := a.Runtime.Validate(); err != nil {
		return err
	}
	if len(a.Recipes) != 4 || len(a.Receipts) != 4 || len(a.QualificationReceipts) != 4 {
		return fmt.Errorf("canary: four recipes and receipts required")
	}
	for i, sc := range schedules {
		if i >= len(a.Recipes) || sc.Runtime != a.Runtime || !a.Recipes[i].valid() {
			return fmt.Errorf("canary: runtime/recipe mismatch")
		}
		_, h, err := sc.Encode()
		if err != nil {
			return err
		}
		if a.Recipes[i].SHA256 != h {
			return fmt.Errorf("canary: recipe hash mismatch")
		}
	}
	for _, p := range params.Params.Families {
		r, ok := a.Receipts[p.ActuatorID]
		if !ok || !r.valid() || r.SHA256 != p.ReceiptSHA256 {
			return fmt.Errorf("canary: receipt mismatch for %s", p.Family)
		}
		canonical, ok := a.QualificationReceipts[p.ActuatorID]
		if !ok || !canonical.valid() || filepath.Base(canonical.Path) != p.ActuatorID+".json" {
			return fmt.Errorf("canary: canonical qualification artifact missing for %s", p.Family)
		}
	}
	want, err := SelectCanaryTargets(s, params, schedules)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(a.Targets, want) {
		return fmt.Errorf("canary: target selections do not reproduce")
	}
	return nil
}

// BuildTargetedCanaryPlan uses the ordinary deterministic schedule as a
// recipe, then constructs a separate authority-bound qualification context
// and C directory. It never claims or consumes a production sequence.
func BuildTargetedCanaryPlan(s Sealed, a TargetedCanaryAuthority, authority ArtifactRef, params SealedParametersFile, schedules []Schedule, root string, sequence int64, reference factory.ReferenceSetSelection) (SlotPlan, error) {
	if err := a.Validate(s, params, schedules); err != nil {
		return SlotPlan{}, err
	}
	_, h, err := a.Encode()
	if err != nil {
		return SlotPlan{}, err
	}
	if !authority.valid() || h != authority.SHA256 {
		return SlotPlan{}, fmt.Errorf("canary: unpinned authority")
	}
	if sequence < 1 || sequence > int64(len(a.Targets)) {
		return SlotPlan{}, fmt.Errorf("canary: target index invalid")
	}
	t := a.Targets[sequence-1]
	epoch, _ := EpochOf(t.RecipeSequence)
	sc := schedules[epoch-1]
	plan, err := BuildSlotPlan(s, sc, a.Recipes[epoch-1].SHA256, Layout{Root: root}, t.RecipeSequence, factory.QualificationNone, reference)
	if err != nil {
		return plan, err
	}
	id := fmt.Sprintf("C%06d", sequence)
	ep := filepath.Join(root, "episodes", id)
	priv := filepath.Join(root, "evaluator-private", id)
	plan.Sequence, plan.ProductionID = sequence, id
	plan.ReceiptDir = filepath.Join(root, "qualification-receipts")
	plan.TargetsPath, plan.ContextPath, plan.RunDir = filepath.Join(ep, "plan", "targets.json"), filepath.Join(ep, "plan", "context.json"), filepath.Join(ep, "run")
	ctx := plan.Context
	ctx.Schema, ctx.CampaignOrigin = factory.CampaignContextSchemaTargetedCanary, a.CampaignID
	g := sequence
	ctx.CampaignGeneration = &g
	ctx.SelectionMode, ctx.QualificationMode = factory.SelectionQualificationTarget, factory.QualificationCanary
	ctx.CampaignAuthoritySHA256 = authority.SHA256
	ctx.ProductionSelection = nil
	ctx.CanarySelection = &factory.CanarySelectionRef{AuthorityPath: authority.Path, AuthoritySHA256: authority.SHA256, Sequence: sequence, GateAReceiptSHA256: t.ReceiptSHA256}
	ctx.DQSidecarRoot, ctx.ExperimentTruthRoot = filepath.Join(priv, "dq-sidecars"), filepath.Join(priv, "experiment-truth")
	if err := ctx.Validate(filepath.Join(plan.RunDir, "archive"), filepath.Join(plan.RunDir, "dataset"), filepath.Join(plan.RunDir, "journal")); err != nil {
		return SlotPlan{}, err
	}
	plan.Context, plan.DQSidecarRoot, plan.ExperimentTruthRoot = ctx, ctx.DQSidecarRoot, ctx.ExperimentTruthRoot
	raw, err := encodeIndented(ctx)
	if err != nil {
		return SlotPlan{}, err
	}
	plan.Files = []PlanFile{{Path: plan.TargetsPath, Raw: plan.Files[0].Raw}, {Path: plan.ContextPath, Raw: raw}}
	return plan, nil
}

// VerifyTargetedCanaryEpisode checks the targeted authority and the exact
// selected recipe. The private recipe claim below is never emitted as
// production provenance; all actual evidence retains QUALIFICATION_TARGET/
// CANARY. The existing production verifier reproduces the world, eligibility,
// exact target and fault parameters without relaxing any of its checks.
func VerifyTargetedCanaryEpisode(s Sealed, a TargetedCanaryAuthority, authoritySHA string, params SealedParametersFile, schedules []Schedule, claim EpisodeClaim, judge Judge) (Slot, error) {
	if err := a.Validate(s, params, schedules); err != nil {
		return Slot{}, err
	}
	_, h, err := a.Encode()
	if err != nil {
		return Slot{}, err
	}
	if h != authoritySHA {
		return Slot{}, fmt.Errorf("canary: authority hash mismatch")
	}
	c := claim.Context
	sel := c.CanarySelection
	if c.Schema != factory.CampaignContextSchemaTargetedCanary || sel == nil || c.Validate() != nil || c.Program != s.Authority.Program || c.RuntimeCohortID != s.Authority.Cohort.ID || c.CampaignOrigin != a.CampaignID || c.CampaignAuthoritySHA256 != h || sel.AuthoritySHA256 != h {
		return Slot{}, fmt.Errorf("canary: context/target provenance mismatch")
	}
	if claim.BuildModified || claim.BuildRevision != a.Build.GeneratorSHA || claim.BuildExecutableSHA256 != a.Build.ArenaGate.SHA256 || claim.BuildGoVersion != a.Build.GoVersion {
		return Slot{}, fmt.Errorf("canary: executing source/build authority mismatch")
	}
	t := a.Targets[sel.Sequence-1]
	if sel.GateAReceiptSHA256 != t.ReceiptSHA256 || c.ControlledFault.Family != t.Family {
		return Slot{}, fmt.Errorf("canary: family/receipt mismatch")
	}
	// Hash pins are necessary but insufficient: reproduce all four recipe
	// schedules from the sealed, outcome-independent selector inputs. A
	// different eligible target or a reordered slot is not a qualification
	// selection under this authority.
	if judge == nil {
		judge = WorldJudge{Authority: s.Authority, Runtime: a.Runtime}
	}
	var prior *Schedule
	priorSHA := ""
	for i, want := range schedules {
		replayed, err := Derive(DeriveInput{Sealed: s, Runtime: a.Runtime, Params: &params, Epoch: int64(i + 1), Prior: prior, PriorSHA256: priorSHA, Judge: judge})
		if err != nil {
			return Slot{}, err
		}
		_, h, err := replayed.Encode()
		if err != nil {
			return Slot{}, err
		}
		_, wantSHA, err := want.Encode()
		if err != nil {
			return Slot{}, err
		}
		if h != wantSHA {
			return Slot{}, fmt.Errorf("canary: deterministic recipe %d does not reproduce", i+1)
		}
		prior = &replayed
		priorSHA = h
	}
	epoch, _ := EpochOf(t.RecipeSequence)
	sc := schedules[epoch-1]
	raw, sha, err := sc.Encode()
	if err != nil {
		return Slot{}, err
	}
	recipe := claim
	recipe.Context.Schema = factory.CampaignContextSchemaV2
	recipe.Context.CampaignOrigin = s.Authority.CampaignID
	recipe.Context.CampaignAuthoritySHA256 = s.SHA256
	g := t.RecipeSequence
	recipe.Context.CampaignGeneration = &g
	recipe.Context.SelectionMode, recipe.Context.QualificationMode = factory.SelectionCampaignSampling, factory.QualificationNone
	recipe.Context.CanarySelection = nil
	recipe.Context.ProductionSelection = &factory.ProductionSelectionRef{SchedulePath: a.Recipes[epoch-1].Path, ScheduleSHA256: sha, Sequence: t.RecipeSequence}
	recipe.ScheduleRaw = raw
	sl, _, err := VerifyEpisode(s, recipe, judge)
	if err != nil {
		return Slot{}, err
	}
	sl.Sequence, sl.ProductionID = sel.Sequence, fmt.Sprintf("C%06d", sel.Sequence)
	return sl, nil
}
