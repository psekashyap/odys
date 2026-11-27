package campaignrun

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/campaign"
)

// failingSelector wraps the pinned selector and fails one method.
type failingSelector struct {
	PinnedSelector
	verifyErr  error
	episodeErr error
}

func (f failingSelector) Verify(raw []byte, sha string) (campaign.FreezeV2, error) {
	if f.verifyErr != nil {
		return campaign.FreezeV2{}, f.verifyErr
	}

	return f.PinnedSelector.Verify(raw, sha)
}

func (f failingSelector) VerifyEpisode(c campaign.EpisodeClaim) error {
	if f.episodeErr != nil {
		return f.episodeErr
	}

	return f.PinnedSelector.VerifyEpisode(c)
}

func TestSelectorAndAuthorityRules(t *testing.T) {
	s, freezes := fixture(t)
	pinned := PinnedSelector{Sealed: s, Freezes: freezes}
	for name, tc := range map[string]struct {
		sel  Selector
		rule RuleID
	}{
		"H01 verification failure":   {failingSelector{PinnedSelector: pinned, verifyErr: &campaign.Refusal{Reason: campaign.RefuseFreezeNotReproducible, Detail: "x"}}, H01},
		"H04 candidate mismatch":     {failingSelector{PinnedSelector: pinned, episodeErr: &campaign.Refusal{Reason: campaign.RefuseEpisodeMismatch, Detail: "x"}}, H04},
		"H21 cohort at admission":    {failingSelector{PinnedSelector: pinned, episodeErr: &campaign.Refusal{Reason: campaign.RefuseCohortMismatch, Detail: "x"}}, H21},
		"H02 authority at admission": {failingSelector{PinnedSelector: pinned, episodeErr: &campaign.Refusal{Reason: campaign.RefuseAuthorityMismatch, Detail: "x"}}, H02},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.ctl.Selector = tc.sel
			_, err := h.run("PILOT_T", "", HighInclude)
			wantStop(t, err, tc.rule)
			if h.sim.Runs[1] != 0 {
				t.Fatal("an episode ran after a selection-authority failure")
			}
		})
	}
}

func TestEmptySelectionIsH05AndConsumesTheSlotWithoutRetry(t *testing.T) {
	s, freezes := fixture(t)
	empty := append([]*campaign.FreezeV2(nil), freezes...)
	empty[0] = nil
	h := newHarness(t)
	h.ctl.Selector = PinnedSelector{Sealed: s, Freezes: empty}
	_, err := h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, H05)
	if g := h.state().Gen(1); g == nil || !g.Closed || g.StopRule != H05 {
		t.Fatalf("G1 after H05: %+v", g)
	}
	h.resolve(H05, 1)
	h.ctl.Selector = PinnedSelector{Sealed: s, Freezes: empty}
	_, err = h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, T1)
	if h.sim.Runs[1] != 0 || h.sim.Runs[2] != 1 {
		t.Fatalf("runs %v: an empty generation is never retried or substituted", h.sim.Runs)
	}
}

func TestDQSchemaAndNoveltyDisagreementRules(t *testing.T) {
	for name, tc := range map[string]struct {
		out  SimOutcome
		rule RuleID
	}{
		"H20 DQ contract v3":     {SimOutcome{DQContract: "v3"}, H20},
		"H34 near-duplicate DQ":  {SimOutcome{Fitness: "REVIEW", FitnessReasons: []string{"NEAR_DUPLICATE_TOPOLOGY"}}, H34},
		"H34 duplicate topology": {SimOutcome{Fitness: "REVIEW", FitnessReasons: []string{"DUPLICATE_NORMALIZED_TOPOLOGY"}}, H34},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.sim.Outcomes[1] = tc.out
			_, err := h.run("PILOT_T", "", HighInclude)
			wantStop(t, err, tc.rule)
		})
	}
}

func TestAuthorizationBoundaryRules(t *testing.T) {
	h := newHarness(t)
	_, err := h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, T1)
	h.renameLatch()
	// A second, different authorization record for an already authorized
	// block is H31.
	a, _ := authFor(t, "PILOT_T", "", HighInclude)
	_, err = h.ctl.Run(context.Background(), a, "0000000000000000000000000000000000000000000000000000000000000000")
	wantStop(t, err, H31)
	// Mode, preview and authority mismatches are refused before any write.
	for name, mutate := range map[string]func(*Authorization){
		"live authorization in dry run": func(a *Authorization) { a.Mode = ModeLive },
		"other preview":                 func(a *Authorization) { a.SelectionPreviewSHA256 = "x" },
		"other authority":               func(a *Authorization) { a.CampaignAuthoritySHA256 = "x" },
		"no human":                      func(a *Authorization) { a.AuthorizedBy = " " },
		"block bounds widened":          func(a *Authorization) { a.LastGeneration = 3 },
		"unknown HIGH decision":         func(a *Authorization) { a.HighProfileDecision = "SOME" },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			a, sha := authFor(t, "PILOT_T", "", HighInclude)
			mutate(&a)
			if _, err := h.ctl.Run(context.Background(), a, sha); !errors.Is(err, ErrAuthorization) {
				t.Fatalf("want ErrAuthorization, got %v", err)
			}
			if _, err := os.Stat(filepath.Join(h.root, "generations")); err == nil {
				t.Fatal("a generation was touched under a refused authorization")
			}
		})
	}
}

func TestEveryHardStopRuleIsSealedAndClassified(t *testing.T) {
	rules := HardStopRules()
	if len(rules) != 36 {
		t.Fatalf("%d hard-stop rules, the sealed design has 36", len(rules))
	}
	count := map[StopClass]int{}
	for _, r := range rules {
		count[r.Class]++
	}
	if count[ClassAbort] != 20 || count[ClassPause] != 7 || count[ClassReview] != 9 {
		t.Fatalf("class counts %v, design is ABORT 20 / PAUSE 7 / REVIEW 9", count)
	}
}
