package qualsup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// ScorecardSchema is the per-case scientific scorecard.
const ScorecardSchema = "arena.day9.qualification-scorecard.v1"

// NotMeasured marks a field no pipeline component measures; it is never
// filled with an estimate.
const NotMeasured = "NOT_MEASURED"

// Scorecard is one case's record. Engineering coverage (the case ran and
// was diagnosed) and scientific yield (an admitted episode) are separate:
// a failed episode is a diagnostic record and is never relabelled trainable.
type Scorecard struct {
	Schema          string           `json:"schema"`
	CampaignID      string           `json:"campaign_id"`
	CaseID          string           `json:"case_id"`
	Family          string           `json:"family"`
	ActuatorID      string           `json:"actuator_id"`
	WorldGroup      string           `json:"world_group"`
	Kind            string           `json:"kind"`
	SourceRevision  string           `json:"source_revision"`
	ImageDigest     string           `json:"runtime_image_digest"`
	ClusterUID      string           `json:"cluster_uid"`
	CaseRoot        string           `json:"case_root"`
	CaseLedgerHead  string           `json:"case_ledger_head_sha256"`
	Outcome         string           `json:"outcome"`
	StopRules       []string         `json:"stop_rules"`
	Reasons         []string         `json:"reasons"`
	Slots           []SlotScore      `json:"slots"`
	CleanupVerdict  string           `json:"cleanup_verdict"`
	CleanupCause    string           `json:"cleanup_root_cause"`
	RecoveryActions []RecoveryRecord `json:"recovery_actions"`
	CustodyOK       *bool            `json:"custody_ok"`
	// EngineeringCovered: the case ran and its outcome is diagnosed
	// (every outcome but a refused start).
	EngineeringCovered bool `json:"engineering_covered"`
	// ScientificEligible / ScientificReview: see Classification.
	ScientificEligible int `json:"scientific_eligible_episodes"`
	ScientificReview   int `json:"scientific_review_episodes"`
	// ScientificAdmitted counts the episodes admitted to the scientific
	// dataset (C10): closed ACCEPTED/INCLUDE with a TRAINABLE external
	// ELIGIBLE verdict, an established Q01 evaluation when gated, and both
	// sealed trees uploaded and read back off-VM. Nothing else is admitted.
	ScientificAdmitted int `json:"scientific_admitted_episodes"`
	// LocalResearch (C11): the campaign ran in local-research mode;
	// ScientificAdmitted is then 0 by construction. LocalResearchTrainable
	// counts the episodes every canonical gate passed whose canonical
	// INCLUDE was withheld (LocalResearchEligibility).
	LocalResearch          bool `json:"local_research"`
	LocalResearchTrainable int  `json:"local_research_trainable_episodes"`
	// ScientificQ01Rejected: see Classification.
	ScientificQ01Rejected int      `json:"scientific_q01_rejected_episodes"`
	DetectionDelay        string   `json:"detection_delay"`
	RemainingBlockers     []string `json:"remaining_blockers"`
}

// SlotScore is one slot's scientific record (from the case root and the
// slot's external DQ report; NOT_MEASURED where nothing measures it).
type SlotScore struct {
	Slot               string            `json:"slot"`
	EpisodeID          string            `json:"episode_id,omitempty"`
	Seed               int64             `json:"seed,omitempty"`
	WorldBundle        string            `json:"world_bundle_sha256,omitempty"`
	Mode               string            `json:"episode_mode,omitempty"`
	GateA              string            `json:"gate_a,omitempty"`
	Outcome            string            `json:"slot_outcome,omitempty"`
	Disposition        string            `json:"disposition,omitempty"`
	ExternalDQ         string            `json:"external_dq,omitempty"`
	FaultLines         [][]string        `json:"fault_application_effect_recovery,omitempty"`
	TelemetryIntegrity string            `json:"telemetry_integrity"`
	Captures           map[string]string `json:"captures,omitempty"`
	ScientificReqs     map[string]string `json:"scientific_requirements,omitempty"`
	BaselineWindow     []string          `json:"baseline_window,omitempty"`
	RecoveryDuration   string            `json:"recovery_duration"`
}

