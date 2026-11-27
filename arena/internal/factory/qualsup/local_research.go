package qualsup

import (
	"encoding/json"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// C11 LOCAL-RESEARCH-1: the local-research classification of a case, kept
// apart from every canonical verdict. An episode is LOCAL_RESEARCH_TRAINABLE
// only when the controller withheld a canonical INCLUDE (every canonical
// gate passed: DQ, external DQ v4 and eligibility ELIGIBLE, Q01 established
// for a gated slot, cleanup) and both sealed trees are in the local
// custody, read back. It is never a canonical admission.

// Local-research verdicts and schema.
const (
	LocalResearchEligibilitySchema = "arena.d9.local-research-eligibility.v1"
	LocalResearchTrainable         = "LOCAL_RESEARCH_TRAINABLE"
	LocalResearchNotTrainable      = "NOT_LOCAL_RESEARCH_TRAINABLE"
	CanonicalNotAdmitted           = "NOT_ADMITTED: canonical admission requires independent off-VM custody and the canonical approvals"
)

// LocalEligibility is a case's local-research classification.
type LocalEligibility struct {
	Schema    string            `json:"schema"`
	Notice    string            `json:"notice"`
	Canonical string            `json:"canonical_admission"`
	Slots     []LocalSlotResult `json:"slots"`
}

// LocalSlotResult is one consumed slot's local-research verdict.
type LocalSlotResult struct {
	Sequence     int64    `json:"sequence"`
	EpisodeID    string   `json:"episode_id,omitempty"`
	Seed         int64    `json:"seed,omitempty"`
	WorldBundle  string   `json:"world_bundle_sha256,omitempty"`
	Mode         string   `json:"episode_mode,omitempty"`
	FaultFamily  string   `json:"fault_family,omitempty"`
	Gated        bool     `json:"gated"`
	Outcome      string   `json:"slot_outcome,omitempty"`
	OutcomeClass string   `json:"canonical_outcome_class,omitempty"`
	Q01Outcome   string   `json:"q01_outcome,omitempty"`
	Verdict      string   `json:"local_research_verdict"`
	Unmet        []string `json:"unmet,omitempty"`
}

// LocalResearchEligibility classifies a case's consumed episode slots.
// custodied names the slots whose trees the supervisor uploaded and read
// back (the controller's own uploads are SlotState.Uploaded).
func LocalResearchEligibility(cs CaseState, custodied map[string]bool) LocalEligibility {
	out := LocalEligibility{Schema: LocalResearchEligibilitySchema, Notice: productionrun.LocalResearchNotice, Canonical: CanonicalNotAdmitted, Slots: []LocalSlotResult{}}
	for _, s := range cs.Slots {
		if !s.Consumed || s.Mode == "" {
			continue
		}
		gated := s.GateAStarted || s.GateAState != ""
		r := LocalSlotResult{Sequence: s.Sequence, EpisodeID: s.EpisodeID, Seed: s.Seed, WorldBundle: s.WorldBundle, Mode: s.Mode, FaultFamily: s.FaultFamily,
			Gated: gated, Outcome: s.Outcome, OutcomeClass: s.OutcomeClass, Q01Outcome: s.Q01Outcome}
		need := func(ok bool, why string) {
			if !ok {
				r.Unmet = append(r.Unmet, why)
			}
		}
		need(s.Closed && s.Outcome == "ACCEPTED", "slot not closed ACCEPTED")
		need(s.LocalResearchWithheld && s.OutcomeClass == string(productionrun.ClassReviewContinue) && len(s.Reasons) > 0 &&
			s.Reasons[len(s.Reasons)-1] == productionrun.LocalResearchWithheld,
			"the controller did not withhold a canonical INCLUDE (some canonical gate did not pass)")
		need(s.Disposition == "TRAINABLE" && s.Eligible, "external DQ v4 / eligibility is not TRAINABLE ELIGIBLE")
		need(!gated || s.Q01Established, "Q01 not established")
		// C14-COMPOUND (Q9): a compound episode never enters the DAY9-ML
		// dataset, whatever its q01c verdict.
		need(s.CompoundFamily == "", "C14-COMPOUND compound episodes are never LOCAL_RESEARCH_TRAINABLE (Q9: per-fault label sidecar only)")
		need(s.Uploaded || custodied[production.ProductionID(s.Sequence)], "sealed trees not in local custody (uploaded and read back)")
		r.Verdict = LocalResearchTrainable
		if len(r.Unmet) > 0 {
			r.Verdict = LocalResearchNotTrainable
		}
		out.Slots = append(out.Slots, r)
	}

	return out
}

// custodiedSlots is the supervisor's per-slot custody result for caseID
// (every tree of the slot uploaded and read back).
func custodiedSlots(caseID string, ledger []Entry) map[string]bool {
	out := map[string]bool{}
	for _, e := range ledger {
		if e.Kind != KindCustody || e.CaseID != caseID {
			continue
		}
		var r CustodyRecord
		if json.Unmarshal(e.Data, &r) != nil {
			continue
		}
		failed := map[string]bool{}
		for _, t := range r.Trees {
			if t.RuleID != "" {
				failed[t.Slot] = true
			}
			out[t.Slot] = !failed[t.Slot]
		}
	}

	return out
}
