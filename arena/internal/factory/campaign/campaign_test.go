package campaign

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
)

const testCampaign = "D7F4_QUALIFICATION_CAMPAIGN_V1"

var testRuntime = Runtime{
	GeneratorSHA:         "0123456789abcdef0123456789abcdef01234567",
	ArenaImageRepository: "example.test/arena-runtime",
	ArenaImageDigest:     "sha256:" + strings.Repeat("ab", 32),
}

var (
	frozenOnce  sync.Once
	frozenRaw   []byte
	frozenSHA   string
	frozenValue Freeze
	frozenErr   error
)

// frozen is generation 0 of the sealed campaign under testRuntime, selected
// once per test binary.
func frozen(t *testing.T) (Freeze, []byte, string) {
	t.Helper()
	frozenOnce.Do(func() {
		sealed, err := LoadSealedConfig(testCampaign)
		if err != nil {
			frozenErr = err

			return
		}
		frozenValue, frozenErr = Select(sealed, 0, testRuntime)
		if frozenErr == nil {
			frozenRaw, frozenSHA, frozenErr = frozenValue.Encode()
		}
	})
	if frozenErr != nil {
		t.Fatal(frozenErr)
	}

	return frozenValue, append([]byte(nil), frozenRaw...), frozenSHA
}

func writeFreeze(t *testing.T, raw []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "G000000-FREEZE.json")
	if err := WriteOnce(path, raw); err != nil {
		t.Fatal(err)
	}

	return path
}

// claim is the valid campaign-sample claim for the frozen selection, with
// its freeze at freezePath pinned by sha.
func claim(t *testing.T, freezePath, sha string) EpisodeClaim {
	t.Helper()
	f, _, _ := frozen(t)
	g := f.CampaignGeneration
	ctx := factory.CampaignContext{
		Schema: factory.CampaignContextSchema, Program: f.Program, CampaignOrigin: f.CampaignID, CampaignGeneration: &g,
		SelectionMode: factory.SelectionCampaignSampling, QualificationMode: factory.QualificationNone,
		CampaignAuthoritySHA256: f.SelectorConfigSHA256, RuntimeCohortID: f.RuntimeCohortID, DQSidecarRoot: t.TempDir(),
		TopologyReferenceSet: factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty},
		CampaignSelection:    &factory.CampaignSelectionRef{FreezePath: freezePath, FreezeSHA256: sha},
	}
	if err := ctx.Validate(); err != nil {
		t.Fatal(err)
	}
	s := f.Selected
	w := EpisodeWorld(SelectorConfig{WorldSchemaVersion: f.WorldSchemaVersion, GenerationConfigVersion: f.GenerationConfigVersion, Deployment: f.Deployment},
		f.Runtime, s.Regime, s.Seed, s.LoadProfile)
	w.EpisodeID = s.EpisodeID

	return EpisodeClaim{Context: ctx, EpisodeID: s.EpisodeID, RunSeed: s.Seed, World: w, BuildRevision: f.Runtime.GeneratorSHA}
}

func validClaim(t *testing.T) EpisodeClaim {
	_, raw, sha := frozen(t)

	return claim(t, writeFreeze(t, raw), sha)
}

func wantRefusal(t *testing.T, err error, reason string) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) || r.Reason != reason || !errors.Is(err, ErrCampaignSampleRefused) {
		t.Fatalf("want refusal %s, got %v", reason, err)
	}
}

// repin rewrites the freeze through mutate, re-encodes it canonically and
// pins the new bytes: a tamperer who also re-hashes.
func repin(t *testing.T, mutate func(*Freeze)) (string, string) {
	t.Helper()
	f, _, _ := frozen(t)
	g := f
	g.Candidates = append([]CandidateRecord(nil), f.Candidates...)
	mutate(&g)
	raw, sha, err := g.Encode()
	if err != nil {
		t.Fatal(err)
	}

	return writeFreeze(t, raw), sha
}

