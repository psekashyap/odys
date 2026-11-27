// Package campaignrun is the bounded multi-generation Factory-v4 campaign
// controller (design factory-v4-campaign-design-v1).
//
// It drives one generation at a time through a fixed phase sequence,
// records every transition in a hash-chained append-only ledger, derives
// all state from that ledger, holds a single-writer run lock, and stops
// fail-closed on any of the 36 sealed hard-stop rules by writing a STOP
// latch. There is no automatic retry, no re-selection and no repair: the
// controller inspects, it never mutates cluster or host settings.
package campaignrun

import (
	"fmt"
	"sort"
)

// StopClass classifies a hard stop (STOP-CONDITIONS.md).
type StopClass string

const (
	// ClassAbort: campaign integrity or authority broken; the campaign
	// never resumes under this authority.
	ClassAbort StopClass = "CAMPAIGN_ABORT"
	// ClassPause: operational/safety condition; a human verifies the fix,
	// records a resolution and renames the latch.
	ClassPause StopClass = "CAMPAIGN_PAUSE"
	// ClassReview: a scientific/evidence pattern needing a human review
	// decision record.
	ClassReview StopClass = "HUMAN_REVIEW_REQUIRED"
	// ClassTerminal: a normal end (block or campaign complete).
	ClassTerminal StopClass = "TERMINAL"
)

// RuleID names one hard-stop rule (H01..H36) or terminal condition (T1, T2).
type RuleID string

// Rule is one sealed hard-stop rule.
type Rule struct {
	ID    RuleID    `json:"id"`
	Name  string    `json:"name"`
	Class StopClass `json:"class"`
}

// The 36 hard-stop rules, exactly as the sealed design classifies them.
const (
	H01 RuleID = "H01"
	H02 RuleID = "H02"
	H03 RuleID = "H03"
	H04 RuleID = "H04"
	H05 RuleID = "H05"
	H06 RuleID = "H06"
	H07 RuleID = "H07"
	H08 RuleID = "H08"
	H09 RuleID = "H09"
	H10 RuleID = "H10"
	H11 RuleID = "H11"
	H12 RuleID = "H12"
	H13 RuleID = "H13"
	H14 RuleID = "H14"
	H15 RuleID = "H15"
	H16 RuleID = "H16"
	H17 RuleID = "H17"
	H18 RuleID = "H18"
	H19 RuleID = "H19"
	H20 RuleID = "H20"
	H21 RuleID = "H21"
	H22 RuleID = "H22"
	H23 RuleID = "H23"
	H24 RuleID = "H24"
	H25 RuleID = "H25"
	H26 RuleID = "H26"
	H27 RuleID = "H27"
	H28 RuleID = "H28"
	H29 RuleID = "H29"
	H30 RuleID = "H30"
	H31 RuleID = "H31"
	H32 RuleID = "H32"
	H33 RuleID = "H33"
	H34 RuleID = "H34"
	H35 RuleID = "H35"
	H36 RuleID = "H36"

	T1 RuleID = "T1"
	T2 RuleID = "T2"
)

