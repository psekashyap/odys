package qualsup

import (
	"errors"
	"fmt"
	"github.com/psekashyap/odys/arena/internal/factory/q01"
	"os"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// Case outcomes. The case root's own verdict is preserved verbatim in the
// classification (stops, slot closings); the outcome only groups it.
const (
	// OutcomePass: the authorized scope completed with no failing stop.
	OutcomePass = "PASS"
	// OutcomeNotQualified: the slot's Gate-A was NOT_QUALIFIED (G01).
	OutcomeNotQualified = "NOT_QUALIFIED"
	// OutcomeFunctionalFail: the episode ran but the external verdict is
	// not eligible, or the family effect was not observed (F03).
	OutcomeFunctionalFail = "FUNCTIONAL_FAIL"
	// OutcomeAdmissionRefused: the external DQ verdict is missing or
	// disagrees (X01/X03).
	OutcomeAdmissionRefused = "ADMISSION_REFUSED"
	// OutcomeInconclusive: evidence incomplete or a budget ran out.
	OutcomeInconclusive = "INCONCLUSIVE"
	// OutcomeCleanupFailed: the case's own teardown was not verified (H08/H09).
	OutcomeCleanupFailed = "CLEANUP_FAILED"
	// OutcomeEngineeringFail: the case could not run as designed (runner,
	// receipt, guard, binding or a refused start).
	OutcomeEngineeringFail = "ENGINEERING_FAIL"
	// OutcomeCustodyFail: a seal re-verify or an off-VM read-back failed.
	OutcomeCustodyFail = "CUSTODY_FAIL"
	// OutcomeEnvironmentHazard: a host/cluster condition that is not
	// case-scoped (disk, host resources, concurrency, safety invariant).
	OutcomeEnvironmentHazard = "ENVIRONMENT_HAZARD"
	// OutcomeAbort: a production ABORT (integrity or authority broken).
	OutcomeAbort = "ABORT"
)

// rank orders outcomes: the worst stop decides.
var rank = map[string]int{OutcomePass: 0, OutcomeInconclusive: 1, OutcomeFunctionalFail: 2, OutcomeNotQualified: 3, OutcomeAdmissionRefused: 4,
	OutcomeEngineeringFail: 5, OutcomeCleanupFailed: 6, OutcomeCustodyFail: 7, OutcomeEnvironmentHazard: 8, OutcomeAbort: 9}

// ruleOutcome maps a non-ABORT stop rule onto an outcome; ABORT-class
// rules are always OutcomeAbort.
var ruleOutcome = map[productionrun.RuleID]string{
	"G01": OutcomeNotQualified,
	"F03": OutcomeFunctionalFail,
	"X01": OutcomeAdmissionRefused, "X03": OutcomeAdmissionRefused,
	"H10": OutcomeInconclusive, "H11": OutcomeInconclusive, "H18": OutcomeInconclusive, "H19": OutcomeInconclusive, "H30": OutcomeInconclusive,
	"H32": OutcomeInconclusive, "H33": OutcomeInconclusive, "H34": OutcomeInconclusive, "E01": OutcomeInconclusive, "E02": OutcomeInconclusive,
	"B01": OutcomeInconclusive, "B02": OutcomeInconclusive,
	"H08": OutcomeCleanupFailed, "H09": OutcomeCleanupFailed,
	"H27": OutcomeEngineeringFail, "F01": OutcomeEngineeringFail, "G02": OutcomeEngineeringFail, "B03": OutcomeEngineeringFail, "B04": OutcomeEngineeringFail,
	"C01": OutcomeCustodyFail, "C02": OutcomeCustodyFail,
	"H23": OutcomeEnvironmentHazard, "H24": OutcomeEnvironmentHazard, "H25": OutcomeEnvironmentHazard, "D01": OutcomeEnvironmentHazard, "D02": OutcomeEnvironmentHazard,
}

// endOfScope are stops that end an authorized scope without failing it:
// Q01 (every gated episode is REVIEW, by design), S01 (the Gate-A-only
// scope's human stop, or a human STOP), H31 (the authorized scope is done).
var endOfScope = map[productionrun.RuleID]bool{"Q01": true, "S01": true, "H31": true}

// SlotState is one slot of a case root, as its ledger records it.
type SlotState struct {
	Sequence       int64    `json:"sequence"`
	EpisodeID      string   `json:"episode_id,omitempty"`
	Seed           int64    `json:"seed,omitempty"`
	WorldBundle    string   `json:"world_bundle_sha256,omitempty"`
	Mode           string   `json:"episode_mode,omitempty"`
	FaultFamily    string   `json:"fault_family,omitempty"`
	Consumed       bool     `json:"consumed"`
	GateAState     string   `json:"gate_a_state,omitempty"`
	GateARule      string   `json:"gate_a_rule,omitempty"`
	Closed         bool     `json:"closed"`
	Outcome        string   `json:"outcome,omitempty"`
	OutcomeClass   string   `json:"outcome_class,omitempty"`
	StopRule       string   `json:"stop_rule,omitempty"`
	Disposition    string   `json:"disposition,omitempty"`
	Reasons        []string `json:"reasons,omitempty"`
	ExternalDQ     string   `json:"external_dq,omitempty"`
	ExternalRule   string   `json:"external_rule,omitempty"`
	ExternalReason []string `json:"external_reasons,omitempty"`
	Eligible       bool     `json:"external_eligible"`
	EpisodeSeal    string   `json:"episode_manifest_sha256,omitempty"`
	PrivateSeal    string   `json:"private_manifest_sha256,omitempty"`
	Uploaded       bool     `json:"uploaded_by_controller"`
	// Q01Established: the slot's Q01 contract evaluation passed (C10);
	// Q01Outcome is its outcome (PASS, INCONCLUSIVE, REJECT; empty when
	// not evaluated). GateAStarted marks a gated slot.
	Q01Established bool   `json:"q01_established"`
	Q01Outcome     string `json:"q01_outcome,omitempty"`
	GateAStarted   bool   `json:"gate_a_started"`
	// LocalResearchWithheld (C11): the closing record's explicit mark.
	LocalResearchWithheld bool `json:"local_research_withheld"`
	// C14-COMPOUND (omitted for every other slot): member B's family and
	// Gate-A stage, and whether the q01c contract established quiescence.
	CompoundFamily  string `json:"compound_family,omitempty"`
	GateABStarted   bool   `json:"gate_a_b_started,omitempty"`
	GateABState     string `json:"gate_a_b_state,omitempty"`
	GateABRule      string `json:"gate_a_b_rule,omitempty"`
	Q01CEstablished bool   `json:"q01c_established,omitempty"`
}

// CaseState is the case root's own record.
type CaseState struct {
	Root          string               `json:"root"`
	LedgerHead    string               `json:"ledger_head_sha256"`
	LedgerEntries int                  `json:"ledger_entries"`
	Stops         []productionrun.Stop `json:"stops"`
	Aborted       bool                 `json:"aborted"`
	InFlight      bool                 `json:"in_flight"`
	Slots         []SlotState          `json:"slots"`
}

// Inspector reads a case root.
type Inspector interface {
	Inspect(root string) (CaseState, error)
}

// StatusInspector reads a case root with productionrun.Status (read-only
// replay; it writes nothing).
type StatusInspector struct{}

// q01Established reports a slot's established Q01 evaluation under any
// contract this code evaluates (v1, or v2 from C12).
func q01Established(q *productionrun.QuiescenceRecord) bool {
	return q != nil && q.Established && q01.KnownContract(q.Contract)
}

// Inspect replays the root.
func (StatusInspector) Inspect(root string) (CaseState, error) {
	cs := CaseState{Root: root}
	if _, err := os.Stat(d9live.BindingPath(root)); err != nil {
		return cs, fmt.Errorf("%s is not a Day 9 root: %w", root, err)
	}
	st, l, err := productionrun.Status(root, productionrun.ModeLive)
	if err != nil {
		return cs, err
	}
	cs.LedgerHead, cs.LedgerEntries, cs.Stops, cs.Aborted, cs.InFlight = l.HeadSHA256(), l.Len(), append([]productionrun.Stop{}, st.Stops...), st.Aborted, st.InFlight() != nil
	seqs := make([]int64, 0, len(st.Gens))
	for s := range st.Gens {
		seqs = append(seqs, s)
	}
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
	for _, s := range seqs {
		g := st.Gens[s]
		ss := SlotState{Sequence: s, Consumed: g.Consumed(), Closed: g.Closed, Uploaded: st.Uploaded[s]}
		if g.Selected != nil {
			ss.EpisodeID, ss.Mode, ss.FaultFamily = g.Selected.EpisodeID, string(g.Selected.EpisodeMode), g.Selected.FaultFamily
			ss.Seed, ss.WorldBundle = g.Selected.Seed, g.Selected.WorldBundleSHA256
		}
		if g.GateA != nil {
			ss.GateAState, ss.GateARule = g.GateA.State, g.GateA.RuleID
		}
		if q := g.Quiescence; q != nil {
			ss.Q01Established, ss.Q01Outcome = q01Established(q), q.Outcome
		}
		ss.GateAStarted = g.GateAStarted
		if g.IsCompound() {
			ss.CompoundFamily, ss.GateABStarted = g.Selected.CompoundFamily, g.GateABStarted
			if g.GateAB != nil {
				ss.GateABState, ss.GateABRule = g.GateAB.State, g.GateAB.RuleID
			}
			if q := g.Quiescence; q != nil {
				ss.Q01CEstablished = q.Established && q.Contract == productionrun.CompoundQuiescenceContract
			}
		}
		if c := g.Closing; c != nil {
			ss.Outcome, ss.OutcomeClass, ss.StopRule, ss.Disposition = c.Outcome, c.OutcomeClass, string(c.StopRule), c.Disposition
			ss.Reasons, ss.EpisodeSeal, ss.PrivateSeal = c.Reasons, c.EpisodeManifestSHA256, c.PrivateManifestSHA256
			ss.LocalResearchWithheld = c.LocalResearchWithheld
		}
		if x := g.ExternalDQ; x != nil {
			ss.ExternalDQ, ss.ExternalRule, ss.ExternalReason, ss.Eligible = x.Verdict.ExternalVerdict, x.Verdict.RuleID, x.Verdict.Reasons, x.Verdict.Eligible
		}
		cs.Slots = append(cs.Slots, ss)
	}

	return cs, nil
}

// Classification is the supervisor's grouping of a case's own verdict.
type Classification struct {
	Outcome string   `json:"outcome"`
	Rules   []string `json:"rules"`
	Reasons []string `json:"reasons"`
	// ScientificEligible / ScientificReview count consumed episode slots
	// whose external verdict is ELIGIBLE (TRAINABLE disposition) and,
	// among them, the ones closed REVIEW (Q01: never INCLUDE until a human
	// decides). Engineering coverage and dataset yield are reported apart.
	ScientificEligible int `json:"scientific_eligible"`
	ScientificReview   int `json:"scientific_review"`
	// ScientificQ01Rejected counts eligible slots whose Q01 evaluation was
	// REJECT (a measured violation or contradictory evidence), reported
	// apart from an ordinary REVIEW (C10).
	ScientificQ01Rejected int `json:"scientific_q01_rejected"`
	EpisodesRun           int `json:"episodes_run"`
	// RootMissing: the case process created no root (refused before any
	// ledger record).
	RootMissing bool `json:"root_missing"`
	// HumanStop: a human STOP (S01) ended a pilot case; the campaign halts
	// for the human (R5-F5). For a Gate-A-only case S01 is its designed end.
	HumanStop bool `json:"human_stop"`
}

// Classify groups a case's verdict (the root decides; the case process's
// exit status is recorded separately). A missing or unreadable root is an
// engineering failure (the case could not start), never a pass.
func Classify(kind string, cs CaseState, inspectErr error) Classification {
	c := Classification{Outcome: OutcomePass}
	worse := func(o, why string) {
		if rank[o] > rank[c.Outcome] {
			c.Outcome = o
		}
		c.Reasons = append(c.Reasons, why)
	}
	if inspectErr != nil {
		c.RootMissing = errors.Is(inspectErr, os.ErrNotExist)
		worse(OutcomeEngineeringFail, "case root unreadable or absent: "+inspectErr.Error())

		return c
	}
	if cs.InFlight {
		worse(OutcomeInconclusive, "a slot is still in flight in the case root (interrupted case)")
	}
	for _, s := range cs.Stops {
		c.Rules = append(c.Rules, string(s.Rule))
		switch {
		case s.Class == productionrun.ClassAbort:
			worse(OutcomeAbort, fmt.Sprintf("%s %s (production ABORT)", s.Rule, s.Name))
		case s.Rule == "S01" && kind == KindPilot:
			c.HumanStop = true
			worse(OutcomeInconclusive, fmt.Sprintf("%s %s (a human STOP in a pilot case: the campaign halts for the human)", s.Rule, s.Name))
		case endOfScope[s.Rule]:
			c.Reasons = append(c.Reasons, fmt.Sprintf("%s %s (end of the authorized scope)", s.Rule, s.Name))
		case ruleOutcome[s.Rule] != "":
			worse(ruleOutcome[s.Rule], fmt.Sprintf("%s %s", s.Rule, s.Name))
		default:
			worse(OutcomeInconclusive, fmt.Sprintf("%s %s (unmapped stop: not a pass)", s.Rule, s.Name))
		}
	}
	if cs.Aborted && c.Outcome != OutcomeAbort {
		worse(OutcomeAbort, "the case root is ABORTED")
	}
	ran, gateQualified := 0, false
	for _, s := range cs.Slots {
		if s.GateAState == "QUALIFIED" {
			gateQualified = true
		}
		if !s.Consumed {
			continue
		}
		if s.Mode == "" || s.Outcome == "GATE_A_NOT_QUALIFIED" || (kind == KindGateAOnly) {
			continue
		}
		if s.ExternalDQ == "" && s.Outcome == "ACCEPTED" {
			worse(OutcomeAdmissionRefused, fmt.Sprintf("P%06d accepted without an external verdict", s.Sequence))
		}
		if s.ExternalDQ != "" || s.Outcome == "ACCEPTED" {
			ran++
		}
		if s.Outcome == "ACCEPTED" && s.Disposition == "TRAINABLE" && s.Eligible {
			c.ScientificEligible++
			if strings.HasPrefix(s.OutcomeClass, "REVIEW") && !s.LocalResearchWithheld {
				c.ScientificReview++
			}
			if s.Q01Outcome == q01.OutcomeReject {
				c.ScientificQ01Rejected++
				c.Reasons = append(c.Reasons, fmt.Sprintf("P%06d %s: Q01 REJECT (measured violation or contradictory evidence; never admitted)", s.Sequence, s.FaultFamily))
			}
		}
		if s.Outcome == "ACCEPTED" && (s.Disposition != "TRAINABLE" || !s.Eligible) {
			worse(OutcomeFunctionalFail, fmt.Sprintf("P%06d %s external %s disposition %s: %s", s.Sequence, s.FaultFamily, s.ExternalDQ, s.Disposition,
				strings.Join(append(append([]string{}, s.Reasons...), s.ExternalReason...), "; ")))
		}
	}
	c.EpisodesRun = ran
	switch kind {
	case KindGateAOnly:
		if !gateQualified && c.Outcome == OutcomePass {
			worse(OutcomeNotQualified, "no Gate-A of the case QUALIFIED")
		}
	case KindPilot:
		if ran == 0 && c.Outcome == OutcomePass {
			worse(OutcomeInconclusive, "no episode ran in the authorized scope")
		}
	}
	sort.Strings(c.Rules)

	return c
}
