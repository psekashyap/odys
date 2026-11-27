// Package productionrun is the D7F4_CONTINUOUS_PRODUCTION_V1 controller.
//
// It runs one production slot (P000001, P000002, ...) at a time from the
// sealed 24-slot epoch schedules (internal/factory/production), records
// every transition in a segmented, hash-chained, append-only ledger (one
// segment per epoch), derives all state from that ledger, holds a
// single-writer run lock, and continues until a human STOP request, a human
// dataset-sufficiency decision or a hard stop. It never retries an episode
// that started, never re-selects, never repairs and never deletes: it
// inspects. Episode outcomes can stop it; they can never change a schedule.
package productionrun

import (
	"fmt"
	"sort"
)

// StopClass classifies a stop.
type StopClass string

const (
	// ClassAbort: integrity or authority broken; never resumes under this
	// authorization.
	ClassAbort StopClass = "PRODUCTION_ABORT"
	// ClassPause: operational/safety condition; a human verifies, records a
	// resolution and resumes.
	ClassPause StopClass = "PRODUCTION_PAUSE"
	// ClassReview: a scientific/evidence pattern needing a human decision.
	ClassReview StopClass = "HUMAN_REVIEW_REQUIRED"
	// ClassHumanStop: a human STOP request honored at a boundary; resumable
	// after a human resolution.
	ClassHumanStop StopClass = "HUMAN_STOP"
	// ClassTerminal: the human dataset-sufficiency decision; the production
	// ends under this authority.
	ClassTerminal StopClass = "TERMINAL"
)

// RuleID names one rule.
type RuleID string

// Rule is one sealed rule.
type Rule struct {
	ID    RuleID    `json:"id"`
	Name  string    `json:"name"`
	Class StopClass `json:"class"`
}

// Rules is the production rule table. H rules keep the qualified campaign's
// IDs and classes where their meaning carries over (the observation rules
// are evaluated by the unchanged campaignrun code); block rules are gone;
// H36 is mode-aware; F/D/E/S rules are production rules.
var Rules = []Rule{
	{"H01", "SELECTOR_VERIFICATION_FAILED", ClassAbort},
	{"H02", "SCHEDULE_OR_AUTHORITY_HASH_MISMATCH", ClassAbort},
	{"H03", "PRODUCTION_PROVENANCE_MISMATCH", ClassAbort},
	{"H04", "CANDIDATE_NOT_SCHEDULE_SLOT", ClassAbort},
	{"H06", "CONCURRENT_WORLDS", ClassAbort},
	{"H07", "UNEXPECTED_CONTROLLER_CONCURRENCY", ClassAbort},
	{"H08", "CLEANUP_FAILED", ClassPause},
	{"H09", "NAMESPACE_LEAK", ClassPause},
	{"H10", "ARCHIVE_INCOMPLETE", ClassReview},
	{"H11", "ARCHIVE_UNREADABLE", ClassReview},
	{"H12", "ARCHIVE_CHECKSUM_MISMATCH", ClassAbort},
	{"H13", "MANIFEST_SIDECAR_MISMATCH", ClassAbort},
	{"H14", "FROZEN_DATASET_V1_MUTATION", ClassAbort},
	{"H15", "FROZEN_DATASET_V1_1_PRE_V4_MUTATION", ClassAbort},
	{"H16", "SCIENTIFIC_VERDICT_REWRITE", ClassAbort},
	{"H17", "BLIND_ZERO_FILL_DETECTED", ClassAbort},
	{"H18", "TELEMETRY_COLLECTION_FAILURE_BEYOND_CONTRACT", ClassReview},
	{"H19", "REQUIRED_TELEMETRY_MISSING", ClassReview},
	{"H20", "DQ_SCHEMA_MISMATCH", ClassAbort},
	{"H21", "RUNTIME_COHORT_MISMATCH", ClassAbort},
	{"H22", "SOURCE_AUTHORITY_DRIFT", ClassAbort},
	{"H23", "OLD_DAY6_CAMPAIGN_ACTIVE", ClassPause},
	{"H24", "SAFETY_CONTROLLER_INVARIANT", ClassPause},
	{"H25", "HOST_RESOURCE_UNSAFE", ClassPause},
	{"H26", "UNAUTHORIZED_WRITE", ClassAbort},
	{"H27", "EPISODE_RUNNER_FAILED", ClassPause},
	{"H28", "DUPLICATE_SLOT_EXECUTION", ClassAbort},
	{"H29", "LEDGER_INTEGRITY_FAILED", ClassAbort},
	{"H30", "IN_FLIGHT_INTERRUPTED", ClassReview},
	{"H31", "AUTHORIZATION_BOUNDARY", ClassPause},
	{"H32", "DQ_OUTCOME_PATTERN", ClassReview},
	{"H33", "TRAINABLE_EXCLUDE", ClassReview},
	{"H34", "SELECTOR_DQ_NOVELTY_DISAGREEMENT", ClassReview},
	{"H35", "DAY7B_BOUNDARY", ClassAbort},
	{"H36", "SCENARIO_NOT_AUTHORIZED_FOR_MODE", ClassAbort},
	{"F01", "FAULT_RECEIPT_INVALID", ClassPause},
	{"F02", "EVALUATOR_TRUTH_INVALID", ClassAbort},
	{"F03", "FAMILY_EFFECT_NOT_OBSERVED_PATTERN", ClassReview},
	{"F04", "EVALUATOR_TRUTH_LEAK", ClassAbort},
	{"F05", "MODE_EVIDENCE_MISMATCH", ClassAbort},
	{"D01", "DISK_PAUSE_AT_BOUNDARY", ClassPause},
	{"D02", "DISK_HARD_STOP", ClassPause},
	{"E01", "EMPTY_SLOT_PATTERN", ClassReview},
	{"E02", "EPOCH_SEAL_FAILED", ClassReview},
	{"S01", "HUMAN_STOP", ClassHumanStop},
	{"S02", "DATASET_SUFFICIENCY_DECISION", ClassTerminal},
	// Day 9 reserved rules (DAY9-INTERFACE-CONTRACT.md section 2). Producers:
	// G = slotgatea (A2), X = externaldq (A4), B/C = slotbudget, guardbridge,
	// custody (A5), R = productionrun ledger replay (A1).
	{"G01", "GATE_A_NOT_QUALIFIED", ClassPause},
	{"G02", "GATE_A_BINDING_MISMATCH", ClassPause},
	{"G03", "GATE_A_RECEIPT_FORGED", ClassAbort},
	{"X01", "EXTERNAL_DQ_VERDICT_MISSING", ClassReview},
	{"X02", "EXTERNAL_DQ_TOOL_IDENTITY_MISMATCH", ClassAbort},
	{"X03", "INTERNAL_EXTERNAL_ADMISSION_DISAGREE", ClassReview},
	{"B01", "SLOT_WALLCLOCK_EXCEEDED", ClassPause},
	{"B02", "EPOCH_WALLCLOCK_EXCEEDED", ClassPause},
	{"B03", "GUARD_CEILING_BREACH", ClassPause},
	{"B04", "GUARD_VERDICT_MISSING", ClassPause},
	{"C01", "SLOT_SEAL_REVERIFY_FAILED", ClassPause},
	{"C02", "OFFVM_READBACK_FAILED", ClassPause},
	{"R01", "RESUME_RESOLUTION_UNVERIFIED", ClassAbort},
	// Q01 (reserved 2026-10-15 after A5 P1-A5-6): post-Gate-A baseline not
	// within pre-registered tolerance; until tolerances exist every gated
	// episode is REVIEW.
	{"Q01", "GATE_A_QUIESCENCE_NOT_ESTABLISHED", ClassReview},
}

