package campaignrun

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/campaign"
)

// AuthorizationSchema names a human authorization record.
const AuthorizationSchema = "arena.factory.campaign-authorization.v1"

// HIGH class decisions (the only permitted schedule deviation).
const (
	HighInclude          = "INCLUDE"
	HighSkipAllRemaining = "SKIP_ALL_REMAINING"
)

// ErrAuthorization reports an unusable or out-of-boundary authorization.
var ErrAuthorization = errors.New("campaignrun: authorization refused")

// Authorization is one human authorization record for one block. It is
// written by a human, never by the controller, and pinned by SHA-256.
type Authorization struct {
	Schema                  string    `json:"schema"`
	Mode                    string    `json:"mode"`
	CampaignID              string    `json:"campaign_id"`
	CampaignAuthoritySHA256 string    `json:"campaign_authority_sha256"`
	SelectionPreviewSHA256  string    `json:"selection_preview_sha256"`
	Block                   string    `json:"block"`
	FirstGeneration         int64     `json:"first_generation"`
	LastGeneration          int64     `json:"last_generation"`
	AuthorizedBy            string    `json:"authorized_by"`
	AuthorizedAt            time.Time `json:"authorized_at"`
	HighProfileDecision     string    `json:"high_profile_decision"`
	PilotReviewRef          string    `json:"pilot_review_ref,omitempty"`
	ExtensionJustification  []string  `json:"extension_justification,omitempty"`
}

// LoadAuthorization reads a pinned authorization record strictly.
func LoadAuthorization(path, wantSHA256 string) (Authorization, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Authorization{}, "", fmt.Errorf("%w: %v", ErrAuthorization, err)
	}
	sum := sha256.Sum256(raw)
	got := hex.EncodeToString(sum[:])
	if got != wantSHA256 {
		return Authorization{}, "", fmt.Errorf("%w: authorization sha256 %s, pinned %s", ErrAuthorization, got, wantSHA256)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var a Authorization
	if err := dec.Decode(&a); err != nil {
		return Authorization{}, "", fmt.Errorf("%w: %v", ErrAuthorization, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Authorization{}, "", fmt.Errorf("%w: trailing data", ErrAuthorization)
	}

	return a, got, nil
}

// Validate checks an authorization against the sealed authority, the
// pinned preview, the controller mode and the ledger-derived state.
func (a Authorization) Validate(s campaign.SealedConfigV2, previewSHA256, mode string, st *State) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrAuthorization, fmt.Sprintf(format, args...))
	}
	c := s.Config
	if a.Schema != AuthorizationSchema || a.Mode != mode {
		return bad("schema %q / mode %q (controller mode %s)", a.Schema, a.Mode, mode)
	}
	if a.CampaignID != c.CampaignID || a.CampaignAuthoritySHA256 != s.SHA256 {
		return bad("authorization is for %s/%s, the sealed authority is %s/%s", a.CampaignID, a.CampaignAuthoritySHA256, c.CampaignID, s.SHA256)
	}
	if a.SelectionPreviewSHA256 == "" || a.SelectionPreviewSHA256 != previewSHA256 {
		return bad("selection preview %q is not the pinned preview %q", a.SelectionPreviewSHA256, previewSHA256)
	}
	if strings.TrimSpace(a.AuthorizedBy) == "" || a.AuthorizedAt.IsZero() {
		return bad("an authorization names the human who authorized it and when")
	}
	blk, ok := c.BlockNamed(a.Block)
	if !ok || a.FirstGeneration != blk.FirstGeneration || a.LastGeneration != blk.LastGeneration {
		return bad("block %q G%d-G%d is not a sealed block", a.Block, a.FirstGeneration, a.LastGeneration)
	}
	if a.HighProfileDecision != HighInclude && a.HighProfileDecision != HighSkipAllRemaining {
		return bad("high_profile_decision %q", a.HighProfileDecision)
	}
	if st.Aborted {
		return bad("the campaign is ABORTED (%s); it never resumes under this authority", st.AbortStop.Rule)
	}
	// Every earlier block must be fully closed and its review gate passed.
	for _, prev := range c.Blocks {
		if prev.LastGeneration >= blk.FirstGeneration {
			break
		}
		for g := prev.FirstGeneration; g <= prev.LastGeneration; g++ {
			if gs := st.Gen(g); gs == nil || !gs.Closed {
				return bad("block %s needs every G%d-G%d of %s closed (G%d is not)", a.Block, prev.FirstGeneration, prev.LastGeneration, prev.Name, g)
			}
		}
		if prev.HumanReviewGateAfter && strings.TrimSpace(a.PilotReviewRef) == "" {
			return bad("block %s follows the %s human review gate: pilot_review_ref is required", a.Block, prev.Name)
		}
	}
	if blk.Kind == campaign.BlockKindExtension {
		cells, err := ExtensionEligibility(s, st)
		if err != nil {
			return bad("%v", err)
		}
		if len(a.ExtensionJustification) == 0 || strings.Join(a.ExtensionJustification, ",") != strings.Join(cells, ",") {
			return bad("extension_justification %v must name exactly the deficient cells %v", a.ExtensionJustification, cells)
		}
	} else if len(a.ExtensionJustification) != 0 {
		return bad("extension_justification is only for the EXTENSION block")
	}

	return nil
}

// ExtensionEligibility returns the required cells that justify the
// extension block, or an error when the sealed extension rule is not met:
// every primary generation closed, no ABORT, and at least one required
// cell below required_cell_include_min with at least one slot lost to an
// infrastructure rule (H24/H25/H27). It is never satisfied automatically.
func ExtensionEligibility(s campaign.SealedConfigV2, st *State) ([]string, error) {
	c := s.Config
	rule := c.Controller.Extension
	if st.Aborted {
		return nil, errors.New("campaign aborted")
	}
	infra := map[RuleID]bool{}
	for _, r := range rule.InfrastructureRules {
		infra[RuleID(r)] = true
	}
	include, lost := map[string]int{}, map[string]int{}
	for g := int64(1); g <= int64(c.Bounds.TargetEpisodes); g++ {
		gs := st.Gen(g)
		if gs == nil || !gs.Closed {
			return nil, fmt.Errorf("primary generation G%d is not closed", g)
		}
		cell, _ := c.CellFor(g)
		key := cell.Regime + "/" + cell.LoadProfile
		if !c.IsRequiredProfile(cell.LoadProfile) {
			continue
		}
		if gs.Outcome == OutcomeAccepted && gs.Fitness == "INCLUDE" {
			include[key]++
		}
		if gs.Outcome == OutcomeStopped && infra[gs.StopRule] {
			lost[key]++
		}
	}
	var cells []string
	seen := map[string]bool{}
	for g := int64(1); g <= int64(c.Bounds.TargetEpisodes); g++ {
		cell, _ := c.CellFor(g)
		key := cell.Regime + "/" + cell.LoadProfile
		if seen[key] || !c.IsRequiredProfile(cell.LoadProfile) {
			continue
		}
		seen[key] = true
		if include[key] < rule.RequiredCellIncludeMin && lost[key] > 0 {
			cells = append(cells, key)
		}
	}
	if len(cells) == 0 {
		return nil, errors.New("no required cell is below its minimum because of infrastructure-failed slots")
	}

	return cells, nil
}
