package science

import (
	"encoding/json"
	"strings"
)

// CaseResultSchema is the supervisor's CASE-RESULT.json schema
// (the V1 supervisor, arena_factory.py; not in this repository).
const CaseResultSchema = "day9.factory.case-result.v1"

// Slot categories (arena_factory.py classify / classify_compound).
var slotCategories = map[string]bool{"NOT_EXECUTED": true, "INTERRUPTED": true, "GATE_A_NOT_QUALIFIED": true,
	"LOCAL_RESEARCH_TRAINABLE": true, "REJECT": true, "INCONCLUSIVE": true, "REVIEW": true, "COMPOUND_QUALIFIED": true}

var caseResultKeys = []string{"schema", "campaign", "campaign_sha256", "case_id", "order", "code", "family", "template", "root", "unit",
	"stops", "slots", "traces", "scrapes", "external_dq", "guard", "seals", "cleanup", "preservation_manifest", "halt", "verdict",
	"notice", "finalized_at", "tool_sha256", "tool_snapshot"}
var caseResultOptional = []string{"release_name", "lr_inspect", "production", "q01_record", "compound"}

var slotKeys = []string{"sequence", "episode_id", "seed", "episode_mode", "world_bundle_sha256", "outcome", "gate_a_state",
	"q01_outcome", "external_dq", "local_research_verdict", "unmet", "q01", "category"}
var slotOptional = []string{"queue_admission", "gate_a_b_state", "compound_admission", "q01c_established", "dq_actuator_binding",
	"dq_compound_requirements"}

// CaseSlotQ01 is the slot row's Q01 summary.
type CaseSlotQ01 struct {
	Outcome string      `json:"outcome"`
	SHA256  string      `json:"sha256"`
	NotPass [][2]string `json:"not_pass"`
}

// CaseSlot is one recorded slot row. LOCAL_RESEARCH_TRAINABLE is a local
// research category; it is never canonical admission.
type CaseSlot struct {
	Sequence             int64           `json:"sequence"`
	EpisodeID            *string         `json:"episode_id"`
	Seed                 *int64          `json:"seed"`
	EpisodeMode          *string         `json:"episode_mode"`
	WorldBundleSHA256    *string         `json:"world_bundle_sha256"`
	Outcome              *string         `json:"outcome"`
	GateAState           *string         `json:"gate_a_state"`
	Q01Outcome           *string         `json:"q01_outcome"`
	ExternalDQ           json.RawMessage `json:"external_dq"`
	LocalResearchVerdict json.RawMessage `json:"local_research_verdict"`
	Unmet                json.RawMessage `json:"unmet"`
	Q01                  *CaseSlotQ01    `json:"q01"`
	Category             string          `json:"category"`
	QueueAdmission       json.RawMessage `json:"queue_admission,omitempty"`
}

// CaseResult is a parsed CASE-RESULT.json. Host paths (root, unit,
// preservation manifest, tool snapshot) are not carried.
type CaseResult struct {
	Schema      string          `json:"schema"`
	Campaign    string          `json:"campaign"`
	CaseID      string          `json:"case_id"`
	Code        string          `json:"code"`
	Family      string          `json:"family"`
	Template    string          `json:"template"`
	Release     string          `json:"release_name,omitempty"`
	Verdict     string          `json:"verdict"`
	Halt        json.RawMessage `json:"halt"`
	Slots       []CaseSlot      `json:"slots"`
	FinalizedAt string          `json:"finalized_at"`
	ToolSHA256  string          `json:"tool_sha256"`
	Production  json.RawMessage `json:"production,omitempty"`
	Compound    json.RawMessage `json:"compound,omitempty"`
	SHA256      string          `json:"case_result_sha256"`
}

// DecodeCaseResult parses CASE-RESULT.json with closed top-level and slot
// key sets and the recorded category vocabulary.
func DecodeCaseResult(raw []byte) (CaseResult, error) {
	if err := keys("case-result", raw, caseResultKeys, caseResultOptional); err != nil {
		return CaseResult{}, err
	}
	var c CaseResult
	if err := loose("case-result", raw, &c); err != nil {
		return CaseResult{}, err
	}
	if c.Schema != CaseResultSchema {
		return CaseResult{}, refuse("case-result", EUnsupportedSchema, "schema %q", c.Schema)
	}
	var rawSlots struct {
		Slots []json.RawMessage `json:"slots"`
	}
	_ = json.Unmarshal(raw, &rawSlots)
	if len(rawSlots.Slots) == 0 || len(rawSlots.Slots) != len(c.Slots) {
		return CaseResult{}, refuse("case-result", EInvalidRecord, "no slots")
	}
	for i, s := range rawSlots.Slots {
		if err := keys("case-result.slot", s, slotKeys, slotOptional); err != nil {
			return CaseResult{}, err
		}
		if !slotCategories[c.Slots[i].Category] {
			return CaseResult{}, refuse("case-result", EInvalidRecord, "slot %d category %q", i, c.Slots[i].Category)
		}
	}
	if c.Verdict != "CONTINUE" && c.Verdict != "HALT" {
		return CaseResult{}, refuse("case-result", EInvalidRecord, "verdict %q", c.Verdict)
	}
	c.SHA256 = SHA256Hex(raw)

	return c, nil
}