// Rules is the sealed rule table (design STOP-CONDITIONS.md).
var Rules = []Rule{
	{H01, "SELECTOR_VERIFICATION_FAILED", ClassAbort},
	{H02, "FREEZE_OR_CONFIG_HASH_MISMATCH", ClassAbort},
	{H03, "CAMPAIGN_PROVENANCE_MISMATCH", ClassAbort},
	{H04, "CANDIDATE_NOT_SELECTOR_OUTPUT", ClassAbort},
	{H05, "SELECTION_EMPTY", ClassReview},
	{H06, "CONCURRENT_WORLDS", ClassAbort},
	{H07, "UNEXPECTED_CONTROLLER_CONCURRENCY", ClassAbort},
	{H08, "CLEANUP_FAILED", ClassPause},
	{H09, "NAMESPACE_LEAK", ClassPause},
	{H10, "ARCHIVE_INCOMPLETE", ClassReview},
	{H11, "ARCHIVE_UNREADABLE", ClassReview},
	{H12, "ARCHIVE_CHECKSUM_MISMATCH", ClassAbort},
	{H13, "MANIFEST_SIDECAR_MISMATCH", ClassAbort},
	{H14, "FROZEN_DATASET_V1_MUTATION", ClassAbort},
	{H15, "FROZEN_DATASET_V1_1_PRE_V4_MUTATION", ClassAbort},
	{H16, "SCIENTIFIC_VERDICT_REWRITE", ClassAbort},
	{H17, "BLIND_ZERO_FILL_DETECTED", ClassAbort},
	{H18, "TELEMETRY_COLLECTION_FAILURE_BEYOND_CONTRACT", ClassReview},
	{H19, "REQUIRED_TELEMETRY_MISSING", ClassReview},
	{H20, "DQ_SCHEMA_MISMATCH", ClassAbort},
	{H21, "RUNTIME_COHORT_MISMATCH", ClassAbort},
	{H22, "SOURCE_AUTHORITY_DRIFT", ClassAbort},
	{H23, "OLD_DAY6_CAMPAIGN_ACTIVE", ClassPause},
	{H24, "SAFETY_CONTROLLER_INVARIANT", ClassPause},
	{H25, "HOST_RESOURCE_UNSAFE", ClassPause},
	{H26, "UNAUTHORIZED_WRITE", ClassAbort},
	{H27, "EPISODE_RUNNER_FAILED", ClassPause},
	{H28, "DUPLICATE_GENERATION_EXECUTION", ClassAbort},
	{H29, "LEDGER_INTEGRITY_FAILED", ClassAbort},
	{H30, "IN_FLIGHT_INTERRUPTED", ClassReview},
	{H31, "AUTHORIZATION_BOUNDARY", ClassPause},
	{H32, "DQ_OUTCOME_PATTERN", ClassReview},
	{H33, "TRAINABLE_EXCLUDE", ClassReview},
	{H34, "SELECTOR_DQ_NOVELTY_DISAGREEMENT", ClassReview},
	{H35, "DAY7B_BOUNDARY", ClassAbort},
	{H36, "NON_HEALTHY_SCENARIO", ClassAbort},
	{T1, "BLOCK_COMPLETE", ClassTerminal},
	{T2, "CAMPAIGN_COMPLETE", ClassTerminal},
}

var ruleByID = func() map[RuleID]Rule {
	m := map[RuleID]Rule{}
	for _, r := range Rules {
		m[r.ID] = r
	}

	return m
}()

// RuleFor returns the rule with id; an unknown id is a programming error.
func RuleFor(id RuleID) Rule {
	r, ok := ruleByID[id]
	if !ok {
		panic(fmt.Sprintf("campaignrun: unknown rule %q", id))
	}

	return r
}

// HardStopRules are the 36 H rules (terminal conditions excluded).
func HardStopRules() []Rule {
	out := []Rule{}
	for _, r := range Rules {
		if r.Class != ClassTerminal {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })

	return out
}

// Stop is one fired rule.
type Stop struct {
	Rule       RuleID    `json:"rule"`
	Name       string    `json:"name"`
	Class      StopClass `json:"class"`
	Generation int64     `json:"generation"`
	Phase      string    `json:"phase"`
	Detail     string    `json:"detail"`
}

func (s Stop) Error() string {
	return fmt.Sprintf("%s %s (%s) at G%d %s: %s", s.Rule, s.Name, s.Class, s.Generation, s.Phase, s.Detail)
}

// NewStop fires rule id.
func NewStop(id RuleID, g int64, phase, format string, args ...any) Stop {
	r := RuleFor(id)

	return Stop{Rule: id, Name: r.Name, Class: r.Class, Generation: g, Phase: phase, Detail: fmt.Sprintf(format, args...)}
}

// Worst orders stops by class severity (ABORT > REVIEW > PAUSE > TERMINAL)
// then rule ID, so the recorded primary stop is deterministic.
func Worst(stops []Stop) Stop {
	rank := map[StopClass]int{ClassAbort: 0, ClassReview: 1, ClassPause: 2, ClassTerminal: 3}
	s := append([]Stop(nil), stops...)
	sort.SliceStable(s, func(i, j int) bool {
		if rank[s[i].Class] != rank[s[j].Class] {
			return rank[s[i].Class] < rank[s[j].Class]
		}

		return s[i].Rule < s[j].Rule
	})

	return s[0]
}
