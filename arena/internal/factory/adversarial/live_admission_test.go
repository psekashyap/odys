// LW-2 controls for the pilot scientific admission repair (dq_v4 and the
// launcher-v2 episode producer). AUTHORED BY THE LW-2 IMPLEMENTER (COORD),
// not by the independent A7 agent: they are negative controls in the A7
// format, to be reviewed by a non-author. Black-box: only exported d9live,
// d9livetest and externaldq API, and the REAL dq_v4 / dq_v3 tool outputs
// recorded in externaldq/testdata (Day 8 content in the Day 9 stage
// layout). A positive control here proves interface compatibility, not live
// scientific validity.

package adversarial

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
)

const (
	lw2Fixtures = "../externaldq/testdata"
	lw2V4Tools  = "../../../../tools/data-quality/v4"
	lw2V3Tools  = "../../../../tools/data-quality/v3"
)

// lw2Outputs copies one recorded tool-output pair to a temp dir.
func lw2Outputs(t *testing.T, name string) (string, string) {
	t.Helper()
	d := t.TempDir()
	for _, f := range []string{"dq.json", "eligibility.json"} {
		raw, err := os.ReadFile(filepath.Join(lw2Fixtures, name, f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, f), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return filepath.Join(d, "dq.json"), filepath.Join(d, "eligibility.json")
}

func lw2Input(a externaldq.Authority, tools, dq, el string, x externaldq.Expectation) externaldq.Input {
	return externaldq.Input{Authority: a, ToolPaths: map[externaldq.Tool]string{
		externaldq.ToolDQ: filepath.Join(tools, a.FileNames[externaldq.ToolDQ]), externaldq.ToolEligibility: filepath.Join(tools, a.FileNames[externaldq.ToolEligibility]),
		externaldq.ToolCorpusBuild: filepath.Join(tools, a.FileNames[externaldq.ToolCorpusBuild])},
		DQOutputPath: dq, EligibilityOutputPath: el, Expect: x, InternalDisposition: externaldq.InternalTrainable}
}

// The recorded Day 8 S1-H0 identities, the Day 9 healthy contract E1 and
// the custody seal of its Day 9 layout (externaldq/testdata/PROVENANCE.txt).
func lw2HealthyExpect() externaldq.Expectation {
	return externaldq.Expectation{EpisodeID: "d8c2-e9968cbcb5b0", WorldBundleSHA256: "767aa913eda50322c71bc7d5a6e64a63307959dd55d2062f4adda447af18eeb2",
		SourceRevision: "4cb1e7583dfc34bf47c14712473e0c627dc2b6da", GateSHA256: "b630a7197448a4c11fbde0a1246f70e68f2ad258899d7667b129ec469b51b1ea",
		ImageDigest: "sha256:26579359ba953d5d56c4127aae4737d19214c11709ae75bf2bd345d97696cd11", ClusterUID: "5e5e0006-0000-4000-8000-5e5e00000006",
		StageSealSHA256: "d65379452ff27efc1a11dd3e8ef4ae4975a1989876a4497b01494251d0311160", Scenario: "E1"}
}

// lw2Measured is a with its tool files in dir measured (our own tool source
// is measured, never pinned in source: Rule 6).
func lw2Measured(t *testing.T, a externaldq.Authority, dir string) externaldq.Authority {
	t.Helper()
	m, err := externaldq.MeasureTools(a, dir)
	if err != nil {
		t.Fatal(err)
	}

	return m
}

func lw2Authoritative(a externaldq.Authority) externaldq.Authority {
	a.Status = externaldq.StatusAuthoritative

	return a
}

func TestLiveAuthorityRefusals(t *testing.T) {
	cases := []struct {
		id, expect, check string
		edit              func(*d9livetest.Fixture)
	}{
		{"LW2-01", "dq_v3 (refuses every D9 healthy slot, no scenario binding) is not selectable", "run_config", func(f *d9livetest.Fixture) {
			f.Cfg.DQ.Authority, f.Cfg.DQ.ToolDir = d9live.DQAuthorityV3, filepath.Join(f.Repo, "tools", "data-quality", "v3")
		}},
		{"LW2-02", "the v3 tool files under the v4 authority refuse", "dq_authority", func(f *d9livetest.Fixture) {
			f.Cfg.DQ.ToolDir = filepath.Join(f.Repo, "tools", "data-quality", "v3")
		}},
		{"LW2-03", "a stage toolchain without the launcher refuses", "run_config", func(f *d9livetest.Fixture) {
			delete(f.Cfg.Stage.Tools, d9live.ToolLaunchV2)
		}},
		{"LW2-04", "a launcher other than launch_v2.py refuses", "stage_toolchain", func(f *d9livetest.Fixture) {
			f.Cfg.Stage.Tools[d9live.ToolLaunchV2] = f.Cfg.Stage.Tools[d9live.ToolRunner]
		}},
	}
	for _, c := range cases {
		ok, obs := lw1Refused(t, d9live.ScopeCheck, c.check, c.edit)
		mustPass(t, c.id, c.expect, obs, ok)
	}
}

func TestLiveScenarioBinding(t *testing.T) {
	v4 := lw2Measured(t, externaldq.AuthorityV4Proposed(), lw2V4Tools)
	d := t.TempDir()
	inv := externaldq.Invocation{Python: "/usr/bin/python3", ToolDir: "/tools", Authority: v4, Stage: "P000001", StageDir: filepath.Join(d, "stage"),
		Kind: "healthy", SealFile: filepath.Join(d, "SEAL"), Expect: lw2HealthyExpect(), OutDir: filepath.Join(d, "out")}
	inv.Expect.Scenario = ""
	_, err1 := externaldq.Plan(inv)
	inv.Kind, inv.ExpectActuator = "fault", "F-SERVICE-LATENCY"
	_, err2 := externaldq.Plan(inv)
	mustPass(t, "LW2-05", "a v4 arm-kind invocation without the slot's contract scenario is refused before any tool runs", strings.TrimSpace(errString(err1)+" | "+errString(err2)),
		err1 != nil && err2 != nil)

	dq, el := lw2Outputs(t, "v4-D9-S1-H0-healthy-E1")
	x := lw2HealthyExpect()
	pos := externaldq.Evaluate(lw2Input(lw2Authoritative(v4), lw2V4Tools, dq, el, x))
	prop := externaldq.Evaluate(lw2Input(v4, lw2V4Tools, dq, el, x))
	x.Scenario = "E2"
	other := externaldq.Evaluate(lw2Input(lw2Authoritative(v4), lw2V4Tools, dq, el, x))
	x.Scenario = ""
	none := externaldq.Evaluate(lw2Input(lw2Authoritative(v4), lw2V4Tools, dq, el, x))
	mustPass(t, "LW2-06", "the real v4 verdict on the Day 9 healthy stage is ELIGIBLE only once adopted (PROPOSED: X02), and only for its contract scenario (other/none: X01)",
		"adopted="+pos.RuleID+" proposed="+prop.RuleID+" other="+other.RuleID+" none="+none.RuleID,
		pos.Eligible && pos.RuleID == "" && !prop.Eligible && prop.RuleID == externaldq.RuleX02 && !other.Eligible && other.RuleID == externaldq.RuleX01 &&
			!none.Eligible && none.RuleID == externaldq.RuleX01)

	dq3, el3 := lw2Outputs(t, "v3-D9-S1-H0-healthy-E1")
	x = lw2HealthyExpect()
	x.Scenario = ""
	v3 := externaldq.Evaluate(lw2Input(lw2Authoritative(lw2Measured(t, externaldq.AuthorityV3Proposed(), lw2V3Tools)), lw2V3Tools, dq3, el3, x))
	mix := externaldq.Evaluate(lw2Input(lw2Authoritative(v4), lw2V4Tools, dq3, el3, lw2HealthyExpect()))
	mustPass(t, "LW2-07", "the LW-2 defect stays visible: the real v3 verdict on the Day 9 healthy stage is INELIGIBLE, and v3 outputs never pass under the measured v4 tools (X02)",
		"v3="+v3.ExternalVerdict+" mix="+mix.RuleID, !v3.Eligible && v3.ExternalVerdict == externaldq.ExternalIneligible && !mix.Eligible && mix.RuleID == externaldq.RuleX02)
}
