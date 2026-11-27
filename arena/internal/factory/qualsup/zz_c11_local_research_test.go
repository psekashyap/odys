package qualsup

import (
	"os"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// C11: the local-research classification is separate from canonical
// admission; LOCAL_RESEARCH_TRAINABLE needs the controller's withheld
// INCLUDE, the external ELIGIBLE TRAINABLE verdict, Q01 for gated slots
// and local custody; canonical admission stays 0.
func TestC11LocalResearchEligibility(t *testing.T) {
	ok := func(seq int64, gated bool) SlotState {
		s := SlotState{Sequence: seq, Consumed: true, Closed: true, Mode: "HEALTHY", Outcome: "ACCEPTED", OutcomeClass: "REVIEW_CONTINUE",
			Disposition: "TRAINABLE", Eligible: true, Uploaded: true, Reasons: []string{productionrun.LocalResearchWithheld}, LocalResearchWithheld: true}
		if gated {
			s.Mode, s.GateAStarted, s.GateAState, s.Q01Established, s.Q01Outcome = "CONTROLLED_FAULT", true, "QUALIFIED", true, "PASS"
		}
		return s
	}
	cases := map[string]struct {
		s    SlotState
		cust map[string]bool
		want string
	}{
		"healthy, every gate":                       {ok(1, false), nil, LocalResearchTrainable},
		"gated, every gate":                         {ok(2, true), nil, LocalResearchTrainable},
		"gated, supervisor custody":                 {func() SlotState { s := ok(2, true); s.Uploaded = false; return s }(), map[string]bool{"P000002": true}, LocalResearchTrainable},
		"not withheld (some canonical gate failed)": {func() SlotState { s := ok(1, false); s.Reasons, s.LocalResearchWithheld = nil, false; return s }(), nil, LocalResearchNotTrainable},
		"reason without the mark":                   {func() SlotState { s := ok(1, false); s.LocalResearchWithheld = false; return s }(), nil, LocalResearchNotTrainable},
		"gated without Q01":                         {func() SlotState { s := ok(2, true); s.Q01Established = false; return s }(), nil, LocalResearchNotTrainable},
		"not eligible":                              {func() SlotState { s := ok(1, false); s.Eligible = false; return s }(), nil, LocalResearchNotTrainable},
		"no custody":                                {func() SlotState { s := ok(1, false); s.Uploaded = false; return s }(), nil, LocalResearchNotTrainable},
		"stopped":                                   {func() SlotState { s := ok(1, false); s.Outcome = "STOPPED"; return s }(), nil, LocalResearchNotTrainable},
		"canonical INCLUDE is not local":            {func() SlotState { s := ok(1, false); s.OutcomeClass = "INCLUDE"; return s }(), nil, LocalResearchNotTrainable},
	}
	for name, c := range cases {
		e := LocalResearchEligibility(CaseState{Slots: []SlotState{c.s}}, c.cust)
		if len(e.Slots) != 1 || e.Slots[0].Verdict != c.want || e.Schema != LocalResearchEligibilitySchema || e.Canonical != CanonicalNotAdmitted {
			t.Fatalf("%s: %+v", name, e)
		}
	}
	// The scorecard of a local-research campaign: local counts, canonical 0.
	m := Manifest{LocalResearch: &d9live.LocalResearchConfig{Schema: productionrun.LocalResearchSchemaV1, Notice: productionrun.LocalResearchNotice, CustodyRoot: "/x"}}
	sc := BuildScorecard(m, Case{CaseID: "C"}, CaseState{Slots: []SlotState{ok(1, false), ok(2, true)}}, Classification{}, CleanupRecord{}, nil)
	if !sc.LocalResearch || sc.LocalResearchTrainable != 2 || sc.ScientificAdmitted != 0 {
		t.Fatalf("scorecard %+v", sc)
	}
	if c := BuildScorecard(Manifest{}, Case{CaseID: "C"}, CaseState{Slots: []SlotState{ok(1, false)}}, Classification{}, CleanupRecord{}, nil); c.LocalResearch || c.LocalResearchTrainable != 0 {
		t.Fatalf("a canonical scorecard counted local research: %+v", c)
	}
}

// The manifest's mode: local research replaces the custody commands (and
// needs its exact block); a canonical manifest may not use the local
// principals.
func TestC11ManifestLocalResearchMode(t *testing.T) {
	base := testManifest(t, t.TempDir(), "C-1")
	if err := base.Validate(); err != nil {
		t.Fatalf("canonical fixture: %v", err)
	}
	local := base
	local.LocalResearch = &d9live.LocalResearchConfig{Schema: productionrun.LocalResearchSchemaV1, Notice: productionrun.LocalResearchNotice, CustodyRoot: "/srv/local-custody"}
	local.Custody.Uploader, local.Custody.Reader = d9live.CommandSpec{}, d9live.CommandSpec{}
	if err := local.Validate(); err != nil {
		t.Fatalf("local-research manifest: %v", err)
	}
	for name, edit := range map[string]func(*Manifest){
		"local with custody commands": func(m *Manifest) { m.Custody.Uploader = base.Custody.Uploader },
		"local, notice paraphrased":   func(m *Manifest) { l := *m.LocalResearch; l.Notice = "local"; m.LocalResearch = &l },
		"local, relative root":        func(m *Manifest) { l := *m.LocalResearch; l.CustodyRoot = "custody"; m.LocalResearch = &l },
	} {
		m := local
		edit(&m)
		if m.Validate() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	canon := base
	canon.Custody.Uploader.Principal = productionrun.LocalUploaderPrincipal
	if canon.Validate() == nil {
		t.Fatal("a canonical manifest with the local-research principal accepted")
	}
}

// NewLive checks the local custody root (C11 review MINOR-2).
func TestC11NewLiveChecksTheLocalCustodyRoot(t *testing.T) {
	m := testManifest(t, t.TempDir(), "C-1")
	root := t.TempDir()
	_ = os.Chmod(root, 0o700)
	m.LocalResearch = &d9live.LocalResearchConfig{Schema: productionrun.LocalResearchSchemaV1, Notice: productionrun.LocalResearchNotice, CustodyRoot: root}
	m.Custody.Uploader, m.Custody.Reader = d9live.CommandSpec{}, d9live.CommandSpec{}
	if _, err := NewLive(m, nil); err != nil {
		t.Fatalf("a 0700 custody root was refused: %v", err)
	}
	_ = os.Chmod(root, 0o755)
	if _, err := NewLive(m, nil); err == nil {
		t.Fatal("a 0755 custody root was accepted")
	}
}
