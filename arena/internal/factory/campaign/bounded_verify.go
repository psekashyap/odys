package campaign

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"

	"github.com/psekashyap/odys/arena/internal/factory"
)

// v2 refusal reasons (in addition to the shared ones).
const (
	RefuseCellMismatch     = "CAMPAIGN_CELL_MISMATCH"
	RefuseSelectorVersion  = "CAMPAIGN_SELECTOR_VERSION_UNKNOWN"
	RefuseSelectionEmpty   = "CAMPAIGN_SELECTION_EMPTY"
	RefuseSealedConfigFail = "CAMPAIGN_SEALED_CONFIG_INVALID"
)

// v2Loader resolves a campaign's sealed v2 authority (embedded in
// production; tests substitute fixtures through verifyFreezeV2With).
type v2Loader func(campaignID string) (SealedConfigV2, error)

// VerifyFreezeV2 checks that raw is exactly the v2 freeze the sealed
// selector derives: pinned SHA-256, strict canonical encoding, this build's
// contracts and selector version, the embedded authority's SHA-256, and a
// full re-selection (including the re-derived earlier generations) whose
// bytes must be identical.
func VerifyFreezeV2(raw []byte, wantSHA256 string) (FreezeV2, error) {
	return verifyFreezeV2With(raw, wantSHA256, LoadSealedConfigV2)
}

func verifyFreezeV2With(raw []byte, wantSHA256 string, load v2Loader) (FreezeV2, error) {
	f, sealed, err := checkFreezeV2(raw, wantSHA256, load)
	if err != nil {
		return FreezeV2{}, err
	}
	if err := reproduceV2(f, sealed, raw); err != nil {
		return FreezeV2{}, err
	}

	return f, nil
}

func checkFreezeV2(raw []byte, wantSHA256 string, load v2Loader) (FreezeV2, SealedConfigV2, error) {
	sum := sha256.Sum256(raw)
	if !sha256HexRegexp.MatchString(wantSHA256) || hex.EncodeToString(sum[:]) != wantSHA256 {
		return FreezeV2{}, SealedConfigV2{}, refuse(RefuseFreezeTampered, "freeze SHA-256 %s is not the pinned %q", hex.EncodeToString(sum[:]), wantSHA256)
	}
	f, err := DecodeFreezeV2(raw)
	if err != nil {
		return FreezeV2{}, SealedConfigV2{}, refuse(RefuseFreezeInvalid, "%v", err)
	}
	if canonical, _, err := f.Encode(); err != nil || !bytes.Equal(canonical, raw) {
		return FreezeV2{}, SealedConfigV2{}, refuse(RefuseFreezeInvalid, "freeze is not in canonical encoding")
	}
	if f.SelectorVersion != SelectorVersionV2 {
		return FreezeV2{}, SealedConfigV2{}, refuse(RefuseSelectorStale, "freeze selector %q, this verifier is %s", f.SelectorVersion, SelectorVersionV2)
	}
	for _, v := range []struct{ name, got, want string }{
		{"dataset_quality_contract", f.DatasetQualityContract, factory.DatasetQualityContract},
		{"telemetry_completeness_schema", f.TelemetryCompletenessSchema, factory.TelemetryCompletenessSchema},
		{"provenance_schema", f.ProvenanceSchema, factory.ProvenanceSchema},
		{"generation_config_version", f.GenerationConfigVersion, factory.GenerationConfigVersion},
	} {
		if v.got != v.want {
			return FreezeV2{}, SealedConfigV2{}, refuse(RefuseDQCohortMismatch, "freeze %s %q, this build's contract is %s", v.name, v.got, v.want)
		}
	}
	sealed, err := load(f.CampaignID)
	if err != nil {
		return FreezeV2{}, SealedConfigV2{}, refuse(RefuseSealedConfigFail, "%v", err)
	}
	if f.SelectorConfigSHA256 != sealed.SHA256 {
		return FreezeV2{}, SealedConfigV2{}, refuse(RefuseSelectorStale, "freeze selector config %s, this build's sealed authority for %s is %s", f.SelectorConfigSHA256, f.CampaignID, sealed.SHA256)
	}
	if f.RuntimeCohortID != sealed.Config.Cohort.ID {
		return FreezeV2{}, SealedConfigV2{}, refuse(RefuseCohortMismatch, "freeze cohort %q, sealed cohort %q", f.RuntimeCohortID, sealed.Config.Cohort.ID)
	}
	cell, err := sealed.Config.CellFor(f.CampaignGeneration)
	if err != nil || cell != f.Cell {
		return FreezeV2{}, SealedConfigV2{}, refuse(RefuseCellMismatch, "freeze G%d cell %+v is not the sealed cell %+v (%v)", f.CampaignGeneration, f.Cell, cell, err)
	}

	return f, sealed, nil
}

