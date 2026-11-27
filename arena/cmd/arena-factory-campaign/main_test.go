package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaign"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

const testRevision = "0123456789abcdef0123456789abcdef01234567"

func cleanBuild() (qualification.BuildIdentity, error) {
	return qualification.BuildIdentity{VCSRevision: testRevision}, nil
}

func decodeLine(t *testing.T, out *bytes.Buffer) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(out.Bytes(), &m); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}

	return m
}

// select -> verify -> plan: the plan's every value comes from the verified
// freeze, the context is a CAMPAIGN_SAMPLING context pinning it, and every
// file is written once.
func TestSelectVerifyPlan(t *testing.T) {
	dir := t.TempDir()
	freeze := filepath.Join(dir, "G000000-FREEZE.json")
	selectArgs := []string{"select", "-campaign", "D7F4_QUALIFICATION_CAMPAIGN_V1", "-generation", "0",
		"-image-repository", "example.test/arena-runtime", "-image-digest", "sha256:" + strings.Repeat("ab", 32), "-out", freeze}
	var out bytes.Buffer
	if err := run(selectArgs, &out, cleanBuild); err != nil {
		t.Fatal(err)
	}
	sel := decodeLine(t, &out)
	sha := sel["freeze_sha256"].(string)

	// A second select never replaces the freeze.
	if err := run(selectArgs, &bytes.Buffer{}, cleanBuild); !errors.Is(err, campaign.ErrWriteRefused) {
		t.Fatalf("freeze replaced: %v", err)
	}
	// Only a clean vcs-stamped build may select.
	modified := func() (qualification.BuildIdentity, error) {
		return qualification.BuildIdentity{VCSRevision: testRevision, VCSModified: true}, nil
	}
	args := append([]string(nil), selectArgs...)
	args[len(args)-1] = filepath.Join(dir, "other.json")
	if err := run(args, &bytes.Buffer{}, modified); err == nil {
		t.Fatal("a modified build selected")
	}
	// Nothing is written inside a protected root.
	if err := run(append(args, "-protect", dir), &bytes.Buffer{}, cleanBuild); !errors.Is(err, campaign.ErrWriteRefused) {
		t.Fatalf("protected root written: %v", err)
	}

	out.Reset()
	if err := run([]string{"verify", "-freeze", freeze, "-sha", sha}, &out, cleanBuild); err != nil {
		t.Fatal(err)
	}
	if decodeLine(t, &out)["result"] != "VERIFIED" {
		t.Fatal(out.String())
	}
	if err := run([]string{"verify", "-freeze", freeze, "-sha", strings.Repeat("0", 64)}, &bytes.Buffer{}, cleanBuild); !errors.Is(err, campaign.ErrCampaignSampleRefused) {
		t.Fatalf("wrong pin verified: %v", err)
	}

	planDir, runRoot, sidecars := filepath.Join(dir, "plan"), filepath.Join(dir, "runs"), filepath.Join(dir, "dq")
	for _, d := range []string{planDir, runRoot, sidecars} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	planArgs := []string{"plan", "-freeze", freeze, "-sha", sha, "-out", planDir, "-run-root", runRoot, "-dq-sidecar-root", sidecars}
	if err := run(planArgs, &out, cleanBuild); err != nil {
		t.Fatal(err)
	}
	planned := decodeLine(t, &out)
	selected := sel["selected"].(map[string]any)
	if planned["episode_id"] != selected["episode_id"] || planned["seed"] != selected["seed"] {
		t.Fatalf("plan %v is not the selection %v", planned, selected)
	}
	cid := planned["candidate_id"].(string)

	ctx, err := factory.LoadCampaignContext(filepath.Join(planDir, "context-"+cid+".json"))
	if err != nil || ctx.SelectionMode != factory.SelectionCampaignSampling || ctx.QualificationMode != factory.QualificationNone ||
		ctx.CampaignSelection == nil || ctx.CampaignSelection.FreezeSHA256 != sha || ctx.CampaignSelection.FreezePath != freeze {
		t.Fatalf("context %+v %v", ctx, err)
	}
	tf, err := os.Open(filepath.Join(planDir, "targets-"+cid+".json"))
	if err != nil {
		t.Fatal(err)
	}
	defer tf.Close()
	cfg, err := live.LoadConfig(tf)
	if err != nil {
		t.Fatal(err)
	}
	w := cfg.Episode.World
	if w.Seed != int64(selected["seed"].(float64)) || w.Regime != selected["regime"] || w.LoadProfile != selected["load_profile"] || w.GeneratorSHA != testRevision {
		t.Fatalf("targets world %+v", w)
	}
	var rp canary.RunPlan
	raw, _ := os.ReadFile(filepath.Join(planDir, "RUN-PLAN-"+cid+".json"))
	if err := json.Unmarshal(raw, &rp); err != nil || rp.Schema != canary.RunPlanSchema || len(rp.Candidates) != 1 ||
		rp.Candidates[0].EpisodeID != selected["episode_id"] || rp.Candidates[0].RunDir != filepath.Join(runRoot, cid) {
		t.Fatalf("run plan %+v %v", rp, err)
	}
	// The same check arena-gate runs admits the planned episode.
	spec := w.LoadProfileSpec(rp.Candidates[0].EpisodeID)
	if _, err := campaign.VerifyEpisode(campaign.EpisodeClaim{Context: ctx, EpisodeID: rp.Candidates[0].EpisodeID,
		RunSeed: rp.Candidates[0].Seed, World: spec, BuildRevision: testRevision}); err != nil {
		t.Fatal(err)
	}
	// A plan is written once.
	if err := run(planArgs, &bytes.Buffer{}, cleanBuild); !errors.Is(err, campaign.ErrWriteRefused) {
		t.Fatalf("plan replaced: %v", err)
	}
}
