package campaign

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// ErrInvalidFreeze reports a freeze that does not decode as one.
var ErrInvalidFreeze = errors.New("campaign: invalid selection freeze")

// ErrCampaignSampleRefused is wrapped by every Refusal.
var ErrCampaignSampleRefused = errors.New("campaign: campaign sample refused")

// Refusal reasons: machine-readable, one per failed check. There is no
// fallback: any refusal stops the run before it touches a cluster.
const (
	RefuseNotCampaignSampling   = "NOT_CAMPAIGN_SAMPLING"
	RefuseSelectionMissing      = "CAMPAIGN_SELECTION_MISSING"
	RefuseFreezeUnreadable      = "CAMPAIGN_FREEZE_UNREADABLE"
	RefuseFreezeTampered        = "CAMPAIGN_FREEZE_TAMPERED"
	RefuseFreezeInvalid         = "CAMPAIGN_FREEZE_INVALID"
	RefuseDQCohortMismatch      = "DQ_COHORT_MISMATCH"
	RefuseSelectorStale         = "CAMPAIGN_SELECTOR_AUTHORITY_STALE"
	RefuseFreezeNotReproducible = "CAMPAIGN_FREEZE_NOT_REPRODUCIBLE"
	RefuseCampaignMismatch      = "CAMPAIGN_MISMATCH"
	RefuseGenerationMismatch    = "CAMPAIGN_GENERATION_MISMATCH"
	RefuseCohortMismatch        = "RUNTIME_COHORT_MISMATCH"
	RefuseAuthorityMismatch     = "CAMPAIGN_AUTHORITY_MISMATCH"
	RefuseEpisodeMismatch       = "EPISODE_MISMATCH"
	RefuseSeedMismatch          = "SEED_MISMATCH"
	RefuseRegimeMismatch        = "REGIME_MISMATCH"
	RefuseProfileMismatch       = "LOAD_PROFILE_MISMATCH"
	RefuseGenerationConfig      = "GENERATION_CONFIG_MISMATCH"
	RefuseGeneratorMismatch     = "GENERATOR_MISMATCH"
	RefuseRuntimeMismatch       = "RUNTIME_DEPLOYMENT_MISMATCH"
)

// Refusal is a refused campaign sample.
type Refusal struct {
	Reason string
	Detail string
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("campaign sample refused: %s: %s", r.Reason, r.Detail)
}

// Unwrap makes every Refusal an ErrCampaignSampleRefused.
func (r *Refusal) Unwrap() error { return ErrCampaignSampleRefused }

