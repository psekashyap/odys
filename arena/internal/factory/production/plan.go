package production

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/psekashyap/odys/arena/internal/factory"
)

// PlanFile is one write-once plan file (written by the controller).
type PlanFile struct {
	Path string
	Raw  []byte
}

// SlotPlan is one production slot's run inputs, every value taken from the
// sealed schedule; nothing is typed in.
type SlotPlan struct {
	Sequence     int64
	ProductionID string
	EpisodeID    string
	Seed         int64
	EpisodeMode  factory.EpisodeMode
	// ScenarioID / FaultIDs are the arena-gate run arguments (E1, or E2 and
	// its one actuator).
	ScenarioID string
	FaultIDs   []string
	// ReceiptDir is only set by the bounded targeted-canary builder. The
	// controller transports exact original canonical bytes into this store.
	ReceiptDir string `json:"receipt_dir,omitempty"`
	// Paths of the plan. RunDir is the arena-gate run directory;
	// DQSidecarRoot and ExperimentTruthRoot are evaluator-private.
	TargetsPath, ContextPath, RunDir, DQSidecarRoot, ExperimentTruthRoot string
	Context                                                              factory.CampaignContext
	Files                                                                []PlanFile
}

// Layout names a production root's per-sequence directories.
type Layout struct {
	Root string
}

// EpisodeDir is the slot's evaluator-class episode directory.
func (l Layout) EpisodeDir(sequence int64) string {
	return filepath.Join(l.Root, "episodes", ProductionID(sequence))
}

// PrivateDir is the slot's evaluator-private truth directory, disjoint
// from the episode's run (archive, dataset, journal) directory.
func (l Layout) PrivateDir(sequence int64) string {
	return filepath.Join(l.Root, "evaluator-private", ProductionID(sequence))
}

// SchedulePath is the sealed schedule file of an epoch.
func (l Layout) SchedulePath(epoch int64) string {
	return filepath.Join(l.Root, "epochs", EpochID(epoch), "SCHEDULE.json")
}

func encodeIndented(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(v)

	return buf.Bytes(), err
}

// BuildSlotPlan derives one runnable slot's plan. It writes nothing.
func BuildSlotPlan(s Sealed, sched Schedule, schedSHA256 string, l Layout, sequence int64, qualification factory.QualificationMode, reference factory.ReferenceSetSelection) (SlotPlan, error) {
	if qualification != factory.QualificationNone {
		return SlotPlan{}, fmt.Errorf("%w: production plans require CAMPAIGN_SAMPLING/NONE; use a targeted canary authority for CANARY", ErrInvalidSelection)
	}
	a := s.Authority
	slot, ok := sched.SlotFor(sequence)
	if !ok {
		return SlotPlan{}, fmt.Errorf("%w: %s not in %s", ErrInvalidSelection, ProductionID(sequence), sched.EpochID)
	}
	if !slot.Runnable() {
		return SlotPlan{}, fmt.Errorf("%w: %s is not runnable", ErrInvalidSelection, slot.ProductionID)
	}
	return assemblePlan(planView{authority: a, authoritySHA256: s.SHA256}, sched, schedSHA256, l, slot, slot.Fault, sched.SealedParametersSHA256, qualification, reference, nil)
}

// planView is what a plan reads of an authority: its contracts, deployment,
// cohort, program and campaign (D7 Authority, or a D9 pilot's JudgeAuthority)
// and the sealed authority SHA-256.
type planView struct {
	authority       Authority
	authoritySHA256 string
}

// assemblePlan builds the run inputs of a runnable slot. fault is the slot's
// fault binding with its final parameters (nil for HEALTHY) and paramsSHA256
// the digest of the artifact those parameters came from (D7: the sealed
// Gate-A parameter file; D9: the slot's Gate-A receipt envelope). bd is the
// human-approved F-BAD-DEPLOY episode binding (nil for every other fault).
func assemblePlan(v planView, sched Schedule, schedSHA256 string, l Layout, slot Slot, fault *SlotFault, paramsSHA256 string, qualification factory.QualificationMode, reference factory.ReferenceSetSelection, bd *EpisodeBadDeploy) (SlotPlan, error) {
	return assemblePlanMembers(v, sched, schedSHA256, l, slot, fault, paramsSHA256, qualification, reference, bd, nil)
}

// compoundMember is a compound plan's member B: its bound fault, its
// Gate-A receipt digest and the harness scenario both members run in.
type compoundMember struct {
	fault         *SlotFault
	receiptSHA256 string
	scenario      string
	// badDeploy is member B's human-approved F-BAD-DEPLOY binding (V2 WP1),
	// nil for every other member B.
	badDeploy *EpisodeBadDeploy
}

