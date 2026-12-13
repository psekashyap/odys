package odysrec

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// Governance verdicts (odys.governance.verdict.v1, written by the independent evaluator's
// factory/governance.py): the stateful policy layer between a
// decision and the connector. A verdict is computed from the decision, its
// trace, the governance config, an injected clock and an approval record
// only; it carries no evaluator truth. It is not a shared contract
// (contracts/), so it is read narrowly:
//
//   - strict JSON, schema odys.governance.verdict.v1;
//   - its stamp: content_sha256 = sha256 of the Python-canonical record
//     without content_sha256, ledger and idempotent_replay (common.stamp;
//     the ledger reference and the replay marker are attached after
//     stamping);
//   - bound by decision_sha256 to a verified decision of this set, with
//     the same decision_id and data_state;
//   - served as an allowlisted projection (GovernanceView): rule values,
//     the connector request and the Mission Control projections are never
//     repeated.

// GovernanceSchema is the governance verdict schema.
const GovernanceSchema = "odys.governance.verdict.v1"

// Governance refusal codes.
const (
	CodeGovMalformed  = "GOVERNANCE_MALFORMED"
	CodeGovStamp      = "GOVERNANCE_STAMP_MISMATCH"
	CodeGovUnbound    = "GOVERNANCE_DECISION_NOT_LOADED"
	CodeGovSuperseded = "GOVERNANCE_SUPERSEDED"
)

// MaxGovernanceBytes bounds one verdict file.
const MaxGovernanceBytes = 4 << 20

type govVerdict struct {
	Schema         string  `json:"schema"`
	DecisionID     *string `json:"decision_id"`
	DecisionSHA256 *string `json:"decision_sha256"`
	IncidentID     *string `json:"incident_id"`
	DataState      *string `json:"data_state"`
	Result         string  `json:"result"`
	Disposition    *string `json:"disposition"`
	Action         *struct {
		ActionID    string `json:"action_id"`
		Kind        string `json:"kind"`
		Target      string `json:"target"`
		Refused     bool   `json:"refused"`
		BlastRadius struct {
			Pods     int `json:"pods"`
			Services int `json:"services"`
		} `json:"blast_radius"`
	} `json:"action"`
	EffectiveMode string `json:"effective_mode"`
	Refusals      []struct {
		Rule   string `json:"rule"`
		Detail string `json:"detail"`
	} `json:"refusals"`
	Rules []struct {
		Rule   string `json:"rule"`
		Result string `json:"result"`
		Detail string `json:"detail"`
	} `json:"rules"`
	EvaluatedAt string `json:"evaluated_at"`
	Policy      struct {
		PolicyID     string `json:"policy_id"`
		Version      int    `json:"version"`
		ConfigSHA256 string `json:"config_sha256"`
	} `json:"policy"`
	ApprovalSHA256 *string `json:"approval_sha256"`
	Execution      string  `json:"execution"`
	MissionControl struct {
		Budgets []struct {
			BudgetID string  `json:"budget_id"`
			Scope    string  `json:"scope"`
			Limit    float64 `json:"limit"`
			Consumed float64 `json:"consumed"`
		} `json:"odys.safety.budget.v1"`
	} `json:"mission_control"`
	ContentSHA256 string `json:"content_sha256"`
	Ledger        *struct {
		Seq    int    `json:"seq"`
		SHA256 string `json:"sha256"`
	} `json:"ledger"`
}

// loadGovernance reads every verdict under dir and binds it to a verified
// decision of s. It runs after the decisions are bound.
func (s *Set) loadGovernance(dir string, include func(kind, rel string) bool) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("odysrec: governance directory: %w", err)
	}
	defer root.Close()
	n := 0
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != "." && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".json") || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		if include != nil && !include("governance", p) {
			return nil
		}
		if n++; n > MaxGovernanceFiles {
			return fmt.Errorf("odysrec: more than %d governance files", MaxGovernanceFiles)
		}
		s.readGovernance(root, p)

		return nil
	})
	if err != nil {
		return fmt.Errorf("odysrec: governance directory: %w", err)
	}
	// one verdict per decision: the latest in the governance ledger
	byDecision := map[string]int{}
	kept := s.gov[:0]
	var superseded []providers.GovernanceView
	sort.SliceStable(s.gov, func(i, j int) bool { return s.gov[i].LedgerSeq < s.gov[j].LedgerSeq })
	for _, v := range s.gov {
		if i, ok := byDecision[v.DecisionSHA256]; ok {
			superseded = append(superseded, kept[i])
			kept[i] = v
			continue
		}
		byDecision[v.DecisionSHA256] = len(kept)
		kept = append(kept, v)
	}
	s.gov = kept
	for _, v := range superseded {
		s.govRefusals = append(s.govRefusals, refusal{path: "", ref: providers.Refusal{RecordID: v.DecisionID, FileSHA256: v.VerdictSHA256,
			Contract: GovernanceSchema, Code: CodeGovSuperseded, Problems: []string{"a later ledger entry governs the same decision"}}})
	}
	sort.Slice(s.gov, func(i, j int) bool { return s.gov[i].DecisionID < s.gov[j].DecisionID })
	for i := range s.gov {
		s.govByDecision[s.gov[i].DecisionSHA256] = &s.gov[i]
	}

	return nil
}

