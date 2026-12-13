package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/campaign"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// testGateRun is a run identity for the non-campaign Factory-v4 tests.
var testGateRun = gateRun{episodeID: "ep-factory-test", seed: 47001,
	build: qualification.BuildIdentity{VCSRevision: factoryGeneratorSHA}}

var (
	gateFreezeOnce sync.Once
	gateFreeze     campaign.Freeze
	gateFreezeRaw  []byte
	gateFreezeSHA  string
	gateFreezeErr  error
)

func campaignFreeze(t *testing.T) (campaign.Freeze, []byte, string) {
	t.Helper()
	gateFreezeOnce.Do(func() {
		sealed, err := campaign.LoadSealedConfig("D7F4_QUALIFICATION_CAMPAIGN_V1")
		if err != nil {
			gateFreezeErr = err

			return
		}
		gateFreeze, gateFreezeErr = campaign.Select(sealed, 0, campaign.Runtime{
			GeneratorSHA: factoryGeneratorSHA, ArenaImageRepository: "docker.io/library/arena-runtime",
			ArenaImageDigest: "sha256:" + strings.Repeat("a", 64),
		})
		if gateFreezeErr == nil {
			gateFreezeRaw, gateFreezeSHA, gateFreezeErr = gateFreeze.Encode()
		}
	})
	if gateFreezeErr != nil {
		t.Fatal(gateFreezeErr)
	}

	return gateFreeze, gateFreezeRaw, gateFreezeSHA
}

