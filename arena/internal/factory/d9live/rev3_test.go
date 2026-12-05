package d9live_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// B-AUTH-1: a revision-3 (case-partitioned) pilot authority with a human
// pre-registered budget builds, and the controller derives under the case
// selector.
func TestRev3PilotAuthorityBuilds(t *testing.T) {
	f := d9livetest.New(t)
	f.UsePilot("rev3-case-1.json", d9livetest.CasePilotRaw(t, d9livetest.PreregisteredPilotRaw(t, true), "nf-case-1", 1, 3))
	f.Save()
	b, err := build(t, f, d9live.ScopeCheck)
	if err != nil {
		t.Fatalf("build: %v\n%+v", err, b.Report.Checks)
	}
	checkStatus(t, b, "pilot_authority", "PASS")
	checkStatus(t, b, "controller_d9_preflight", "PASS") // budget pre-registered
	if b.Report.Verdict != "PASS" {
		t.Fatalf("verdict %s", b.Report.Verdict)
	}
	a := b.Controller.Cfg.D9.Pilot.Authority
	if a.AuthorityRevision != production.PilotAuthorityRevisionCasePartitioned || a.Selector() != production.PilotCaseSelectorVersion {
		t.Fatalf("controller pilot revision %d selector %s", a.AuthorityRevision, a.Selector())
	}
}

// Revision 3 keeps every revision-2 refusal (UNSET budget, another
// cluster) and adds the exact cohort binding (context, node names).
func TestRev3PilotAuthorityRefusals(t *testing.T) {
	cases := []struct {
		name  string
		set   bool
		edit  func(f *d9livetest.Fixture)
		check string
		why   string
	}{
		{"UNSET slot budget (no human pre-registration)", false, func(*d9livetest.Fixture) {}, "slot_budget", "UNSET_PENDING_HUMAN_PREREGISTRATION"},
		{"named cluster is not the authority's cohort", true, func(f *d9livetest.Fixture) {
			f.Cfg.Environment.ClusterUID = "00000000-0000-0000-0000-000000000000"
		}, "pilot_authority", "is not the named environment 00000000"},
		{"named kube context is not the authority's", true, func(f *d9livetest.Fixture) {
			f.Cfg.Environment.KubeContext, f.Cfg.Host.KubeContext = "kind-arena-day9", "kind-arena-day9"
		}, "pilot_authority", "is not the named environment kind-arena-day9"},
		{"host probe nodes are not the authority's", true, func(f *d9livetest.Fixture) {
			f.Cfg.Host.Nodes = []string{"arena-day6-control-plane", "arena-day6-worker", "arena-day6-worker3"}
		}, "pilot_authority", "are not the host probe's nodes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := d9livetest.New(t)
			f.UsePilot("rev3.json", d9livetest.CasePilotRaw(t, d9livetest.PreregisteredPilotRaw(t, tc.set), "nf-case-0", 0, 2))
			tc.edit(f)
			f.Save()
			b, err := build(t, f, d9live.ScopeCheck)
			if !errors.Is(err, d9live.ErrRefused) || b.Report.Verdict != "REFUSED" {
				t.Fatalf("not refused: %v %+v", err, b.Report)
			}
			if c := checkStatus(t, b, tc.check, "REFUSED"); !strings.Contains(c.Detail, tc.why) {
				t.Fatalf("refused for another reason: %s", c.Detail)
			}
		})
	}
}

// Revision 2 is checked exactly as before: by cluster UID only (the
// revision-3 context/node binding does not apply to it).
func TestRev2PilotAuthorityBindingUnchanged(t *testing.T) {
	f := d9livetest.New(t)
	f.Cfg.Host.Nodes = []string{"arena-day6-control-plane", "arena-day6-worker", "arena-day6-worker3"}
	f.Save()
	b, _ := build(t, f, d9live.ScopeCheck)
	checkStatus(t, b, "pilot_authority", "PASS")
}

// The UNSIGNED kind-arena-day9 revision-3 proposal: refused as written, and
// once its notices are stripped its UNSET budget still refuses live use.
func TestRev3ProposalRefusesLiveUse(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(d9livetest.RepoRoot(t), "arena", "internal", "factory", "production", "testdata", "pilot-authority-rev3.proposed.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := production.DecodePilot(raw, production.EmbeddedNovelty); err == nil {
		t.Fatal("the UNSIGNED proposal decoded")
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	for k := range m {
		if strings.HasPrefix(k, "_") {
			delete(m, k)
		}
	}
	stripped, _ := json.Marshal(m)
	p, err := production.DecodePilot(stripped, production.EmbeddedNovelty)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := productionrun.SealedBudget(p.Authority, productionrun.PilotView(p).Authority.Controller.Disk); err == nil {
		t.Fatal("the proposal's UNSET slot budget was accepted for live use")
	}
}