func TestSealedConfigIsTheOnlySelectorAuthority(t *testing.T) {
	if got := SealedCampaigns(); len(got) != 1 || got[0] != testCampaign {
		t.Fatalf("sealed campaigns %v", got)
	}
	s, err := LoadSealedConfig(testCampaign)
	if err != nil {
		t.Fatal(err)
	}
	c := s.Config
	if c.DatasetQualityContract != "v2" || c.GenerationConfigVersion != "v4" || c.RuntimeCohortID != "kind-arena-day6-16vcpu" ||
		c.SeedDomain.Start != 7000000 || c.SeedDomain.Size != 1000000 || len(c.Tranches) != 1 {
		t.Fatalf("sealed config %+v", c)
	}
	tr := c.Tranches[0]
	if tr.GenerationFirst != 0 || tr.GenerationLast != 0 || tr.DistributionClaim != QualificationTranche ||
		strings.Join(tr.Regimes, ",") != "small_sparse,small_dense,medium_mixed" || strings.Join(tr.LoadProfiles, ",") != "HEALTHY_LOW,HEALTHY_NORMAL" {
		t.Fatalf("G0 tranche %+v", tr)
	}
	// The seed domain is disjoint from every Factory-v4 qualification and
	// canary seed (the five-regime sample and the Phase-0 range).
	for _, s := range []int64{900000, 900099, 2000000, 2000199} {
		if c.SeedDomain.Contains(s) {
			t.Fatalf("seed domain contains historical seed %d", s)
		}
	}
	for _, id := range []string{"D6_CONTINUOUS_CAMPAIGN_V1", "../configs/x", "NOPE"} {
		if _, err := LoadSealedConfig(id); !errors.Is(err, ErrInvalidSelectorConfig) {
			t.Fatalf("campaign %q loaded: %v", id, err)
		}
	}
}