// assemblePlanMembers is assemblePlan with an optional compound member B
// (nil: exactly assemblePlan's output, byte for byte).
func assemblePlanMembers(v planView, sched Schedule, schedSHA256 string, l Layout, slot Slot, fault *SlotFault, paramsSHA256 string, qualification factory.QualificationMode, reference factory.ReferenceSetSelection, bd *EpisodeBadDeploy, b *compoundMember) (SlotPlan, error) {
	a, sequence := v.authority, slot.Sequence
	ep, priv := l.EpisodeDir(sequence), l.PrivateDir(sequence)
	world := EpisodeSpec(a, sched.Runtime, slot.Regime, slot.Seed, slot.LoadProfile, slot.EpisodeID)
	episode := map[string]any{"faults": map[string]any{}, "world": map[string]any{
		"seed": world.Seed, "regime": world.Regime, "generator_sha": world.GeneratorSHA,
		"world_schema_version": world.WorldSchemaVersion, "generation_config_version": world.GenerationConfigVersion,
		"load_profile": world.LoadProfile, "profile_name": world.ProfileName,
		"arena_image_repository": world.ArenaImageRepository, "arena_image_digest": world.ArenaImageDigest,
		"cluster_cpu_milli": world.ClusterCPUMilli, "cluster_memory_mib": world.ClusterMemoryMiB, "cluster_pods": world.ClusterPods,
	}}
	targets := map[string]any{}
	g := sequence
	ctx := factory.CampaignContext{
		Schema: factory.CampaignContextSchemaV2, Program: a.Program, CampaignOrigin: a.CampaignID, CampaignGeneration: &g,
		SelectionMode: factory.SelectionCampaignSampling, QualificationMode: qualification,
		CampaignAuthoritySHA256: v.authoritySHA256, RuntimeCohortID: a.Cohort.ID, DQSidecarRoot: filepath.Join(priv, "dq-sidecars"),
		TopologyReferenceSet: reference, EpisodeMode: slot.EpisodeMode,
		ProductionSelection: &factory.ProductionSelectionRef{SchedulePath: l.SchedulePath(sched.Epoch), ScheduleSHA256: schedSHA256, Sequence: sequence},
		ExperimentTruthRoot: filepath.Join(priv, "experiment-truth"),
	}
	plan := SlotPlan{Sequence: sequence, ProductionID: slot.ProductionID, EpisodeID: slot.EpisodeID, Seed: slot.Seed, EpisodeMode: slot.EpisodeMode,
		ScenarioID: a.Contracts.HealthyScenario, FaultIDs: []string{},
		TargetsPath: filepath.Join(ep, "plan", "targets.json"), ContextPath: filepath.Join(ep, "plan", "context.json"),
		RunDir: filepath.Join(ep, "run"), DQSidecarRoot: ctx.DQSidecarRoot, ExperimentTruthRoot: ctx.ExperimentTruthRoot}
	if f := fault; f != nil {
		episode["faults"] = map[string]any{f.ActuatorID: map[string]any{"ref": f.ProviderRef, "service": f.TargetService, "slot": f.TargetSlot, "params": f.Params}}
		t := map[string]any{"kind": f.ProviderKind, "scope": "episode", "deployment": f.TargetService, "container": "arena-node"}
		if f.TargetSlot != "" {
			t["slot"] = f.TargetSlot
		}
		// Nine-family gate: a Kafka target's world topic and an F-BAD-DEPLOY
		// target's identity binding (no key for any other target).
		extra, err := episodeTargetFields(a, sched.Runtime, slot, f, bd)
		if err != nil {
			return SlotPlan{}, err
		}
		for k, x := range extra {
			t[k] = x
		}
		targets[f.ProviderRef] = t
		ctx.ControlledFault = &factory.ControlledFaultPlan{Family: f.Family, ActuatorID: f.ActuatorID, TargetService: f.TargetService,
			TargetSlot: f.TargetSlot, ProviderKind: f.ProviderKind, ProviderRef: f.ProviderRef, Params: cloneParams(f.Params),
			ExpectedCondition: f.ExpectedCondition, SealedParametersSHA256: paramsSHA256}
		plan.ScenarioID, plan.FaultIDs = a.Contracts.ControlledFaultScenario, []string{f.ActuatorID}
	}
	if b != nil {
		f := b.fault
		if fault == nil || f == nil || f.ActuatorID == fault.ActuatorID || f.ProviderRef == fault.ProviderRef {
			return SlotPlan{}, fmt.Errorf("%w: %s: a compound plan has two distinct members", ErrInvalidSelection, slot.ProductionID)
		}
		episode["faults"].(map[string]any)[f.ActuatorID] = map[string]any{"ref": f.ProviderRef, "service": f.TargetService, "slot": f.TargetSlot, "params": f.Params}
		t := map[string]any{"kind": f.ProviderKind, "scope": "episode", "deployment": f.TargetService, "container": "arena-node"}
		if f.TargetSlot != "" {
			t["slot"] = f.TargetSlot
		}
		extra, err := episodeTargetFields(a, sched.Runtime, slot, f, b.badDeploy)
		if err != nil {
			return SlotPlan{}, err
		}
		for k, x := range extra {
			t[k] = x
		}
		targets[f.ProviderRef] = t
		ctx.ControlledFaultB = &factory.ControlledFaultPlan{Family: f.Family, ActuatorID: f.ActuatorID, TargetService: f.TargetService,
			TargetSlot: f.TargetSlot, ProviderKind: f.ProviderKind, ProviderRef: f.ProviderRef, Params: cloneParams(f.Params),
			ExpectedCondition: f.ExpectedCondition, SealedParametersSHA256: b.receiptSHA256}
		plan.ScenarioID, plan.FaultIDs = b.scenario, []string{fault.ActuatorID, f.ActuatorID}
	}
	if err := ctx.Validate(filepath.Join(plan.RunDir, "archive"), filepath.Join(plan.RunDir, "dataset"), filepath.Join(plan.RunDir, "journal")); err != nil {
		return SlotPlan{}, err
	}
	plan.Context = ctx
	for _, item := range []struct {
		path string
		v    any
	}{{plan.TargetsPath, map[string]any{"episode": episode, "qualify": map[string]any{}, "targets": targets}}, {plan.ContextPath, ctx}} {
		raw, err := encodeIndented(item.v)
		if err != nil {
			return SlotPlan{}, err
		}
		plan.Files = append(plan.Files, PlanFile{Path: item.path, Raw: raw})
	}

	return plan, nil
}