func refuse(reason, format string, args ...any) error {
	return &Refusal{Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// VerifyFreeze checks that raw is exactly the freeze the sealed selector
// derives from its own recorded inputs: the pinned SHA-256, the strict and
// canonical encoding, this build's DQ cohort and selector version, the
// embedded configuration of its campaign, and a full re-selection whose
// bytes must be identical. A hand-written or hand-edited freeze, even one
// re-hashed and re-pinned, fails the re-selection.
func VerifyFreeze(raw []byte, wantSHA256 string) (Freeze, error) {
	f, sealed, err := checkFreeze(raw, wantSHA256)
	if err != nil {
		return Freeze{}, err
	}

	if err := reproduce(f, sealed, raw); err != nil {
		return Freeze{}, err
	}

	return f, nil
}

// checkFreeze is every VerifyFreeze check but the re-selection.
func checkFreeze(raw []byte, wantSHA256 string) (Freeze, SealedConfig, error) {
	sum := sha256.Sum256(raw)
	if !sha256HexRegexp.MatchString(wantSHA256) || hex.EncodeToString(sum[:]) != wantSHA256 {
		return Freeze{}, SealedConfig{}, refuse(RefuseFreezeTampered, "freeze SHA-256 %s is not the pinned %q", hex.EncodeToString(sum[:]), wantSHA256)
	}
	f, err := DecodeFreeze(raw)
	if err != nil {
		return Freeze{}, SealedConfig{}, refuse(RefuseFreezeInvalid, "%v", err)
	}
	if canonical, _, err := f.Encode(); err != nil || !bytes.Equal(canonical, raw) {
		return Freeze{}, SealedConfig{}, refuse(RefuseFreezeInvalid, "freeze is not in canonical encoding")
	}
	if f.DatasetQualityContract != factory.DatasetQualityContract {
		return Freeze{}, SealedConfig{}, refuse(RefuseDQCohortMismatch, "freeze DQ contract %q, this build's cohort is %s", f.DatasetQualityContract, factory.DatasetQualityContract)
	}
	if f.SelectorVersion != SelectorVersion {
		return Freeze{}, SealedConfig{}, refuse(RefuseSelectorStale, "freeze selector %q, this build's selector is %s", f.SelectorVersion, SelectorVersion)
	}
	sealed, err := LoadSealedConfig(f.CampaignID)
	if err != nil {
		return Freeze{}, SealedConfig{}, refuse(RefuseSelectorStale, "%v", err)
	}
	if f.SelectorConfigSHA256 != sealed.SHA256 {
		return Freeze{}, SealedConfig{}, refuse(RefuseSelectorStale, "freeze selector config %s, this build's sealed config for %s is %s", f.SelectorConfigSHA256, f.CampaignID, sealed.SHA256)
	}

	return f, sealed, nil
}

// reproduce re-runs the selection from the freeze's recorded inputs and
// requires identical bytes.
func reproduce(f Freeze, sealed SealedConfig, raw []byte) error {
	again, err := Select(sealed, f.CampaignGeneration, f.Runtime)
	if err != nil {
		return refuse(RefuseFreezeNotReproducible, "re-selection failed: %v", err)
	}
	if b, _, err := again.Encode(); err != nil || !bytes.Equal(b, raw) {
		return refuse(RefuseFreezeNotReproducible, "re-selection from the sealed inputs differs from the freeze (selected %s, freeze says %s)", again.Selected.CandidateID, f.Selected.CandidateID)
	}

	return nil
}

// EpisodeClaim is what a CAMPAIGN_SAMPLING run asks to execute.
type EpisodeClaim struct {
	Context   factory.CampaignContext
	EpisodeID string
	// RunSeed is the episode seed the run was invoked with.
	RunSeed int64
	// World is the deploy spec of the targets file's episode world.
	World liveworld.EpisodeSpec
	// BuildRevision/BuildModified are the running binary's vcs stamp.
	BuildRevision string
	BuildModified bool
}

// VerifyEpisode admits a CAMPAIGN_SAMPLING episode only when its context
// pins a freeze that VerifyFreeze accepts and the episode is exactly the
// freeze's selected candidate, built by this build. It reads only the
// pinned freeze file. The cheap identity checks run before the
// re-selection.
func VerifyEpisode(claim EpisodeClaim) (Freeze, error) {
	ctx := claim.Context
	if ctx.SelectionMode != factory.SelectionCampaignSampling || ctx.QualificationMode != factory.QualificationNone {
		return Freeze{}, refuse(RefuseNotCampaignSampling, "selection_mode %s / qualification_mode %s is not a campaign sample", ctx.SelectionMode, ctx.QualificationMode)
	}
	if ctx.CampaignSelection == nil {
		return Freeze{}, refuse(RefuseSelectionMissing, "no campaign_selection freeze")
	}
	raw, err := os.ReadFile(ctx.CampaignSelection.FreezePath)
	if err != nil {
		return Freeze{}, refuse(RefuseFreezeUnreadable, "%v", err)
	}
	f, sealed, err := checkFreeze(raw, ctx.CampaignSelection.FreezeSHA256)
	if err != nil {
		return Freeze{}, err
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
		{w.Regime == s.Regime, RefuseRegimeMismatch, "regime", w.Regime, s.Regime},
		{w.LoadProfile == s.LoadProfile, RefuseProfileMismatch, "load profile", w.LoadProfile, s.LoadProfile},
		{w.GenerationConfigVersion == f.GenerationConfigVersion && w.WorldSchemaVersion == f.WorldSchemaVersion,
			RefuseGenerationConfig, "generation config / world schema", w.GenerationConfigVersion + "/" + w.WorldSchemaVersion, f.GenerationConfigVersion + "/" + f.WorldSchemaVersion},
		{w.GeneratorSHA == f.Runtime.GeneratorSHA && claim.BuildRevision == f.Runtime.GeneratorSHA && !claim.BuildModified,
			RefuseGeneratorMismatch, "generator (world/build, modified)", fmt.Sprintf("%s/%s,%t", w.GeneratorSHA, claim.BuildRevision, claim.BuildModified), f.Runtime.GeneratorSHA},
	} {
		if !c.ok {
			return Freeze{}, refuse(c.reason, "%s %v, the freeze selected %v", c.what, c.got, c.want)
		}
	}
	// The deploy spec must be exactly the selected candidate's: the same
	// image and cohort capacity the eligibility was judged against.
	want := EpisodeWorld(SelectorConfig{
		WorldSchemaVersion: f.WorldSchemaVersion, GenerationConfigVersion: f.GenerationConfigVersion, Deployment: f.Deployment,
	}, f.Runtime, s.Regime, s.Seed, s.LoadProfile)
	want.EpisodeID = s.EpisodeID
	if w != want {
		return Freeze{}, refuse(RefuseRuntimeMismatch, "episode deploy spec %+v is not the selected candidate's %+v", w, want)
	}
	// Last, and only for an episode that is the freeze's selection: the
	// freeze must be the selector's own output.
	if err := reproduce(f, sealed, raw); err != nil {
		return Freeze{}, err
	}

	return f, nil
}

// SelectionNotes are the DQ evidence notes recording a verified selection.
func SelectionNotes(f Freeze, freezeSHA256 string) []string {
	return []string{
		fmt.Sprintf("campaign_selection: %s campaign %s generation %d selected %s (%s %s seed %d) from %d eligible of %d candidates",
			f.SelectorVersion, f.CampaignID, f.CampaignGeneration, f.Selected.CandidateID, f.Selected.Regime, f.Selected.LoadProfile,
			f.Selected.Seed, f.EligibleCount, f.CandidateCount),
		"campaign_selection_freeze_sha256=" + freezeSHA256,
		"campaign_selector_config_sha256=" + f.SelectorConfigSHA256,
	}
}