func TestSelectorConfigRefusesUnsoundPolicy(t *testing.T) {
	s, _ := LoadSealedConfig(testCampaign)
	for name, mutate := range map[string]func(*SelectorConfig){
		"burst profile":        func(c *SelectorConfig) { c.Tranches[0].LoadProfiles = []string{"HEALTHY_BURST"} },
		"v1 DQ cohort":         func(c *SelectorConfig) { c.DatasetQualityContract = "v1" },
		"v3 generation":        func(c *SelectorConfig) { c.GenerationConfigVersion = "v3" },
		"production claim":     func(c *SelectorConfig) { c.Tranches[0].DistributionClaim = "PRODUCTION" },
		"unknown regime":       func(c *SelectorConfig) { c.Tranches[0].Regimes = []string{"huge"} },
		"repeated regime":      func(c *SelectorConfig) { c.Tranches[0].Regimes = []string{"small_sparse", "small_sparse"} },
		"no seed domain basis": func(c *SelectorConfig) { c.SeedDomain.Basis = "" },
		"implicit exclusions":  func(c *SelectorConfig) { c.ExcludedSeeds = nil },
		"stale selector":       func(c *SelectorConfig) { c.SelectorVersion = "arena.factory.campaign-selector.v0" },
	} {
		c := s.Config
		c.Tranches = append([]Tranche(nil), s.Config.Tranches...)
		mutate(&c)
		if err := c.Validate(); !errors.Is(err, ErrInvalidSelectorConfig) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A generation no tranche covers is refused, never defaulted.
	if _, err := Select(s, 1, testRuntime); !errors.Is(err, ErrInvalidSelectorConfig) {
		t.Fatalf("generation 1 selected: %v", err)
	}
	bad := s
	bad.Raw = append([]byte(" "), s.Raw...)
	if _, err := Select(bad, 0, testRuntime); !errors.Is(err, ErrInvalidSelectionInput) {
		t.Fatalf("config bytes not matching their SHA: %v", err)
	}
}

func TestSameSealedInputsGiveTheSameSelection(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: selects a whole campaign generation again, generating every candidate world")
	}
	f, raw, sha := frozen(t)
	sealed, _ := LoadSealedConfig(testCampaign)
	again, err := Select(sealed, 0, testRuntime)
	if err != nil {
		t.Fatal(err)
	}
	b, sha2, _ := again.Encode()
	if !bytes.Equal(b, raw) || sha2 != sha {
		t.Fatal("the same sealed inputs selected differently")
	}
	// The freeze records the whole derivation and its identity.
	if f.Schema != FreezeSchema || f.SelectorVersion != SelectorVersion || f.SelectorConfigSHA256 != sealed.SHA256 ||
		f.CampaignID != testCampaign || f.CampaignGeneration != 0 || f.SelectionMode != "CAMPAIGN_SAMPLING" ||
		f.QualificationMode != "NONE" || f.DatasetQualityContract != "v2" || f.GenerationConfigVersion != "v4" ||
		f.RuntimeCohortID != "kind-arena-day6-16vcpu" || f.Runtime != testRuntime || len(f.EligibilityDerivation) == 0 {
		t.Fatalf("freeze identity %+v", f)
	}
	if f.CandidateCount != 3*8*2 || f.EligibleCount == 0 || f.EligibleCount > f.CandidateCount {
		t.Fatalf("candidates %d eligible %d", f.CandidateCount, f.EligibleCount)
	}
	eligible := f.EligibleCandidates()
	if len(eligible) != f.EligibleCount || eligible[0].CandidateID != f.Selected.CandidateID || eligible[0].DrawKey != f.Selected.DrawKey {
		t.Fatalf("selected %s is not the smallest draw key of the eligible set", f.Selected.CandidateID)
	}
	for _, c := range f.Candidates {
		if !f.SeedDomain.Contains(c.Seed) {
			t.Fatalf("candidate seed %d outside the sealed domain", c.Seed)
		}
		if (c.Verdict == VerdictEligible) != (c.DrawKey != "") || (c.Verdict == VerdictEligible) != (c.DeployAdmission != nil) {
			t.Fatalf("candidate %s: verdict %s draw %q admission %v", c.CandidateID, c.Verdict, c.DrawKey, c.DeployAdmission != nil)
		}
	}
	// A different build re-draws: the seed derivation binds the generator.
	other := testRuntime
	other.GeneratorSHA = strings.Repeat("f", 40)
	if SeedAt(sealed.Config, other, 0, "small_sparse", 0) == SeedAt(sealed.Config, testRuntime, 0, "small_sparse", 0) {
		t.Fatal("seed derivation ignores the generator SHA")
	}
}

func TestValidFreezeAdmitsCampaignSampling(t *testing.T) {
	c := validClaim(t)
	f, err := VerifyEpisode(c)
	if err != nil {
		t.Fatal(err)
	}
	if f.Selected.EpisodeID != c.EpisodeID {
		t.Fatalf("admitted %+v", f.Selected)
	}
	notes := SelectionNotes(f, c.Context.CampaignSelection.FreezeSHA256)
	if len(notes) != 3 || !strings.Contains(notes[1], c.Context.CampaignSelection.FreezeSHA256) {
		t.Fatalf("notes %v", notes)
	}
}

func TestNoFreezeIsRefused(t *testing.T) {
	c := validClaim(t)
	c.Context.CampaignSelection = nil
	_, err := VerifyEpisode(c)
	wantRefusal(t, err, RefuseSelectionMissing)
	// The context itself refuses operator-typed campaign provenance.
	if err := c.Context.Validate(); !errors.Is(err, factory.ErrInvalidCampaignContext) {
		t.Fatalf("operator-typed CAMPAIGN_SAMPLING context validated: %v", err)
	}
	c = validClaim(t)
	c.Context.CampaignSelection.FreezePath = filepath.Join(t.TempDir(), "absent.json")
	_, err = VerifyEpisode(c)
	wantRefusal(t, err, RefuseFreezeUnreadable)
}

func TestTamperedFreezeIsRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: selects a campaign generation, generating every candidate world, before tampering")
	}
	_, raw, sha := frozen(t)
	// Edited bytes under the original pin.
	edited := bytes.Replace(raw, []byte(`"eligible_count": `), []byte(`"eligible_count":  `), 1)
	_, err := VerifyEpisode(claim(t, writeFreeze(t, edited), sha))
	wantRefusal(t, err, RefuseFreezeTampered)
	// Non-canonical bytes, re-pinned.
	sum := sha256.Sum256(edited)
	_, err = VerifyEpisode(claim(t, writeFreeze(t, edited), hex.EncodeToString(sum[:])))
	wantRefusal(t, err, RefuseFreezeInvalid)

	// A hand-picked selection, canonically re-encoded and re-pinned, with
	// the run pointed at it: the re-selection exposes it.
	f, _, _ := frozen(t)
	eligible := f.EligibleCandidates()
	if len(eligible) < 2 {
		t.Skip("needs two eligible candidates")
	}
	pick := eligible[1]
	path, pinned := repin(t, func(g *Freeze) {
		g.Selected = Selected{CandidateID: pick.CandidateID, EpisodeID: pick.EpisodeID, Seed: pick.Seed, Regime: pick.Regime,
			LoadProfile: pick.LoadProfile, TargetMilliRPS: pick.TargetMilliRPS, TargetPeakMilliRPS: pick.TargetPeakMilliRPS,
			SafePeakMilliRPS: pick.SafePeakMilliRPS, WorldBundleSHA256: pick.DeployAdmission.WorldBundleSHA256,
			MaterializedBundleSHA256: pick.DeployAdmission.MaterializedBundleSHA256, DrawKey: pick.DrawKey}
	})
	c := claim(t, path, pinned)
	c.EpisodeID, c.RunSeed = pick.EpisodeID, pick.Seed
	c.World = EpisodeWorld(SelectorConfig{WorldSchemaVersion: f.WorldSchemaVersion, GenerationConfigVersion: f.GenerationConfigVersion, Deployment: f.Deployment},
		f.Runtime, pick.Regime, pick.Seed, pick.LoadProfile)
	c.World.EpisodeID = pick.EpisodeID
	_, err = VerifyEpisode(c)
	wantRefusal(t, err, RefuseFreezeNotReproducible)
}

func TestEpisodeOutsideTheSelectionIsRefused(t *testing.T) {
	f, _, _ := frozen(t)
	other := func() CandidateRecord {
		for _, c := range f.Candidates {
			if c.Seed != f.Selected.Seed && c.Regime != f.Selected.Regime {
				return c
			}
		}
		t.Fatal("no other candidate")

		return CandidateRecord{}
	}()
	otherProfile := "HEALTHY_NORMAL"
	if f.Selected.LoadProfile == otherProfile {
		otherProfile = "HEALTHY_LOW"
	}
	for _, tc := range []struct {
		name, reason string
		mutate       func(*EpisodeClaim)
	}{
		{"seed mismatch (world)", RefuseSeedMismatch, func(c *EpisodeClaim) { c.World.Seed = other.Seed }},
		{"seed mismatch (run)", RefuseSeedMismatch, func(c *EpisodeClaim) { c.RunSeed = other.Seed }},
		{"regime mismatch", RefuseRegimeMismatch, func(c *EpisodeClaim) { c.World.Regime = other.Regime }},
		{"profile mismatch", RefuseProfileMismatch, func(c *EpisodeClaim) { c.World.LoadProfile = otherProfile }},
		{"generation mismatch", RefuseGenerationMismatch, func(c *EpisodeClaim) { g := int64(1); c.Context.CampaignGeneration = &g }},
		{"campaign mismatch", RefuseCampaignMismatch, func(c *EpisodeClaim) { c.Context.CampaignOrigin = "D6_CONTINUOUS_CAMPAIGN_V1" }},
		{"runtime cohort mismatch", RefuseCohortMismatch, func(c *EpisodeClaim) { c.Context.RuntimeCohortID = "kind-arena-day6-8vcpu" }},
		{"campaign authority mismatch", RefuseAuthorityMismatch, func(c *EpisodeClaim) { c.Context.CampaignAuthoritySHA256 = strings.Repeat("0", 64) }},
		{"another episode id", RefuseEpisodeMismatch, func(c *EpisodeClaim) { c.EpisodeID = other.EpisodeID }},
		{"generation config", RefuseGenerationConfig, func(c *EpisodeClaim) { c.World.GenerationConfigVersion = "v3" }},
		{"another build", RefuseGeneratorMismatch, func(c *EpisodeClaim) { c.BuildRevision = strings.Repeat("e", 40) }},
		{"modified build", RefuseGeneratorMismatch, func(c *EpisodeClaim) { c.BuildModified = true }},
		{"world from another generator", RefuseGeneratorMismatch, func(c *EpisodeClaim) { c.World.GeneratorSHA = strings.Repeat("e", 40) }},
		{"another image", RefuseRuntimeMismatch, func(c *EpisodeClaim) { c.World.ArenaImageDigest = "sha256:" + strings.Repeat("cd", 32) }},
		{"another cluster capacity", RefuseRuntimeMismatch, func(c *EpisodeClaim) { c.World.ClusterCPUMilli = 24000 }},
		{"steady traffic instead of the profile", RefuseRuntimeMismatch, func(c *EpisodeClaim) { c.World.LoadProfileTraffic, c.World.SteadyRPS = false, 1 }},
	} {
		c := validClaim(t)
		tc.mutate(&c)
		_, err := VerifyEpisode(c)
		wantRefusal(t, err, tc.reason)
	}
}

