// Package externaldq turns the outputs of the pinned external DQ validator
// and training-eligibility tool (tools/data-quality) into one typed,
// deterministic slot verdict for the production controller (Day 9 E3).
//
// The package never decides eligibility itself and never upgrades a
// verdict: the external tools are the authority, and this package only
// verifies that their outputs exist, are bound to each other, to the pinned
// tool identities and to the slot's expected identities, and are internally
// consistent. Anything it cannot verify is a refusal (X01/X02), never a pass
// and never a zero. It does not import productionrun; the controller (A1)
// imports it and maps RuleID onto its stop rules.
package externaldq

import (
	"fmt"
	"regexp"
)

// Reserved stop rules (DAY9-INTERFACE-CONTRACT.md §2). The empty RuleID
// means "no stop": the verdict (eligible or ineligible) stands on its own.
const (
	RuleNone = ""
	// RuleX01 EXTERNAL_DQ_VERDICT_MISSING (REVIEW): the external DQ or
	// eligibility verdict is absent, unreadable, unbound or inconsistent.
	RuleX01 = "X01"
	// RuleX02 EXTERNAL_DQ_TOOL_IDENTITY_MISMATCH (ABORT): a pinned tool's
	// sha256 differs from the authority, or the authority is not adopted.
	RuleX02 = "X02"
	// RuleX03 INTERNAL_EXTERNAL_ADMISSION_DISAGREE (REVIEW): the internal
	// manifest disposition disagrees with the external verdict. External
	// wins; the disagreement is recorded.
	RuleX03 = "X03"
)

// Tool names one pinned external tool.
type Tool string

const (
	ToolDQ          Tool = "stage_evidence_dq"
	ToolEligibility Tool = "training_eligibility"
	ToolCorpusBuild Tool = "corpus_build"
)

// AuthorityStatus says whether a pin set may decide eligibility.
type AuthorityStatus string

const (
	// StatusAuthoritative: the sealed route (session-v5 v1 tools).
	StatusAuthoritative AuthorityStatus = "AUTHORITATIVE"
	// StatusProposed: an unapproved pin set (dq_v2, PCC-R10-1/2). It may be
	// evaluated for comparison only; a verdict under it is never Eligible.
	StatusProposed AuthorityStatus = "PROPOSED"
)

// Authority is the pinned identity of one generation of the external tools.
type Authority struct {
	Name   string          `json:"name"`
	Status AuthorityStatus `json:"status"`
	// Tools maps every pinned tool to its sha256 (lower-case hex).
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
// map §6): stage_evidence_dq_v1.py 7f982ba4…, c4_training_eligibility.py
// 3ece2dda…, c4_corpus_build.py 8ac09978… under tools/data-quality/v1/.
func AuthorityV1() Authority {
	return Authority{
		Name:   "day8-session-v5-v1",
		Status: StatusAuthoritative,
		Tools: map[Tool]string{
			ToolDQ:          "72768df2c972cf1fc55cfea435115d6ab5a6362d3386d08e6529632a7c2b0f99",
			ToolEligibility: "880f43ba9b1e4888dec5f2b7917940e8bcb943d87de2d4cc2f30e5d3a7ea51fa",
			ToolCorpusBuild: "8ac09978800a7cc188a87b5e67c6927f7b84666c9520b5fa11256eef295feb5c",
		},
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
		Tools: map[Tool]string{
			ToolDQ:          "67443e83d3eda029035b680469afce3fbee478c3adedb5d04b5831e97bf8ea84",
			ToolEligibility: "cb6cb09af76bfc7698536449b7719fff04d80131b87e5e0eeda6d61be3e26ca5",
			ToolCorpusBuild: "f72270c1ddd4f49dbbff7f1f28afb4f580a309614c836b1601aab55fa76669a5",
		},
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
		Tools: map[Tool]string{
			ToolDQ:          "da87d93b63f4df5ad0b0ab0fb0551f94ab8029922a3fa4c93d6e9fd564329319",
			ToolEligibility: "0cdbf1588951b118ab93e3c397113cbfc2917d8fcba1c2eafc326a16ee994b9e",
			ToolCorpusBuild: "c2eba5d8589123681647fcdb73ce0f632337d275c147bb14663c31310de8091e",
		},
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
// PROPOSED until d9live.ResolveDQAuthority verifies its pinned tool files
// (no adoption record). Evaluate never returns Eligible under it.
func AuthorityV4Proposed() Authority {
	return Authority{
		Name:   "day9-dq-v4-PROPOSED",
		Status: StatusProposed,
		Tools: map[Tool]string{
			ToolDQ:          "982973ef58ae813399bf53afba72e8d4787685dcdd3806856e5faa7812bdee4b",
			ToolEligibility: "9003b82c372aa707df9e5decdfa06e842bdee73ec7d09af4b775fb5d7be1d61e",
			ToolCorpusBuild: "353053e424c081e45dec48f5f737c23a3451e9ae2072313c8341c7ba42bcbd6b",
		},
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
// compound requirements C14_* of the contract lane). The pins are
// tools/data-quality/v4c/PROVENANCE.json. PROPOSED until
// d9live.ResolveDQAuthority verifies its pinned tool files (no adoption
// record). Evaluate never returns Eligible under it.
func AuthorityV4CProposed() Authority {
	return Authority{
		Name:   "day9-dq-v4c-PROPOSED",
		Status: StatusProposed,
		Tools: map[Tool]string{
			ToolDQ:          "31252f088c18e6fa098356012f647bca094428d46ee0ec0cb7e3534b3ca54bb2",
			ToolEligibility: "05875acf18441cc2aedd4aa953031ac08f16b87bcfec88fac701368388474b80",
			ToolCorpusBuild: "dd99edd8aa6238d95c558380eff3109027a24483b5c3a54b8db289b821fada52",
		},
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

// Validate refuses an authority whose pins are absent or malformed: a
// missing pin is never "any tool is fine".
func (a Authority) Validate() error {
	if a.Status != StatusAuthoritative && a.Status != StatusProposed {
		return fmt.Errorf("authority %q: status %q", a.Name, a.Status)
	}
	for _, t := range []Tool{ToolDQ, ToolEligibility, ToolCorpusBuild} {
		if !sha256Hex.MatchString(a.Tools[t]) {
			return fmt.Errorf("authority %q: pin for %s is %q", a.Name, t, a.Tools[t])
		}
		if a.FileNames[t] == "" {
			return fmt.Errorf("authority %q: no file name for %s", a.Name, t)
		}
	}
	if a.DQSchema == "" || a.EligibilitySchema == "" {
		return fmt.Errorf("authority %q: output schemas are not pinned", a.Name)
	}

	return nil
}
