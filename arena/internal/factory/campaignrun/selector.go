package campaignrun

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/psekashyap/odys/arena/internal/factory/campaign"
)

// PreviewSchema names the offline selection preview. A preview is never an
// authorization; an authorization pins its SHA-256.
const (
	PreviewSchema = "arena.factory.campaign-selection-preview.v1"
	PreviewStatus = "DRY_RUN_PREVIEW_NOT_AUTHORIZATION"
)

// PreviewEntry is one generation of the preview.
type PreviewEntry struct {
	Generation            int64          `json:"generation"`
	Block                 string         `json:"block"`
	Regime                string         `json:"regime"`
	LoadProfile           string         `json:"load_profile"`
	Empty                 bool           `json:"empty"`
	FreezeSHA256          string         `json:"freeze_sha256,omitempty"`
	CandidateID           string         `json:"candidate_id,omitempty"`
	EpisodeID             string         `json:"episode_id,omitempty"`
	Seed                  int64          `json:"seed,omitempty"`
	DrawRank              int            `json:"draw_rank,omitempty"`
	CandidateCount        int            `json:"candidate_count,omitempty"`
	EligibleCount         int            `json:"eligible_count,omitempty"`
	NovelEligibleCount    int            `json:"novel_eligible_count,omitempty"`
	NoveltyScore          float64        `json:"novelty_score,omitempty"`
	NearestDuplicateScore float64        `json:"nearest_duplicate_score,omitempty"`
	NearestWorld          string         `json:"nearest_world,omitempty"`
	NearestWorldSource    string         `json:"nearest_world_source,omitempty"`
	ExactFingerprint      string         `json:"exact_topology_fingerprint,omitempty"`
	NormalizedFingerprint string         `json:"normalized_topology_fingerprint,omitempty"`
	RejectedReasons       map[string]int `json:"rejected_reasons,omitempty"`
}

// Preview is the complete outcome-blind selection sequence.
type Preview struct {
	Schema          string           `json:"schema"`
	Status          string           `json:"status"`
	CampaignID      string           `json:"campaign_id"`
	AuthoritySHA256 string           `json:"campaign_authority_sha256"`
	SelectorVersion string           `json:"selector_version"`
	Runtime         campaign.Runtime `json:"runtime"`
	Through         int64            `json:"through_generation"`
	Generations     []PreviewEntry   `json:"generations"`
}

// BuildPreview derives generations 1..through in one pass. It reads no
// outcome and writes nothing; the freezes are returned for evidence.
func BuildPreview(s campaign.SealedConfigV2, r campaign.Runtime, through int64) (Preview, []*campaign.FreezeV2, error) {
	freezes, _, err := campaign.SelectCampaignV2(s, r, through)
	if err != nil {
		return Preview{}, nil, err
	}
	p := Preview{Schema: PreviewSchema, Status: PreviewStatus, CampaignID: s.Config.CampaignID, AuthoritySHA256: s.SHA256,
		SelectorVersion: campaign.SelectorVersionV2, Runtime: r, Through: through}
	for i, f := range freezes {
		g := int64(i + 1)
		cell, _ := s.Config.CellFor(g)
		e := PreviewEntry{Generation: g, Block: cell.Block, Regime: cell.Regime, LoadProfile: cell.LoadProfile}
		if f == nil {
			e.Empty = true
		} else {
			_, sha, err := f.Encode()
			if err != nil {
				return Preview{}, nil, err
			}
			sel := f.Selected
			e.FreezeSHA256, e.CandidateID, e.EpisodeID, e.Seed, e.DrawRank = sha, sel.CandidateID, sel.EpisodeID, sel.Seed, sel.DrawRank
			e.CandidateCount, e.EligibleCount, e.NovelEligibleCount = f.CandidateCount, f.EligibleCount, f.NovelEligibleCount
			e.NoveltyScore, e.NearestDuplicateScore, e.NearestWorld, e.NearestWorldSource = sel.NoveltyScore, sel.NearestDuplicateScore, sel.NearestWorld, sel.NearestWorldSource
			e.ExactFingerprint, e.NormalizedFingerprint = sel.Fingerprint.ExactTopologyFingerprint, sel.Fingerprint.NormalizedTopologyFingerprint
			e.RejectedReasons = rejectedReasons(*f)
		}
		p.Generations = append(p.Generations, e)
	}

	return p, freezes, nil
}

// ErrPreviewMismatch reports a live freeze that is not the pinned preview's.
var ErrPreviewMismatch = errors.New("campaignrun: freeze differs from the pinned selection preview")

// SealedSelector is the production selector: the sealed v2 selector,
// re-verified, and pinned byte for byte to the authorized preview.
type SealedSelector struct {
	Sealed  campaign.SealedConfigV2
	Runtime campaign.Runtime
	Preview *Preview
}