// BindQ01 checks a slot row's Q01 summary against the verdict it names:
// the verdict bytes' digest, the recorded outcome and the non-PASS list.
func (s CaseSlot) BindQ01(q Q01) error {
	if s.Q01 == nil {
		return refuse("case-result", EIdentityMismatch, "slot %d records no Q01 summary but a verdict exists", s.Sequence)
	}
	if s.Q01.SHA256 != q.SHA256 {
		return refuse("case-result", EDigestMismatch, "slot %d q01.sha256 is not the verdict's digest", s.Sequence)
	}
	if s.Q01.Outcome != q.Outcome || (s.Q01Outcome != nil && *s.Q01Outcome != q.Outcome) {
		return refuse("case-result", EIdentityMismatch, "slot %d Q01 outcome %s, verdict %s", s.Sequence, s.Q01.Outcome, q.Outcome)
	}
	got, want := s.Q01.NotPass, q.NotPass()
	if len(got) != len(want) {
		return refuse("case-result", EIdentityMismatch, "slot %d not_pass differs from the verdict", s.Sequence)
	}
	for i := range got {
		if got[i] != want[i] {
			return refuse("case-result", EIdentityMismatch, "slot %d not_pass differs from the verdict", s.Sequence)
		}
	}

	return nil
}

// Str dereferences an optional string ("" when absent).
func Str(p *string) string {
	if p == nil {
		return ""
	}

	return *p
}

// SelectionDisclosureSchema is day9.factory.selection-disclosure.v1.
const SelectionDisclosureSchema = "day9.factory.selection-disclosure.v1"

// Disclosure is the part of a selection disclosure that concerns one case.
type Disclosure struct {
	Schema           string            `json:"schema"`
	Campaign         string            `json:"campaign"`
	Statement        string            `json:"statement"`
	DisclosureSHA256 string            `json:"disclosure_sha256"`
	RecordSHA256     string            `json:"record_sha256"`
	Entries          []json.RawMessage `json:"entries"`
}

// DecodeDisclosure parses a selection disclosure (episodes or case_scope
// form) and keeps the entries naming caseID.
func DecodeDisclosure(raw []byte, caseID string) (Disclosure, error) {
	var d struct {
		Schema     string `json:"schema"`
		Campaign   string `json:"campaign"`
		Statement  string `json:"statement"`
		Disclosure struct {
			SHA256 string `json:"sha256"`
		} `json:"disclosure"`
		Episodes  []json.RawMessage `json:"episodes"`
		CaseScope []json.RawMessage `json:"case_scope"`
	}
	if err := loose("disclosure", raw, &d); err != nil {
		return Disclosure{}, err
	}
	if d.Schema != SelectionDisclosureSchema {
		return Disclosure{}, refuse("disclosure", EUnsupportedSchema, "schema %q", d.Schema)
	}
	if (len(d.Episodes) == 0) == (len(d.CaseScope) == 0) || strings.TrimSpace(d.Statement) == "" || !sha256Pattern.MatchString(d.Disclosure.SHA256) {
		return Disclosure{}, refuse("disclosure", EInvalidRecord, "a disclosure carries a statement, its text digest and exactly one scope form")
	}
	out := Disclosure{Schema: d.Schema, Campaign: d.Campaign, Statement: d.Statement, DisclosureSHA256: d.Disclosure.SHA256,
		RecordSHA256: SHA256Hex(raw), Entries: []json.RawMessage{}}
	for _, e := range append(d.Episodes, d.CaseScope...) {
		var k struct {
			CaseID string `json:"case_id"`
		}
		if json.Unmarshal(e, &k) == nil && k.CaseID == caseID {
			out.Entries = append(out.Entries, e)
		}
	}

	return out, nil
}
