// Package externaldq turns the outputs of the external DQ validator and
// training-eligibility tool (tools/data-quality) into one typed,
// deterministic slot verdict for the production controller (Day 9 E3).
//
// The package never decides eligibility itself and never upgrades a
// verdict: the external tools are the authority, and this package only
// verifies that their outputs exist, are bound to each other, to the
// measured tool identities and to the slot's expected identities, and are internally
// consistent. Anything it cannot verify is a refusal (X01/X02), never a pass
// and never a zero. It does not import productionrun; the controller (A1)
// imports it and maps RuleID onto its stop rules.
package externaldq

import (
	"fmt"
	"path/filepath"
	"regexp"
)

// Reserved stop rules (DAY9-INTERFACE-CONTRACT.md §2). The empty RuleID
// means "no stop": the verdict (eligible or ineligible) stands on its own.
const (
	RuleNone = ""
	// RuleX01 EXTERNAL_DQ_VERDICT_MISSING (REVIEW): the external DQ or
	// eligibility verdict is absent, unreadable, unbound or inconsistent.
	RuleX01 = "X01"
	// RuleX02 EXTERNAL_DQ_TOOL_IDENTITY_MISMATCH (ABORT): a tool's sha256
	// differs from the one measured when the authority was resolved, or the
	// authority is not AUTHORITATIVE.
	RuleX02 = "X02"
	// RuleX03 INTERNAL_EXTERNAL_ADMISSION_DISAGREE (REVIEW): the internal
	// manifest disposition disagrees with the external verdict. External
	// wins; the disagreement is recorded.
	RuleX03 = "X03"
)

// Tool names one external tool.
type Tool string

const (
	ToolDQ          Tool = "stage_evidence_dq"
	ToolEligibility Tool = "training_eligibility"
	ToolCorpusBuild Tool = "corpus_build"
)

// AuthorityStatus says whether a tool generation may decide eligibility.
type AuthorityStatus string

const (
	// StatusAuthoritative: the sealed route (session-v5 v1 tools).
	StatusAuthoritative AuthorityStatus = "AUTHORITATIVE"
	// StatusProposed: a generation not resolved for a run (dq_v2, PCC-R10-1/2).
	// It may be evaluated for comparison only; a verdict under it is never
	// Eligible.
	StatusProposed AuthorityStatus = "PROPOSED"
)