// campaignRun is a CAMPAIGN_SAMPLING run of the freeze's selected episode:
// targets world, context and run identity all derived from the freeze.
func campaignRun(t *testing.T, raw []byte, sha string, mutate func(map[string]any)) (live.Config, deps, gateRun) {
	t.Helper()
	f, _, _ := campaignFreeze(t)
	path := filepath.Join(t.TempDir(), "G000000-FREEZE.json")
	if err := campaign.WriteOnce(path, raw); err != nil {
		t.Fatal(err)
	}
	cfg := day5EpisodeConfig()
	s := f.Selected
	cfg.Episode.World = live.EpisodeWorld{
		Seed: s.Seed, Regime: s.Regime, GeneratorSHA: f.Runtime.GeneratorSHA,
		WorldSchemaVersion: f.WorldSchemaVersion, GenerationConfigVersion: f.GenerationConfigVersion, LoadProfile: s.LoadProfile,
		ProfileName: f.Deployment.ProfileName, ArenaImageRepository: f.Runtime.ArenaImageRepository, ArenaImageDigest: f.Runtime.ArenaImageDigest,
		ClusterCPUMilli: f.Deployment.ClusterCPUMilli, ClusterMemoryMiB: f.Deployment.ClusterMemoryMiB, ClusterPods: f.Deployment.ClusterPods,
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	d, _ := factoryDeps(t, func(c map[string]any) {
		c["campaign_origin"], c["campaign_generation"] = f.CampaignID, f.CampaignGeneration
		c["selection_mode"], c["qualification_mode"] = "CAMPAIGN_SAMPLING", "NONE"
		c["campaign_authority_sha256"], c["runtime_cohort_id"] = f.SelectorConfigSHA256, f.RuntimeCohortID
		c["campaign_selection"] = map[string]any{"freeze_path": path, "freeze_sha256": sha}
		if mutate != nil {
			mutate(c)
		}
	})

	return cfg, d, gateRun{episodeID: s.EpisodeID, seed: s.Seed, build: qualification.BuildIdentity{VCSRevision: f.Runtime.GeneratorSHA}}
}

// arena-gate admits CAMPAIGN_SAMPLING only for the verified freeze's own
// selected episode, before anything touches a cluster.
func TestCampaignSamplingNeedsTheVerifiedSelectionFreeze(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: selects and verifies campaign freezes, generating every candidate world")
	}
	f, raw, sha := campaignFreeze(t)

	cfg, d, gr := campaignRun(t, raw, sha, nil)
	sc, lbl := e1(t, cfg)
	var out, errOut bytes.Buffer
	run, _, _, code := prepareFactoryV4(sc, lbl, cfg, d, gr, &out, &errOut)
	if code != exitOK || run == nil || !strings.Contains(out.String(), "CAMPAIGN_SAMPLE_VERIFIED") ||
		!strings.Contains(out.String(), "candidate="+f.Selected.CandidateID) || len(run.selectionNotes) == 0 {
		t.Fatalf("valid campaign sample refused: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(strings.Join(run.selectionNotes, "\n"), "campaign_selection_freeze_sha256="+sha) {
		t.Fatalf("selection notes %v", run.selectionNotes)
	}

	refused := func(name, want string, cfg live.Config, d deps, gr gateRun) {
		t.Helper()
		sc, lbl := e1(t, cfg)
		var out, errOut bytes.Buffer
		run, _, _, code := prepareFactoryV4(sc, lbl, cfg, d, gr, &out, &errOut)
		if code == exitOK || run != nil || !strings.Contains(out.String(), want) {
			t.Errorf("%s: code=%d out=%q", name, code, out.String())
		}
	}

	// Operator-typed campaign provenance, without a freeze.
	cfg, d, gr = campaignRun(t, raw, sha, func(c map[string]any) { delete(c, "campaign_selection") })
	refused("no freeze", "INVALID_CAMPAIGN_CONTEXT", cfg, d, gr)
	// A canary context pointing at the freeze.
	cfg, d, gr = campaignRun(t, raw, sha, func(c map[string]any) {
		c["selection_mode"], c["qualification_mode"] = "QUALIFICATION_TARGET", "CANARY"
	})
	refused("canary relabel", "INVALID_CAMPAIGN_CONTEXT", cfg, d, gr)
	// Tampered bytes under the original pin.
	cfg, d, gr = campaignRun(t, append(append([]byte(nil), raw...), ' '), sha, nil)
	refused("tampered freeze", "reason="+campaign.RefuseFreezeTampered, cfg, d, gr)

	for name, tc := range map[string]struct {
		want   string
		mutate func(*live.Config, *gateRun)
	}{
		"seed argument":  {campaign.RefuseSeedMismatch, func(_ *live.Config, g *gateRun) { g.seed++ }},
		"world seed":     {campaign.RefuseSeedMismatch, func(c *live.Config, _ *gateRun) { c.Episode.World.Seed++ }},
		"regime":         {campaign.RefuseRegimeMismatch, func(c *live.Config, _ *gateRun) { c.Episode.World.Regime = "large_dense" }},
		"profile":        {campaign.RefuseProfileMismatch, func(c *live.Config, _ *gateRun) { c.Episode.World.LoadProfile = "HEALTHY_HIGH" }},
		"episode id":     {campaign.RefuseEpisodeMismatch, func(_ *live.Config, g *gateRun) { g.episodeID = "ep-00000000000000000000" }},
		"another build":  {campaign.RefuseGeneratorMismatch, func(_ *live.Config, g *gateRun) { g.build.VCSRevision = strings.Repeat("e", 40) }},
		"modified build": {campaign.RefuseGeneratorMismatch, func(_ *live.Config, g *gateRun) { g.build.VCSModified = true }},
		"image": {campaign.RefuseRuntimeMismatch, func(c *live.Config, _ *gateRun) {
			c.Episode.World.ArenaImageDigest = "sha256:" + strings.Repeat("b", 64)
		}},
	} {
		cfg, d, gr := campaignRun(t, raw, sha, nil)
		tc.mutate(&cfg, &gr)
		refused(name, "reason="+tc.want, cfg, d, gr)
	}
	for name, tc := range map[string]struct {
		want   string
		mutate func(map[string]any)
	}{
		"generation": {campaign.RefuseGenerationMismatch, func(c map[string]any) { c["campaign_generation"] = 1 }},
		"campaign":   {campaign.RefuseCampaignMismatch, func(c map[string]any) { c["campaign_origin"] = "D6_CONTINUOUS_CAMPAIGN_V1" }},
		"cohort":     {campaign.RefuseCohortMismatch, func(c map[string]any) { c["runtime_cohort_id"] = "kind-arena-day6-8vcpu" }},
		"authority":  {campaign.RefuseAuthorityMismatch, func(c map[string]any) { c["campaign_authority_sha256"] = strings.Repeat("0", 64) }},
	} {
		cfg, d, gr := campaignRun(t, raw, sha, tc.mutate)
		refused(name, "reason="+tc.want, cfg, d, gr)
	}
}