// BuildScorecard assembles a case's scorecard from recorded evidence only.
func BuildScorecard(m Manifest, c Case, cs CaseState, class Classification, cl CleanupRecord, ledger []Entry) Scorecard {
	sc := Scorecard{Schema: ScorecardSchema, CampaignID: m.CampaignID, CaseID: c.CaseID, Family: c.Family, ActuatorID: c.ActuatorID, WorldGroup: c.WorldGroup,
		Kind: c.Kind, SourceRevision: m.SourceRevision, ImageDigest: m.RuntimeImageDigest, ClusterUID: m.Cluster.ClusterUID, CaseRoot: c.Root,
		CaseLedgerHead: cs.LedgerHead, Outcome: class.Outcome, StopRules: class.Rules, Reasons: class.Reasons, CleanupVerdict: cl.Verdict,
		CleanupCause: cl.Cause, ScientificEligible: class.ScientificEligible, ScientificReview: class.ScientificReview, ScientificQ01Rejected: class.ScientificQ01Rejected,
		EngineeringCovered: !class.RootMissing, DetectionDelay: "NOT_APPLICABLE: no detector is under test (pilot contract brain_remediation_under_test=NO)"}
	var custodied map[string]bool
	for _, e := range ledger {
		if e.CaseID != c.CaseID {
			continue
		}
		switch e.Kind {
		case KindRecoveryAttempt:
			var r RecoveryRecord
			if json.Unmarshal(e.Data, &r) == nil {
				sc.RecoveryActions = append(sc.RecoveryActions, r)
			}
		case KindCustody:
			var r CustodyRecord
			if json.Unmarshal(e.Data, &r) == nil {
				ok := r.OK
				sc.CustodyOK = &ok
				custodied = map[string]bool{}
				failed := map[string]bool{}
				for _, t := range r.Trees {
					if t.RuleID != "" {
						failed[t.Slot] = true
					}
					custodied[t.Slot] = !failed[t.Slot]
				}
			}
		}
	}
	if m.LocalResearch != nil {
		sc.LocalResearch = true
		for _, e := range LocalResearchEligibility(cs, custodied).Slots {
			if e.Verdict == LocalResearchTrainable {
				sc.LocalResearchTrainable++
			}
		}
	}
	for _, s := range cs.Slots {
		if m.LocalResearch != nil {
			break // C11: no canonical admission in local-research mode (defence in depth: no INCLUDE exists)
		}
		if s.Consumed && s.Outcome == "ACCEPTED" && s.OutcomeClass == "INCLUDE" && s.Disposition == "TRAINABLE" && s.Eligible &&
			(!s.GateAStarted && s.GateAState == "" || s.Q01Established) && (s.Uploaded || custodied[production.ProductionID(s.Sequence)]) {
			sc.ScientificAdmitted++
		}
	}
	for _, s := range cs.Slots {
		if !s.Consumed {
			continue
		}
		pid := production.ProductionID(s.Sequence)
		ss := SlotScore{Slot: pid, EpisodeID: s.EpisodeID, Mode: s.Mode, GateA: s.GateAState, Outcome: s.Outcome, Disposition: s.Disposition,
			ExternalDQ: s.ExternalDQ, TelemetryIntegrity: NotMeasured, RecoveryDuration: NotMeasured}
		ss.Seed, ss.WorldBundle = s.Seed, s.WorldBundle
		dqPath := filepath.Join(production.Layout{Root: c.Root}.PrivateDir(s.Sequence), "external-dq", "out", "dq.json")
		if raw, err := os.ReadFile(dqPath); err == nil {
			var d struct {
				TelemetryIntegrity string `json:"telemetry_integrity"`
				Facts              struct {
					Recorded struct {
						FaultLines [][]string `json:"fault_lines"`
					} `json:"recorded"`
					Telemetry map[string]struct {
						Status string   `json:"status"`
						Window []string `json:"window"`
					} `json:"run_telemetry_captures"`
					Logs map[string]struct {
						Status string `json:"capture_status"`
					} `json:"raw_log_captures"`
				} `json:"facts"`
				Requirements map[string]struct {
					Status string `json:"status"`
				} `json:"requirements"`
			}
			if json.Unmarshal(raw, &d) == nil {
				ss.TelemetryIntegrity, ss.FaultLines = d.TelemetryIntegrity, d.Facts.Recorded.FaultLines
				ss.Captures, ss.ScientificReqs = map[string]string{}, map[string]string{}
				for k, v := range d.Facts.Telemetry {
					ss.Captures["telemetry_"+k] = v.Status
					if k == "baseline" {
						ss.BaselineWindow = v.Window
					}
				}
				for k, v := range d.Facts.Logs {
					ss.Captures["logs_"+k] = v.Status
				}
				for _, k := range []string{"SCIENTIFIC_CONSISTENCY", "JOURNAL", "JOURNAL_PHASE_BINDING", "TRACE_SPANS_NO_LOSS", "SAFETY_CLEANUP", "SAFETY_GUARD",
					"PROM_WINDOW_COVERAGE", "ID_SCENARIO", "ID_TRUTH", "SEAL"} {
					if r, ok := d.Requirements[k]; ok {
						ss.ScientificReqs[k] = r.Status
					}
				}
			}
		}
		ss.RecoveryDuration = recoveryDuration(production.Layout{Root: c.Root}.PrivateDir(s.Sequence), s.EpisodeID)
		sc.Slots = append(sc.Slots, ss)
	}
	sc.RemainingBlockers = blockersFor(class, cl)
	if m.LocalResearch != nil {
		sc.RemainingBlockers = append(sc.RemainingBlockers, "local research (arena.d9.local-research.v1): no canonical admission; custody is local, not independent off-VM")
	}

	return sc
}