func reproduceV2(f FreezeV2, sealed SealedConfigV2, raw []byte) error {
	again, err := SelectV2(sealed, f.CampaignGeneration, f.Runtime)
	if err != nil {
		return refuse(RefuseFreezeNotReproducible, "re-selection failed: %v", err)
	}
	if b, _, err := again.Encode(); err != nil || !bytes.Equal(b, raw) {
		return refuse(RefuseFreezeNotReproducible, "re-selection from the sealed inputs differs from the freeze (selected %s, freeze says %s)", again.Selected.CandidateID, f.Selected.CandidateID)
	}

	return nil
}

// VerifyEpisodeV2 admits a CAMPAIGN_SAMPLING episode of a v2 campaign only
// when its context pins a freeze VerifyFreezeV2 accepts and the episode is
// exactly that freeze's selected candidate, built by this build.
func VerifyEpisodeV2(claim EpisodeClaim) (FreezeV2, error) {
	return verifyEpisodeV2With(claim, LoadSealedConfigV2)
}

func verifyEpisodeV2With(claim EpisodeClaim, load v2Loader) (FreezeV2, error) {
	ctx := claim.Context
	if ctx.SelectionMode != factory.SelectionCampaignSampling || ctx.QualificationMode != factory.QualificationNone {
		return FreezeV2{}, refuse(RefuseNotCampaignSampling, "selection_mode %s / qualification_mode %s is not a campaign sample", ctx.SelectionMode, ctx.QualificationMode)
	}
	if ctx.CampaignSelection == nil {
		return FreezeV2{}, refuse(RefuseSelectionMissing, "no campaign_selection freeze")
	}
	raw, err := os.ReadFile(ctx.CampaignSelection.FreezePath)
	if err != nil {
		return FreezeV2{}, refuse(RefuseFreezeUnreadable, "%v", err)
	}
	f, sealed, err := checkFreezeV2(raw, ctx.CampaignSelection.FreezeSHA256, load)
	if err != nil {
		return FreezeV2{}, err
	}
	s, w := f.Selected, claim.World
	gen := int64(-1)
	if ctx.CampaignGeneration != nil {
		gen = *ctx.CampaignGeneration
	}
	for _, c := range []struct {
		ok           bool
		reason, what string
		got, want    any
	}{
		{ctx.CampaignOrigin == f.CampaignID && ctx.Program == f.Program, RefuseCampaignMismatch, "campaign", ctx.Program + "/" + ctx.CampaignOrigin, f.Program + "/" + f.CampaignID},
		{gen == f.CampaignGeneration, RefuseGenerationMismatch, "campaign generation", gen, f.CampaignGeneration},
		{ctx.RuntimeCohortID == f.RuntimeCohortID, RefuseCohortMismatch, "runtime cohort", ctx.RuntimeCohortID, f.RuntimeCohortID},
		{ctx.CampaignAuthoritySHA256 == f.SelectorConfigSHA256, RefuseAuthorityMismatch, "campaign authority", ctx.CampaignAuthoritySHA256, f.SelectorConfigSHA256},
		{claim.EpisodeID == s.EpisodeID, RefuseEpisodeMismatch, "episode", claim.EpisodeID, s.EpisodeID},
		{claim.RunSeed == s.Seed && w.Seed == s.Seed, RefuseSeedMismatch, "seed (run/world)", fmt.Sprintf("%d/%d", claim.RunSeed, w.Seed), s.Seed},
		{w.Regime == s.Regime && s.Regime == f.Cell.Regime, RefuseRegimeMismatch, "regime", w.Regime, s.Regime},
		{w.LoadProfile == s.LoadProfile && s.LoadProfile == f.Cell.LoadProfile, RefuseProfileMismatch, "load profile", w.LoadProfile, s.LoadProfile},
		{w.GenerationConfigVersion == f.GenerationConfigVersion && w.WorldSchemaVersion == f.WorldSchemaVersion,
			RefuseGenerationConfig, "generation config / world schema", w.GenerationConfigVersion + "/" + w.WorldSchemaVersion, f.GenerationConfigVersion + "/" + f.WorldSchemaVersion},
		{w.GeneratorSHA == f.Runtime.GeneratorSHA && claim.BuildRevision == f.Runtime.GeneratorSHA && !claim.BuildModified,
			RefuseGeneratorMismatch, "generator (world/build, modified)", fmt.Sprintf("%s/%s,%t", w.GeneratorSHA, claim.BuildRevision, claim.BuildModified), f.Runtime.GeneratorSHA},
	} {
		if !c.ok {
			return FreezeV2{}, refuse(c.reason, "%s %v, the freeze selected %v", c.what, c.got, c.want)
		}
	}
	want := EpisodeWorldV2(sealed.Config, f.Runtime, s.Regime, s.Seed, s.LoadProfile)
	want.EpisodeID = s.EpisodeID
	if w != want {
		return FreezeV2{}, refuse(RefuseRuntimeMismatch, "episode deploy spec %+v is not the selected candidate's %+v", w, want)
	}
	if err := reproduceV2(f, sealed, raw); err != nil {
		return FreezeV2{}, err
	}

	return f, nil
}