func TestQualificationProvenanceIsNeverCampaignSampling(t *testing.T) {
	for _, mode := range []struct {
		sel factory.SelectionMode
		q   factory.QualificationMode
	}{
		{factory.SelectionQualificationTarget, factory.QualificationCanary},
		{factory.SelectionQualificationTarget, factory.QualificationLive},
		{factory.SelectionOperatorPinned, factory.QualificationNone},
	} {
		c := validClaim(t)
		c.Context.SelectionMode, c.Context.QualificationMode = mode.sel, mode.q
		_, err := VerifyEpisode(c)
		wantRefusal(t, err, RefuseNotCampaignSampling)
		// And such a context may not even carry a campaign selection.
		if err := c.Context.Validate(); !errors.Is(err, factory.ErrInvalidCampaignContext) {
			t.Fatalf("%s/%s context with a campaign selection validated: %v", mode.sel, mode.q, err)
		}
	}
	// A canary/qualification selection record relabelled as a freeze.
	record := []byte(`{"schema": "arena.factory.v4-phase0-selection.v1", "candidates": []}` + "\n")
	sum := sha256.Sum256(record)
	_, err := VerifyEpisode(claim(t, writeFreeze(t, record), hex.EncodeToString(sum[:])))
	wantRefusal(t, err, RefuseFreezeInvalid)
	// A freeze relabelled as a qualification selection does not reproduce.
	path, sha := repin(t, func(g *Freeze) { g.QualificationMode = "CANARY" })
	_, err = VerifyEpisode(claim(t, path, sha))
	wantRefusal(t, err, RefuseFreezeNotReproducible)
}

func TestDQCohortAndStaleSelectorAreRefused(t *testing.T) {
	path, sha := repin(t, func(g *Freeze) { g.DatasetQualityContract = "v1" })
	_, err := VerifyEpisode(claim(t, path, sha))
	wantRefusal(t, err, RefuseDQCohortMismatch)

	path, sha = repin(t, func(g *Freeze) { g.SelectorVersion = "arena.factory.campaign-selector.v0" })
	_, err = VerifyEpisode(claim(t, path, sha))
	wantRefusal(t, err, RefuseSelectorStale)

	path, sha = repin(t, func(g *Freeze) { g.SelectorConfigSHA256 = strings.Repeat("1", 64) })
	_, err = VerifyEpisode(claim(t, path, sha))
	wantRefusal(t, err, RefuseSelectorStale)

	path, sha = repin(t, func(g *Freeze) { g.CampaignID = "D6_CONTINUOUS_CAMPAIGN_V1" })
	_, err = VerifyEpisode(claim(t, path, sha))
	wantRefusal(t, err, RefuseSelectorStale)
}

