// Command arena-factory-campaign is the Factory-v4 campaign selection
// authority (internal/factory/campaign). It never contacts a cluster and
// never starts an episode.
//
//	arena-factory-campaign select -campaign ID -generation G -image-repository R -image-digest D -out FREEZE [-protect DIR]...
//	    Draws generation G of the sealed campaign with this binary's own
//	    generator SHA (its clean vcs.revision) and writes the selection
//	    freeze once, read-only. It prints the freeze SHA-256.
//
//	arena-factory-campaign verify -freeze FREEZE -sha SHA
//	    Re-derives the freeze from its sealed inputs and requires identical
//	    bytes.
//
//	arena-factory-campaign plan -freeze FREEZE -sha SHA -out DIR -run-root DIR -dq-sidecar-root DIR
//	    [-reference-path P -reference-sha S -reference-corpus-sha C] [-protect DIR]...
//	    Verifies the freeze and writes, once, the one-candidate run plan of
//	    its selected episode: the targets file, the CAMPAIGN_SAMPLING
//	    campaign context pinning the freeze, and the run plan. Every value
//	    comes from the freeze; nothing is typed in.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaign"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, qualification.CurrentBuild); err != nil {
		fmt.Fprintf(os.Stderr, "arena-factory-campaign: %v\n", err)
		os.Exit(3)
	}
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func run(args []string, stdout io.Writer, build func() (qualification.BuildIdentity, error)) error {
	if len(args) < 1 {
		return errors.New("usage: arena-factory-campaign select|verify|plan ...")
	}
	fs := flag.NewFlagSet("arena-factory-campaign "+args[0], flag.ContinueOnError)
	campaignID := fs.String("campaign", "", "select: sealed campaign id")
	generation := fs.Int64("generation", -1, "select: campaign generation")
	imageRepo := fs.String("image-repository", "", "select: runtime image repository")
	imageDigest := fs.String("image-digest", "", "select: runtime image digest")
	out := fs.String("out", "", "select: freeze path; plan: output directory")
	freezePath := fs.String("freeze", "", "verify/plan: freeze path")
	freezeSHA := fs.String("sha", "", "verify/plan: pinned freeze SHA-256")
	runRoot := fs.String("run-root", "", "plan: directory the run directory is created in")
	sidecarRoot := fs.String("dq-sidecar-root", "", "plan: evaluator-private DQ sidecar root")
	refPath := fs.String("reference-path", "", "plan: topology reference set file (empty: EMPTY set)")
	refSHA := fs.String("reference-sha", "", "plan: topology reference set SHA-256")
	refCorpus := fs.String("reference-corpus-sha", "", "plan: frozen corpus the reference set is derived from")
	var protect multi
	fs.Var(&protect, "protect", "a root nothing may be written inside (repeatable)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	switch args[0] {
	case "select":
		b, err := build()
		if err != nil {
			return err
		}
		if b.VCSModified || len(b.VCSRevision) != 40 {
			return fmt.Errorf("the selector must be a clean vcs-stamped build (revision %q, modified %t): its revision is the generator SHA", b.VCSRevision, b.VCSModified)
		}
		sealed, err := campaign.LoadSealedConfig(*campaignID)
		if err != nil {
			return err
		}
		f, err := campaign.Select(sealed, *generation, campaign.Runtime{
			GeneratorSHA: b.VCSRevision, ArenaImageRepository: *imageRepo, ArenaImageDigest: *imageDigest,
		})
		if err != nil {
			return err
		}
		raw, sha, err := f.Encode()
		if err != nil {
			return err
		}
		if err := campaign.WriteOnce(*out, raw, protect...); err != nil {
			return err
		}

		return summary(stdout, "SELECTED", *out, sha, f)
	case "verify":
		raw, err := os.ReadFile(*freezePath)
		if err != nil {
			return err
		}
		f, err := campaign.VerifyFreeze(raw, *freezeSHA)
		if err != nil {
			return err
		}

		return summary(stdout, "VERIFIED", *freezePath, *freezeSHA, f)
	case "plan":
		return plan(stdout, *freezePath, *freezeSHA, *out, *runRoot, *sidecarRoot, *refPath, *refSHA, *refCorpus, protect)
	default:
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func summary(w io.Writer, what, path, sha string, f campaign.Freeze) error {
	raw, err := json.Marshal(map[string]any{
		"result": what, "freeze": path, "freeze_sha256": sha, "selector_version": f.SelectorVersion,
		"selector_config_sha256": f.SelectorConfigSHA256, "campaign_id": f.CampaignID, "campaign_generation": f.CampaignGeneration,
		"candidate_count": f.CandidateCount, "eligible_count": f.EligibleCount, "selected": f.Selected,
		"selection_mode": f.SelectionMode, "qualification_mode": f.QualificationMode, "runtime_cohort_id": f.RuntimeCohortID,
		"dataset_quality_contract": f.DatasetQualityContract, "generation_config_version": f.GenerationConfigVersion,
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(raw))

	return err
}

func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(v)

	return buf.Bytes(), err
}

// plan writes the selected episode's run inputs, all derived from the
// verified freeze.
func plan(w io.Writer, freezePath, freezeSHA, out, runRoot, sidecarRoot, refPath, refSHA, refCorpus string, protect []string) error {
	raw, err := os.ReadFile(freezePath)
	if err != nil {
		return err
	}
	f, err := campaign.VerifyFreeze(raw, freezeSHA)
	if err != nil {
		return err
	}
	for _, p := range []string{out, runRoot, sidecarRoot} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return fmt.Errorf("%q must be an absolute clean path", p)
		}
	}
	s := f.Selected
	cid := fmt.Sprintf("%s-G%06d", f.CampaignID, f.CampaignGeneration)
	world := campaign.EpisodeWorld(campaign.SelectorConfig{
		WorldSchemaVersion: f.WorldSchemaVersion, GenerationConfigVersion: f.GenerationConfigVersion, Deployment: f.Deployment,
	}, f.Runtime, s.Regime, s.Seed, s.LoadProfile)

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
	gen := f.CampaignGeneration
	ctx := factory.CampaignContext{
		Schema: factory.CampaignContextSchema, Program: f.Program, CampaignOrigin: f.CampaignID, CampaignGeneration: &gen,
		SelectionMode: factory.SelectionMode(f.SelectionMode), QualificationMode: factory.QualificationMode(f.QualificationMode),
		CampaignAuthoritySHA256: f.SelectorConfigSHA256, RuntimeCohortID: f.RuntimeCohortID, DQSidecarRoot: sidecarRoot,
		TopologyReferenceSet: factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty},
		CampaignSelection:    &factory.CampaignSelectionRef{FreezePath: freezePath, FreezeSHA256: freezeSHA},
	}
	if refPath != "" {
		ctx.TopologyReferenceSet = factory.ReferenceSetSelection{Mode: factory.ReferenceSetFile, Path: refPath, SHA256: refSHA, SourceCorpusSHA256: refCorpus}
	}
	if err := ctx.Validate(); err != nil {
		return err
	}
	if _, err := ctx.LoadReference(); err != nil {
		return err
	}

	// The plan is checked against arena-gate's own campaign-sample check
	// before anything is written.
	world.EpisodeID = s.EpisodeID
	if _, err := campaign.VerifyEpisode(campaign.EpisodeClaim{
		Context: ctx, EpisodeID: s.EpisodeID, RunSeed: s.Seed, World: world, BuildRevision: f.Runtime.GeneratorSHA,
	}); err != nil {
		return err
	}

	targetsPath := filepath.Join(out, "targets-"+cid+".json")
	contextPath := filepath.Join(out, "context-"+cid+".json")
	planPath := filepath.Join(out, "RUN-PLAN-"+cid+".json")
	runPlan := canary.RunPlan{Schema: canary.RunPlanSchema, Candidates: []canary.Candidate{{
		ID: cid, EpisodeID: s.EpisodeID, Regime: s.Regime, Seed: s.Seed, LoadProfile: s.LoadProfile, Scenario: "E1",
		TargetsPath: targetsPath, ContextPath: contextPath, RunDir: filepath.Join(runRoot, cid),
	}}}
	sums := map[string]string{}
	for _, item := range []struct {
		path string
		v    any
	}{{targetsPath, targets}, {contextPath, ctx}, {planPath, runPlan}} {
		b, err := encode(item.v)
		if err != nil {
			return err
		}
		if err := campaign.WriteOnce(item.path, b, protect...); err != nil {
			return err
		}
		sums[item.path] = sha256Hex(b)
	}
	b, _ := json.Marshal(map[string]any{"result": "PLANNED", "candidate_id": cid, "episode_id": s.EpisodeID, "seed": s.Seed,
		"regime": s.Regime, "load_profile": s.LoadProfile, "freeze_sha256": freezeSHA, "files_sha256": sums})
	_, err = fmt.Fprintln(w, string(b))

	return err
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:])
}