// recoveryDuration is the evaluator truth's injection-to-recovery-complete
// span when the truth records both; otherwise NOT_MEASURED.
func recoveryDuration(privDir, episodeID string) string {
	raw, err := os.ReadFile(filepath.Join(privDir, "experiment-truth", episodeID+".json"))
	if err != nil {
		return NotMeasured
	}
	var t struct {
		InjectionTime    *time.Time `json:"injection_time"`
		RecoveryComplete *time.Time `json:"recovery_complete"`
	}
	if json.Unmarshal(raw, &t) != nil || t.InjectionTime == nil || t.RecoveryComplete == nil || t.RecoveryComplete.Before(*t.InjectionTime) {
		return NotMeasured
	}

	return t.RecoveryComplete.Sub(*t.InjectionTime).String() + " (injection to recovery complete, evaluator truth)"
}

func blockersFor(class Classification, cl CleanupRecord) []string {
	var b []string
	switch class.Outcome {
	case OutcomePass:
		if class.ScientificReview > 0 {
			b = append(b, "Q01: a gated episode is REVIEW: no pre-registered Q01 record, or its arena.d9.q01.v1 evaluation did not PASS (see the slot's Q01 verdict)")
		}
	case OutcomeNotQualified:
		b = append(b, "Gate-A NOT_QUALIFIED for this attempt (never retried; a new case needs new authority)")
	case OutcomeFunctionalFail:
		b = append(b, "the episode is not scientifically eligible (diagnostic record only)")
	case OutcomeAdmissionRefused:
		b = append(b, "external DQ verdict missing or disagreeing (X01/X03)")
	case OutcomeCleanupFailed:
		b = append(b, "the case's own teardown was not verified by its controller")
	}
	if cl.Verdict == CleanupUnresolved {
		b = append(b, "FAILED_CLEANUP_UNRESOLVED: environment quarantined ("+cl.Cause+")")
	}

	return b
}