// SelectionNotesV2 are the DQ evidence notes recording a verified v2
// selection (the sidecar schema is unchanged).
func SelectionNotesV2(f FreezeV2, freezeSHA256 string) []string {
	return []string{
		fmt.Sprintf("campaign_selection: %s campaign %s generation %d block %s cell %s/%s selected %s (seed %d, draw rank %d, novelty %.6f vs %s %s) from %d novel of %d eligible of %d candidates",
			f.SelectorVersion, f.CampaignID, f.CampaignGeneration, f.Block, f.Cell.Regime, f.Cell.LoadProfile, f.Selected.CandidateID,
			f.Selected.Seed, f.Selected.DrawRank, f.Selected.NoveltyScore, f.Selected.NearestWorldSource, f.Selected.NearestWorld,
			f.NovelEligibleCount, f.EligibleCount, f.CandidateCount),
		"campaign_selection_freeze_sha256=" + freezeSHA256,
		"campaign_selector_config_sha256=" + f.SelectorConfigSHA256,
	}
}

// VerifiedSelection is a selector-version-independent summary of a
// verified campaign sample.
type VerifiedSelection struct {
	SelectorVersion string
	CampaignID      string
	Generation      int64
	CandidateID     string
	EligibleCount   int
	CandidateCount  int
	Notes           []string
}

// VerifyCampaignEpisode dispatches on the pinned freeze's schema: a v1
// freeze is verified by the unchanged v1 VerifyEpisode, a v2 freeze by
// VerifyEpisodeV2. Any other schema is refused; there is no fallback.
func VerifyCampaignEpisode(claim EpisodeClaim) (VerifiedSelection, error) {
	ctx := claim.Context
	if ctx.CampaignSelection == nil {
		return VerifiedSelection{}, refuse(RefuseSelectionMissing, "no campaign_selection freeze")
	}
	raw, err := os.ReadFile(ctx.CampaignSelection.FreezePath)
	if err != nil {
		return VerifiedSelection{}, refuse(RefuseFreezeUnreadable, "%v", err)
	}
	var head struct {
		Schema string `json:"schema"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return VerifiedSelection{}, refuse(RefuseFreezeInvalid, "%v", err)
	}
	switch head.Schema {
	case FreezeSchema:
		f, err := VerifyEpisode(claim)
		if err != nil {
			return VerifiedSelection{}, err
		}

		return VerifiedSelection{SelectorVersion: f.SelectorVersion, CampaignID: f.CampaignID, Generation: f.CampaignGeneration,
			CandidateID: f.Selected.CandidateID, EligibleCount: f.EligibleCount, CandidateCount: f.CandidateCount,
			Notes: SelectionNotes(f, ctx.CampaignSelection.FreezeSHA256)}, nil
	case FreezeSchemaV2:
		f, err := VerifyEpisodeV2(claim)
		if err != nil {
			return VerifiedSelection{}, err
		}

		return VerifiedSelection{SelectorVersion: f.SelectorVersion, CampaignID: f.CampaignID, Generation: f.CampaignGeneration,
			CandidateID: f.Selected.CandidateID, EligibleCount: f.EligibleCount, CandidateCount: f.CandidateCount,
			Notes: SelectionNotesV2(f, ctx.CampaignSelection.FreezeSHA256)}, nil
	default:
		return VerifiedSelection{}, refuse(RefuseSelectorVersion, "freeze schema %q is neither %s nor %s", head.Schema, FreezeSchema, FreezeSchemaV2)
	}
}

// VerifyFreezeV2Sealed is VerifyFreezeV2 against an explicit sealed
// authority (the controller holds the one it was started with).
func VerifyFreezeV2Sealed(raw []byte, wantSHA256 string, sealed SealedConfigV2) (FreezeV2, error) {
	return verifyFreezeV2With(raw, wantSHA256, sealedLoader(sealed))
}

// VerifyEpisodeV2Sealed is VerifyEpisodeV2 against an explicit sealed
// authority.
func VerifyEpisodeV2Sealed(claim EpisodeClaim, sealed SealedConfigV2) (FreezeV2, error) {
	return verifyEpisodeV2With(claim, sealedLoader(sealed))
}

func sealedLoader(sealed SealedConfigV2) v2Loader {
	return func(id string) (SealedConfigV2, error) {
		if id != sealed.Config.CampaignID {
			return SealedConfigV2{}, fmt.Errorf("%w: freeze names campaign %q, the sealed authority is %q", ErrInvalidSelectorConfigV2, id, sealed.Config.CampaignID)
		}

		return sealed, nil
	}
}
