package campaignrun

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaign"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
)

// ReferenceSelection is the topology reference set the plan's context
// pins for the episode's DQ sidecar (FILE mode in production).
type ReferenceSelection struct {
	Path               string `json:"path"`
	SHA256             string `json:"sha256"`
	SourceCorpusSHA256 string `json:"source_corpus_sha256"`
}

// PlanFile is one write-once plan file.
type PlanFile struct {
	Path string
	Raw  []byte
}

// Plan is one generation's run plan: exactly one candidate, the freeze's
// selection, with its targets and Factory-v4 context.
type Plan struct {
	Candidate     canary.Candidate
	Context       factory.CampaignContext
	Claim         campaign.EpisodeClaim
	DQSidecarRoot string
	Files         []PlanFile
}

func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// BuildPlan derives the plan of a verified freeze. It writes nothing.
func BuildPlan(s campaign.SealedConfigV2, f campaign.FreezeV2, freezePath, freezeSHA256, genDir string, ref *ReferenceSelection) (Plan, error) {
	sel := f.Selected
	cid := fmt.Sprintf("%s-G%06d", f.CampaignID, f.CampaignGeneration)
	world := campaign.EpisodeWorldV2(s.Config, f.Runtime, sel.Regime, sel.Seed, sel.LoadProfile)
	sidecarRoot := filepath.Join(genDir, "dq-sidecars")
	targets := map[string]any{
		"episode": map[string]any{"faults": map[string]any{}, "world": map[string]any{
			"seed": world.Seed, "regime": world.Regime, "generator_sha": world.GeneratorSHA,
			"world_schema_version": world.WorldSchemaVersion, "generation_config_version": world.GenerationConfigVersion,
			"load_profile": world.LoadProfile, "profile_name": world.ProfileName,
			"arena_image_repository": world.ArenaImageRepository, "arena_image_digest": world.ArenaImageDigest,
			"cluster_cpu_milli": world.ClusterCPUMilli, "cluster_memory_mib": world.ClusterMemoryMiB, "cluster_pods": world.ClusterPods,
		}},
		"qualify": map[string]any{}, "targets": map[string]any{},
	}
	g := f.CampaignGeneration
	ctx := factory.CampaignContext{
		Schema: factory.CampaignContextSchema, Program: f.Program, CampaignOrigin: f.CampaignID, CampaignGeneration: &g,
		SelectionMode: factory.SelectionMode(f.SelectionMode), QualificationMode: factory.QualificationMode(f.QualificationMode),
		CampaignAuthoritySHA256: f.SelectorConfigSHA256, RuntimeCohortID: f.RuntimeCohortID, DQSidecarRoot: sidecarRoot,
		TopologyReferenceSet: factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty},
		CampaignSelection:    &factory.CampaignSelectionRef{FreezePath: freezePath, FreezeSHA256: freezeSHA256},
	}
	if ref != nil {
		if ref.SHA256 != s.Config.Novelty.ReferenceSetSHA256 {
			return Plan{}, fmt.Errorf("plan: DQ reference set %s is not the selector's sealed novelty reference %s", ref.SHA256, s.Config.Novelty.ReferenceSetSHA256)
		}
		ctx.TopologyReferenceSet = factory.ReferenceSetSelection{Mode: factory.ReferenceSetFile, Path: ref.Path, SHA256: ref.SHA256, SourceCorpusSHA256: ref.SourceCorpusSHA256}
	}
	if err := ctx.Validate(); err != nil {
		return Plan{}, err
	}
	world.EpisodeID = sel.EpisodeID
	claim := campaign.EpisodeClaim{Context: ctx, EpisodeID: sel.EpisodeID, RunSeed: sel.Seed, World: world, BuildRevision: f.Runtime.GeneratorSHA}
	planDir := filepath.Join(genDir, "plan")
	targetsPath, contextPath := filepath.Join(planDir, "targets.json"), filepath.Join(planDir, "context.json")
	cand := canary.Candidate{ID: cid, EpisodeID: sel.EpisodeID, Regime: sel.Regime, Seed: sel.Seed, LoadProfile: sel.LoadProfile,
		Scenario: s.Config.Scenario, TargetsPath: targetsPath, ContextPath: contextPath, RunDir: filepath.Join(genDir, "run", cid)}
	runPlan := canary.RunPlan{Schema: canary.RunPlanSchema, Candidates: []canary.Candidate{cand}}
	p := Plan{Candidate: cand, Context: ctx, Claim: claim, DQSidecarRoot: sidecarRoot}
	for _, item := range []struct {
		path string
		v    any
	}{{targetsPath, targets}, {contextPath, ctx}, {filepath.Join(planDir, "RUN-PLAN.json"), runPlan}} {
		raw, err := encodeJSON(item.v)
		if err != nil {
			return Plan{}, err
		}
		p.Files = append(p.Files, PlanFile{Path: item.path, Raw: raw})
	}

	return p, nil
}