func (s *Set) readGovernance(root *os.Root, p string) {
	refuse := func(id, sha, code string, problems ...string) {
		if problems == nil {
			problems = []string{}
		}
		s.govRefusals = append(s.govRefusals, refusal{path: p, ref: providers.Refusal{RecordID: id, FileSHA256: sha, Contract: GovernanceSchema,
			Code: code, Problems: problems}})
	}
	f, err := root.Open(p)
	if err != nil {
		refuse("", "", CodeUnreadable)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(f, MaxGovernanceBytes+1))
	f.Close()
	if err != nil || len(raw) > MaxGovernanceBytes {
		refuse("", "", CodeUnreadable)
		return
	}
	fileSHA := sha256Hex(raw)
	s.govFiles[p] = fileSHA
	if _, err := Canonical(raw); err != nil {
		code := CodeNotStrictJSON
		if errors.Is(err, ErrSealUnverifiable) {
			code = CodeUnverifiedSeal
		}
		refuse("", fileSHA, code)
		return
	}
	var v govVerdict
	if err := json.Unmarshal(raw, &v); err != nil || v.Schema != GovernanceSchema {
		refuse("", fileSHA, CodeUnknownSchema)
		return
	}
	// ledger and idempotent_replay are attached after stamping (governance.py)
	c, err := Canonical(raw, "content_sha256", "ledger", "idempotent_replay")
	if err != nil || sha256Hex(c) != v.ContentSHA256 {
		refuse("", fileSHA, CodeGovStamp, "content_sha256 is not sha256 of the record without content_sha256 and ledger")
		return
	}
	if v.DecisionSHA256 == nil || v.DecisionID == nil || v.DataState == nil || (v.Result != "ALLOWED" && v.Result != "REFUSED") {
		refuse("", v.ContentSHA256, CodeGovMalformed, "a verdict names its decision (id, seal, data state) and its result")
		return
	}
	d := s.find(ContractDecision, *v.DecisionSHA256)
	if d == nil || d.id != *v.DecisionID || d.claimed != *v.DataState {
		refuse(*v.DecisionID, v.ContentSHA256, CodeGovUnbound, "decision_sha256 is not a verified decision with this id and data state")
		return
	}
	out := providers.GovernanceView{VerdictSHA256: v.ContentSHA256, DecisionID: d.id, DecisionSHA256: d.sha, DataState: d.state,
		IncidentID: d.decision.Incident.IncidentID, Result: v.Result, Disposition: deref(v.Disposition), EffectiveMode: v.EffectiveMode, Execution: v.Execution,
		ApprovalSupplied: v.ApprovalSHA256 != nil, Rules: []providers.GovernanceRule{}, Refusals: []providers.GovernanceRule{},
		PolicyID: v.Policy.PolicyID, PolicyVersion: v.Policy.Version, ConfigSHA256: v.Policy.ConfigSHA256, EvaluatedAt: v.EvaluatedAt,
		Budgets: []providers.GovernanceBudget{}}
	if v.Action != nil {
		out.Action = &providers.GovernanceAction{ActionID: v.Action.ActionID, Kind: v.Action.Kind, Target: v.Action.Target, Refused: v.Action.Refused,
			BlastPods: v.Action.BlastRadius.Pods, BlastService: v.Action.BlastRadius.Services}
	}
	for _, r := range v.Rules {
		out.Rules = append(out.Rules, providers.GovernanceRule{Rule: r.Rule, Result: r.Result, Detail: r.Detail})
		// the action kind is approval-required (PASS: an approval was
		// verified; FAIL: none was)
		if r.Rule == "APPROVAL_REQUIRED" && (r.Result == "PASS" || r.Result == "FAIL") {
			out.ApprovalRequired = true
		}
	}
	for _, r := range v.Refusals {
		out.Refusals = append(out.Refusals, providers.GovernanceRule{Rule: r.Rule, Result: "FAIL", Detail: r.Detail})
	}
	for _, b := range v.MissionControl.Budgets {
		out.Budgets = append(out.Budgets, providers.GovernanceBudget{BudgetID: b.BudgetID, Scope: b.Scope, Limit: b.Limit, Consumed: b.Consumed})
	}
	if v.Ledger != nil {
		out.LedgerSeq, out.LedgerSHA256 = v.Ledger.Seq, v.Ledger.SHA256
	}
	s.gov = append(s.gov, out)
}