// Authority is the identity of one generation of the external tools.
type Authority struct {
	Name   string          `json:"name"`
	Status AuthorityStatus `json:"status"`
	// Tools maps every tool to the sha256 (lower-case hex) of the file
	// MeasureTools read. Our own tool source is measured, never pinned in
	// source (Rule 6); a constructor leaves it empty.
	Tools map[Tool]string `json:"tools"`
	// Tool file names as the tools themselves resolve their siblings
	// (c4_corpus_build*.py locates the eligibility tool and validator by
	// file name in its own directory).
	FileNames map[Tool]string `json:"file_names"`
	// DQSchema / EligibilitySchema are the output schemas this generation
	// writes; any other schema is another generation (X02).
	DQSchema          string `json:"dq_schema"`
	EligibilitySchema string `json:"eligibility_schema"`
	// ScenarioBound: the generation takes --expect-scenario (the slot's
	// contract scenario) and binds its verdict to it (v4, LW-2).
	ScenarioBound bool `json:"scenario_bound,omitempty"`
	// MultiActuator (C14-COMPOUND DQ-2, a v4c generation): the tools take a
	// repeatable --expect-actuator with ordered equality, so a compound
	// slot binds both members. False (every generation so far): only the
	// first actuator is passed (DQ-1; member B is bound by arena-gate's
	// admission, EP_RECEIPTS / ID_TRUTH and q01c's identity checks).
	MultiActuator bool `json:"multi_actuator,omitempty"`
	// CompoundBound (C14-COMPOUND, a v4c generation): the tools take
	// --expect-compound DC-1 --expect-pair X Y on the compound episode and
	// record them in expected_identity, which Evaluate then binds.
	CompoundBound bool `json:"compound_bound,omitempty"`
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// AuthorityV1 is the sealed authoritative route (forensics §E E3; lineage
// map §6): stage_evidence_dq_v1.py, c4_training_eligibility.py and
// c4_corpus_build.py under tools/data-quality/v1/.
func AuthorityV1() Authority {
	return Authority{
		Name:   "day8-session-v5-v1",
		Status: StatusAuthoritative,
		FileNames: map[Tool]string{
			ToolDQ:          "stage_evidence_dq_v1.py",
			ToolEligibility: "c4_training_eligibility.py",
			ToolCorpusBuild: "c4_corpus_build.py",
		},
		DQSchema:          "day8-eng.c3.stage-evidence-dq.v1",
		EligibilitySchema: "day8-c4.training-eligibility.v1",
	}
}

// AuthorityV2Proposed is Agent B's R10 repair (agent-b-repair-v1/tools,
// copied byte-identically to tools/data-quality/v2). PROPOSED and not
// selectable (d9live.ResolveDQAuthority). Evaluate never returns Eligible
// under it.
func AuthorityV2Proposed() Authority {
	return Authority{
		Name:   "c7-agent-b-dq-v2-PROPOSED",
		Status: StatusProposed,
		FileNames: map[Tool]string{
			ToolDQ:          "stage_evidence_dq_v2.py",
			ToolEligibility: "c4_training_eligibility_v2.py",
			ToolCorpusBuild: "c4_corpus_build_v2.py",
		},
		DQSchema:          "day8-eng.c3.stage-evidence-dq.v2",
		EligibilitySchema: "day8-c4.training-eligibility.v2",
	}
}

// AuthorityV3Proposed is the Day 9 release-closure generation in
// tools/data-quality/v3 (v2 plus the A4-P1-2/A4-P1-3 and D9-025 fixes: no Day 8
// cluster default, recorded cluster re-applied by the corpus build, missing
// is never zero, arm kinds healthy/fault give an episode verdict), plus the
// R1 follow-up fixes (L23: V3-8 trace readings bound by the guard's RUNNING
// phase, C3-7 malformed records rejected alone, C3-8 arm kind required;
// L25: R2-F2 deep/unreadable records rejected alone).
// PROPOSED and not selectable (LW-2). Evaluate never returns Eligible
// under it.
func AuthorityV3Proposed() Authority {
	return Authority{
		Name:   "day9-dq-v3-PROPOSED",
		Status: StatusProposed,
		FileNames: map[Tool]string{
			ToolDQ:          "stage_evidence_dq_v3.py",
			ToolEligibility: "c4_training_eligibility_v3.py",
			ToolCorpusBuild: "c4_corpus_build_v3.py",
		},
		DQSchema:          "day8-eng.c3.stage-evidence-dq.v3",
		EligibilitySchema: "day8-c4.training-eligibility.v3",
	}
}

// AuthorityV4Proposed is the Day 9 LW-2 generation in tools/data-quality/v4: v3
// plus V4-1 (the Day 9 healthy run scenario E1 is a healthy arm, as
// arena-gate's own run.go defines it) and V4-2/E4-1/C4-1 (the slot's
// contract scenario binds the manifest catalogue and the launched command;
// required for the arm kinds healthy|fault, recorded and re-derived).
// PROPOSED until d9live.ResolveDQAuthority measures its tool files (no
// adoption record). Evaluate never returns Eligible under it.
func AuthorityV4Proposed() Authority {
	return Authority{
		Name:   "day9-dq-v4-PROPOSED",
		Status: StatusProposed,
		FileNames: map[Tool]string{
			ToolDQ:          "stage_evidence_dq_v4.py",
			ToolEligibility: "c4_training_eligibility_v4.py",
			ToolCorpusBuild: "c4_corpus_build_v4.py",
		},
		DQSchema:          "day8-eng.c3.stage-evidence-dq.v4",
		EligibilitySchema: "day8-c4.training-eligibility.v4",
		ScenarioBound:     true,
	}
}

// AuthorityV4CProposed is the C14-COMPOUND generation in
// tools/data-quality/v4c: v4 (tools/data-quality/v4, unchanged) plus V4C-1 (a repeatable --expect-actuator
// bound by ordered equality to the launched faults), V4C-2 (the v4c
// schemas) and V4C-3 (--expect-compound DC-1 --expect-pair X Y: the 13
// compound requirements C14_* of the contract lane). PROPOSED until
// d9live.ResolveDQAuthority measures its tool files (no adoption record).
// Evaluate never returns Eligible under it.
func AuthorityV4CProposed() Authority {
	return Authority{
		Name:   "day9-dq-v4c-PROPOSED",
		Status: StatusProposed,
		FileNames: map[Tool]string{
			ToolDQ:          "stage_evidence_dq_v4c.py",
			ToolEligibility: "c4_training_eligibility_v4c.py",
			ToolCorpusBuild: "c4_corpus_build_v4c.py",
		},
		DQSchema:          "day8-eng.c3.stage-evidence-dq.v4c",
		EligibilitySchema: "day8-c4.training-eligibility.v4c",
		ScenarioBound:     true,
		MultiActuator:     true,
		CompoundBound:     true,
	}
}

// Validate refuses an authority whose tool identities are absent or
// malformed (not measured): a missing identity is never "any tool is fine".
func (a Authority) Validate() error {
	if a.Status != StatusAuthoritative && a.Status != StatusProposed {
		return fmt.Errorf("authority %q: status %q", a.Name, a.Status)
	}
	for _, t := range []Tool{ToolDQ, ToolEligibility, ToolCorpusBuild} {
		if !sha256Hex.MatchString(a.Tools[t]) {
			return fmt.Errorf("authority %q: no measured sha256 for %s (%q)", a.Name, t, a.Tools[t])
		}
		if a.FileNames[t] == "" {
			return fmt.Errorf("authority %q: no file name for %s", a.Name, t)
		}
	}
	if a.DQSchema == "" || a.EligibilitySchema == "" {
		return fmt.Errorf("authority %q: output schemas are not named", a.Name)
	}

	return nil
}

// MeasureTools returns a copy of a whose Tools are the sha256 of each tool
// file (FileNames) in toolDir, read now. The tool bytes are recorded, never
// compared with a hash kept in source (Rule 6); Evaluate then binds the
// tools that ran and the reports they wrote to these measured identities.
func MeasureTools(a Authority, toolDir string) (Authority, error) {
	m := make(map[Tool]string, 3)
	for _, t := range []Tool{ToolDQ, ToolEligibility, ToolCorpusBuild} {
		if a.FileNames[t] == "" {
			return a, fmt.Errorf("authority %q: no file name for %s", a.Name, t)
		}
		b, err := readBounded(filepath.Join(toolDir, a.FileNames[t]))
		if err != nil {
			return a, fmt.Errorf("authority %q: %s: %w", a.Name, t, err)
		}
		m[t] = sumHex(b)
	}
	a.Tools = m

	return a, nil
}