// The selector reads nothing but the generator and writes only new
// read-only files outside protected roots: historical evidence is never
// touched.
func TestSelectorCannotMutateHistoricalEvidence(t *testing.T) {
	historical := t.TempDir()
	sidecar := filepath.Join(historical, "factory-v4-dq", "ep-5e0000fe5e5e5e5e5e5e.json")
	if err := os.MkdirAll(filepath.Dir(sidecar), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sidecar, []byte(`{"dataset_quality_contract":"v1"}`), 0o400); err != nil {
		t.Fatal(err)
	}
	snapshot := func() map[string]string {
		out := map[string]string{}
		_ = filepath.WalkDir(historical, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				raw, _ := os.ReadFile(p)
				s := sha256.Sum256(raw)
				info, _ := d.Info()
				out[p] = hex.EncodeToString(s[:]) + info.Mode().String()
			}

			return err
		})

		return out
	}
	before := snapshot()

	_, raw, sha := frozen(t)
	if _, err := VerifyFreeze(raw, sha); err != nil {
		t.Fatal(err)
	}
	if err := WriteOnce(sidecar, raw); !errors.Is(err, ErrWriteRefused) {
		t.Fatalf("an existing evidence file was overwritten: %v", err)
	}
	if err := WriteOnce(filepath.Join(historical, "factory-v4-dq", "new.json"), raw, historical); !errors.Is(err, ErrWriteRefused) {
		t.Fatalf("a write inside a protected root was allowed: %v", err)
	}
	if err := WriteOnce("relative.json", raw); !errors.Is(err, ErrWriteRefused) {
		t.Fatalf("relative path: %v", err)
	}
	if after := snapshot(); len(after) != len(before) {
		t.Fatalf("historical evidence changed: %v -> %v", before, after)
	} else {
		for p, v := range before {
			if after[p] != v {
				t.Fatalf("historical evidence %s changed", p)
			}
		}
	}

	// A written freeze is read-only and never replaced.
	out := filepath.Join(t.TempDir(), "freeze.json")
	if err := WriteOnce(out, raw); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(out); info.Mode().Perm() != 0o444 {
		t.Fatalf("freeze mode %v", info.Mode())
	}
	if err := WriteOnce(out, []byte("{}")); !errors.Is(err, ErrWriteRefused) {
		t.Fatalf("freeze replaced: %v", err)
	}
	var back Freeze
	if got, _ := os.ReadFile(out); json.Unmarshal(got, &back) != nil || back.Selected.EpisodeID == "" {
		t.Fatal("freeze unreadable after a refused overwrite")
	}
}

// TestEmbeddedFilesAreExactlyTheNamedOnes: every embedded configuration and
// novelty file is named by its lookup table and every name resolves, so a
// renamed or added file cannot be silently unreachable.
func TestEmbeddedFilesAreExactlyTheNamedOnes(t *testing.T) {
	for _, c := range []struct {
		fs interface {
			ReadDir(string) ([]fs.DirEntry, error)
		}
		dir   string
		named map[string]string
	}{{sealedConfigs, "configs", campaignConfigFiles}, {sealedV2, "configs-bounded", boundedConfigFiles}, {sealedV2, "novelty", noveltyFiles}} {
		entries, err := c.fs.ReadDir(c.dir)
		if err != nil {
			t.Fatal(err)
		}
		files := map[string]bool{}
		for _, e := range entries {
			files[e.Name()] = true
		}
		named := map[string]bool{}
		for _, f := range c.named {
			if !files[f] {
				t.Errorf("%s/%s is named but not embedded", c.dir, f)
			}
			named[f] = true
		}
		for f := range files {
			if !named[f] {
				t.Errorf("%s/%s is embedded but no table names it", c.dir, f)
			}
		}
	}
	for recorded := range noveltyFiles {
		if _, err := readNovelty(recorded); err != nil {
			t.Error(err)
		}
	}
	if _, err := readNovelty("historical-worlds.json"); err == nil {
		t.Error("an embedded file name is not a recorded name: it must not resolve")
	}
}