var ruleByID = func() map[RuleID]Rule {
	m := map[RuleID]Rule{}
	for _, r := range Rules {
		m[r.ID] = r
	}

	return m
}()

// RuleFor returns rule id; an unknown id is a programming error.
func RuleFor(id RuleID) Rule {
	r, ok := ruleByID[id]
	if !ok {
		panic(fmt.Sprintf("productionrun: unknown rule %q", id))
	}

	return r
}

// Known reports whether id is a production rule.
func Known(id RuleID) bool { _, ok := ruleByID[id]; return ok }

// Stop is one fired rule.
type Stop struct {
	Rule     RuleID    `json:"rule"`
	Name     string    `json:"name"`
	Class    StopClass `json:"class"`
	Sequence int64     `json:"sequence"`
	Phase    string    `json:"phase"`
	Detail   string    `json:"detail"`
}

func (s Stop) Error() string {
	return fmt.Sprintf("%s %s (%s) at P%06d %s: %s", s.Rule, s.Name, s.Class, s.Sequence, s.Phase, s.Detail)
}

// NewStop fires rule id.
func NewStop(id RuleID, seq int64, phase, format string, args ...any) Stop {
	r := RuleFor(id)

	return Stop{Rule: id, Name: r.Name, Class: r.Class, Sequence: seq, Phase: phase, Detail: fmt.Sprintf(format, args...)}
}

// classRank orders stop classes by severity (0 = most severe).
var classRank = map[StopClass]int{ClassAbort: 0, ClassReview: 1, ClassPause: 2, ClassHumanStop: 3, ClassTerminal: 4}

// Worst orders stops by severity then rule ID.
func Worst(stops []Stop) Stop {
	rank := classRank
	s := append([]Stop(nil), stops...)
	sort.SliceStable(s, func(i, j int) bool {
		if rank[s[i].Class] != rank[s[j].Class] {
			return rank[s[i].Class] < rank[s[j].Class]
		}

		return s[i].Rule < s[j].Rule
	})

	return s[0]
}

type stopSet []Stop

func (s stopSet) Error() string { return Worst(s).Error() }

func fired(stops []Stop) error {
	if len(stops) == 0 {
		return nil
	}

	return stopSet(stops)
}