// Select derives G(g) and checks it against the preview.
func (s SealedSelector) Select(g int64) (campaign.FreezeV2, []byte, string, error) {
	f, err := campaign.SelectV2(s.Sealed, g, s.Runtime)
	if err != nil {
		return campaign.FreezeV2{}, nil, "", err
	}
	raw, sha, err := f.Encode()
	if err != nil {
		return campaign.FreezeV2{}, nil, "", err
	}
	if s.Preview != nil {
		if g < 1 || g > int64(len(s.Preview.Generations)) || s.Preview.Generations[g-1].FreezeSHA256 != sha {
			return campaign.FreezeV2{}, nil, "", fmt.Errorf("%w: G%d freeze %s", ErrPreviewMismatch, g, sha)
		}
	}

	return f, raw, sha, nil
}

// Verify re-derives the freeze from the sealed inputs.
func (s SealedSelector) Verify(raw []byte, sha string) (campaign.FreezeV2, error) {
	return campaign.VerifyFreezeV2Sealed(raw, sha, s.Sealed)
}

// VerifyEpisode is arena-gate's admission check, run before START.
func (s SealedSelector) VerifyEpisode(claim campaign.EpisodeClaim) error {
	_, err := campaign.VerifyEpisodeV2Sealed(claim, s.Sealed)

	return err
}

// PinnedSelector serves a precomputed, verified selection: every freeze
// is the preview's byte for byte and verification is byte equality with
// it. It is used by the offline harness, where re-deriving every freeze
// on every call would only repeat SealedSelector's proven work.
type PinnedSelector struct {
	Sealed  campaign.SealedConfigV2
	Freezes []*campaign.FreezeV2
}

// Select returns the pinned freeze of G(g).
func (p PinnedSelector) Select(g int64) (campaign.FreezeV2, []byte, string, error) {
	if g < 1 || g > int64(len(p.Freezes)) {
		return campaign.FreezeV2{}, nil, "", fmt.Errorf("%w: no pinned G%d", campaign.ErrInvalidSelectionInput, g)
	}
	if p.Freezes[g-1] == nil {
		return campaign.FreezeV2{}, nil, "", campaign.ErrSelectionEmpty
	}
	raw, sha, err := p.Freezes[g-1].Encode()

	return *p.Freezes[g-1], raw, sha, err
}

// Verify accepts exactly a pinned freeze's bytes.
func (p PinnedSelector) Verify(raw []byte, sha string) (campaign.FreezeV2, error) {
	f, err := campaign.DecodeFreezeV2(raw)
	if err != nil {
		return campaign.FreezeV2{}, err
	}
	_, want, wsha, err := p.Select(f.CampaignGeneration)
	if err != nil {
		return campaign.FreezeV2{}, err
	}
	if !bytes.Equal(want, raw) || wsha != sha {
		return campaign.FreezeV2{}, &campaign.Refusal{Reason: campaign.RefuseFreezeNotReproducible, Detail: "freeze is not the pinned selection"}
	}

	return f, nil
}

// VerifyEpisode checks the claim against the pinned freeze exactly as
// arena-gate would (identity checks; the freeze re-derivation is the pin).
func (p PinnedSelector) VerifyEpisode(claim campaign.EpisodeClaim) error {
	g := int64(-1)
	if claim.Context.CampaignGeneration != nil {
		g = *claim.Context.CampaignGeneration
	}
	f, _, _, err := p.Select(g)
	if err != nil {
		return &campaign.Refusal{Reason: campaign.RefuseGenerationMismatch, Detail: err.Error()}
	}
	s := f.Selected
	switch {
	case claim.Context.CampaignOrigin != f.CampaignID:
		return &campaign.Refusal{Reason: campaign.RefuseCampaignMismatch, Detail: claim.Context.CampaignOrigin}
	case claim.Context.RuntimeCohortID != f.RuntimeCohortID:
		return &campaign.Refusal{Reason: campaign.RefuseCohortMismatch, Detail: claim.Context.RuntimeCohortID}
	case claim.Context.CampaignAuthoritySHA256 != f.SelectorConfigSHA256:
		return &campaign.Refusal{Reason: campaign.RefuseAuthorityMismatch, Detail: claim.Context.CampaignAuthoritySHA256}
	case claim.EpisodeID != s.EpisodeID:
		return &campaign.Refusal{Reason: campaign.RefuseEpisodeMismatch, Detail: claim.EpisodeID}
	case claim.RunSeed != s.Seed || claim.World.Seed != s.Seed:
		return &campaign.Refusal{Reason: campaign.RefuseSeedMismatch, Detail: fmt.Sprint(claim.RunSeed)}
	case claim.World.Regime != s.Regime:
		return &campaign.Refusal{Reason: campaign.RefuseRegimeMismatch, Detail: claim.World.Regime}
	case claim.World.LoadProfile != s.LoadProfile:
		return &campaign.Refusal{Reason: campaign.RefuseProfileMismatch, Detail: claim.World.LoadProfile}
	}

	return nil
}
