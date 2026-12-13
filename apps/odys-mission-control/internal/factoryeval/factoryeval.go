// Package factoryeval is the read-only reader of the evaluator-private
// records of one sealed Factory V2 episode (export kind FACTORY_V2_EPISODE):
// the lifecycle record and its hash-chained events, the stage
// seal, the sealed experiment truth taken from the CP6 archive, the dataset
// record, the fault journals, the materialized world, the guard ledger, the
// evidence pack's scenario entry and the independent evaluator's sequence evaluation.
//
// Every record is checked against its producer's own integrity rule (the
// lifecycle content stamp and event chain, the stage seal, the truth seal,
// the evaluation content stamps) and against the others (episode id,
// archive, BrainView and truth digests). Nothing is recomputed: verdicts,
// eligibility and scores are shown as recorded. Day 9 constructs (Q01, DQ,
// cases, slots) do not exist for a Factory V2 episode and are never mapped.
//
// This package is evaluator-only: the exporter uses it to verify and to
// derive the truth tokens of the pre-seal scan, and the evaluator server to
// serve the Evaluator panels. The Brain server never links it
// (internal/boundary_test.go).
package factoryeval

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/arenafmt"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/science"
)

// Producer schemas this reader accepts.
const (
	LifecycleSchema    = "odys.factory.v2.episode.v1"
	ScenariosSchema    = "odys.evidence-pack.scenarios.v1"
	SequenceEvalSchema = "odys.decision-sequence-eval.v1"
	// SequenceEval5sSchema is the 5 s evaluation the evaluator writes
	// (factory/decision_eval.py: the sequence rules plus binding to either sealed Brain view and
	// the grid step of the bound view); its view_binding names the bound
	// view, which must be one of this episode's sealed views.
	SequenceEval5sSchema = "odys.decision-sequence-eval.5s.v1"
	IntakeSchema         = "odys.decision-sequence-eval.intake.v1"
	GovSequenceSchema    = "odys.governance.sequence.v1"
	// ScenarioEntrySchema wraps the one SCENARIOS.json entry the exporter
	// copies (the pack file may name other episodes).
	ScenarioEntrySchema = "odys.eval.factory-scenario-entry.v1"
)

// PostSealV2Schema is the separately versioned post-seal leakage verdict
// (rule LEAK-VERDICT-V2, factory/post_seal_leakage.py; docs/EVALUATION.md#leak-verdict-v2),
// written by the independent evaluator beside the
// sequence evaluation it is bound to (PostSealV2Member). It is accepted by
// this exact schema and rule only.
const (
	PostSealV2Schema = "odys.post-seal-leakage.v2"
	PostSealV2Rule   = "LEAK-VERDICT-V2"
	PostSealV2Member = "eval-seq/POST-SEAL-LEAKAGE.v2.json"
)

// ErrRefused wraps every refusal.
var ErrRefused = errors.New("factoryeval: refused")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRefused, fmt.Sprintf(format, args...))
}

var (
	hex64     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	arenaID   = regexp.MustCompile(`^ep-[0-9a-f]{20}$`)
	sumsLine  = regexp.MustCompile(`^([0-9a-f]{64})  ([A-Za-z0-9._/-]{1,240})$`)
	shortCode = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,2}$`)
)

// Sources are the raw bytes of one episode's evaluator records.
type Sources struct {
	Lifecycle   []byte // lifecycle/EPISODE.json
	Events      []byte // lifecycle/EVENTS.jsonl
	StageSums   []byte // run/state/SHA256SUMS
	Truth       []byte // CP6 archive member evaluator/truth.json (canonical)
	TruthSeal   string // the archive's truth seal ("sha256:<hex>")
	Dataset     []byte // run/state/run/dataset/<ep>.json
	Journals    map[string][]byte
	World       []byte // run/state/run/world-artifacts/worlds/materialized-<digest>.json (optional)
	WorldDigest string
	GuardLedger []byte // run/state/GUARD-LEDGER.jsonl (optional, with GuardResult)
	GuardResult []byte
	Scenario    []byte // odys.eval.factory-scenario-entry.v1
	SeqEval     []byte // eval-seq/SEQUENCE-EVALUATION.json (optional)
	Intake      []byte // eval-seq/INTAKE.json (optional, with SeqEval)
	PostSealV2  []byte // eval-seq/POST-SEAL-LEAKAGE.v2.json (optional, only with SeqEval)
	GovSequence []byte // governance-seq/SEQUENCE-GOVERNANCE.json (optional)
}

// Expect are the facts the caller verified independently (the exporter from
// the CP6 archive, the evaluator server from the export provenance).
type Expect struct {
	EpisodeID       string
	ArchiveSHA256   string
	BrainViewSHA256 string
	// BrainView5sSHA256 is the verified archive's dual-cadence member
	// brain/brainview-5s.json ("" when the archive has none, as every
	// 72427b7 archive).
	BrainView5sSHA256 string
}

// Plane5s is the dual-cadence Brain plane of one episode as the dataset
// record states it (arena brainview.Plane5sStatus): ARCHIVED with the
// digest of the archived BRAIN_5S view, or why the episode has no named
// 5 s view. Status "" is a record without a Brain plane (72427b7).
type Plane5s struct {
	Status string `json:"status"`
	SHA256 string `json:"sha256,omitempty"`
	// Exported: the dataset record lets the 5 s view enter the Brain
	// partition (ARCHIVED and bound to the archive member); every other
	// status is shown with its recorded reason. The exporter also requires
	// the evidence pack to export the view: when it does not, the view is
	// withheld (Withheld names why, WithheldReason is the chain's reason;
	// evaluator side only) and the bundle has no 5 s projection.
	Exported       bool   `json:"exported"`
	Withheld       string `json:"withheld,omitempty"`
	WithheldReason string `json:"withheld_reason,omitempty"`
}

// Plane 5 s statuses (arena brainview.Plane5sStatuses). READ_TIMEOUT is the
// arena candidate 7a60ec51's (a Brain-step read cut by its
// deadline or the Brain-plane budget); like every non-ARCHIVED status it
// names no 5 s view and is never exported.
const (
	Plane5sArchived = "ARCHIVED"
	Plane5sWithheld = "WITHHELD"
)

var plane5sStatuses = map[string]bool{Plane5sArchived: true, Plane5sWithheld: true, "NOT_READ": true, "READ_FAILED": true,
	"THIN_MISMATCH": true, "BUILD_REFUSED": true, "DROPPED_ARCHIVE_CONTRACT": true, "DROPPED_READER_REFUSED": true, "READ_TIMEOUT": true}

// plane5sOf binds the dataset record's Brain plane to the verified archive:
// ARCHIVED names exactly the archive's 5 s member; WITHHELD has an archived
// member that the record does not name (it is never exported); every other
// status, and a record without a Brain plane, has no member and no digest.
func plane5sOf(status, sha, archived string) (Plane5s, error) {
	switch {
	case status == "" && sha == "" && archived == "":
		return Plane5s{}, nil
	case !plane5sStatuses[status]:
		return Plane5s{}, fmt.Errorf("brainview_5s_status %q", status)
	case status == Plane5sArchived:
		if !hex64.MatchString(sha) || sha != archived {
			return Plane5s{}, errors.New("brainview_5s_sha256 is not the archive's brain/brainview-5s.json")
		}

		return Plane5s{Status: status, SHA256: sha, Exported: true}, nil
	case sha != "":
		return Plane5s{}, fmt.Errorf("brainview_5s_sha256 present with status %s", status)
	case status == Plane5sWithheld:
		if archived == "" {
			return Plane5s{}, errors.New("WITHHELD without an archived 5 s view")
		}

		return Plane5s{Status: status}, nil
	case archived != "":
		return Plane5s{}, fmt.Errorf("status %s with an archived 5 s view", status)
	}

	return Plane5s{Status: status}, nil
}

// Lifecycle is the mapped part of odys.factory.v2.episode.v1.
type Lifecycle struct {
	Schema                 string      `json:"schema"`
	ContentSHA256          string      `json:"content_sha256"`
	ExperimentID           string      `json:"experiment_id"`
	ExecutionMode          string      `json:"execution_mode"`
	Outcome                string      `json:"outcome"`
	WorkflowStatus         string      `json:"workflow_status"`
	ExperimentSuccess      bool        `json:"experiment_success"`
	FactoryAutoRemediation bool        `json:"factory_auto_remediation"`
	Seed                   json.Number `json:"seed"` // filled exactly (it was untagged: encoding/json matched "seed" case-insensitively)
	SpecSHA256             string      `json:"spec_sha256"`
	Profile                struct {
		ProfileID string `json:"profile_id"`
		SHA256    string `json:"sha256"`
		Version   int    `json:"version"`
	} `json:"profile"`
	Events struct {
		Count int    `json:"count"`
		Head  string `json:"head"`
	} `json:"events"`
	Evidence struct {
		Sealed struct {
			Files  int    `json:"files"`
			SHA256 string `json:"sha256"`
			Status string `json:"status"`
		} `json:"sealed"`
		VerdictSHA256 string `json:"verdict_sha256"`
	} `json:"evidence"`
	EpisodeResult struct {
		FaultManifestation string   `json:"fault_manifestation"`
		Reasons            []string `json:"reasons"`
		Result             string   `json:"result"`
	} `json:"episode_result"`
	Cleanup struct {
		GuardCleanupVerified bool   `json:"guard_cleanup_verified"`
		NamespacePresentNow  bool   `json:"namespace_present_now"`
		Status               string `json:"status"`
	} `json:"cleanup"`
	Remediation struct {
		Mode   bool `json:"mode"`
		Result struct {
			Reason string `json:"reason"`
			Status string `json:"status"`
		} `json:"result"`
	} `json:"remediation"`
	Phases  map[string]json.RawMessage `json:"phases"`
	Steps   []Step                     `json:"steps"`
	Verdict Verdict                    `json:"verdict"`
}

// Step is one lifecycle step (the family under test and its target).
type Step struct {
	Family string `json:"family"`
	StepID string `json:"step_id"`
	Target struct {
		Selector struct {
			Name string `json:"name"`
		} `json:"selector"`
	} `json:"target"`
}

// Verdict is the lifecycle's independent verdict, as recorded.
type Verdict struct {
	Baseline                string   `json:"baseline"`
	EpisodeID               string   `json:"episode_id"`
	ExecutionValidity       string   `json:"execution_validity"`
	Failures                []string `json:"failures"`
	FaultManifestation      string   `json:"fault_manifestation"`
	FaultRemoved            bool     `json:"fault_removed"`
	GuardOutcome            string   `json:"guard_outcome"`
	Injection               string   `json:"injection"`
	Missing                 []string `json:"missing"`
	Recovery                string   `json:"recovery"`
	ScientificQualification string   `json:"scientific_qualification"`
	SealSHA256              string   `json:"seal_sha256"`
	TrainingEligibility     string   `json:"training_eligibility"`
	Verdict                 string   `json:"verdict"`
}

// Event is one verified lifecycle event.
type Event struct {
	Seq    int       `json:"seq"`
	Kind   string    `json:"kind"`
	Phase  string    `json:"phase,omitempty"`
	Status string    `json:"status,omitempty"`
	At     time.Time `json:"at"`
}

// Scenario is the evidence pack's entry for this episode.
type Scenario struct {
	ArchiveSHA256   string          `json:"archive_sha256"`
	Attempt         int             `json:"attempt"`
	BrainViewSHA256 string          `json:"brainview_sha256"`
	CampaignID      string          `json:"campaign_id"`
	CampaignResult  string          `json:"campaign_result"`
	Compound        json.RawMessage `json:"compound"`
	EpisodeID       string          `json:"episode_id"`
	Families        []string        `json:"families"`
	Key             string          `json:"key"`
	RunDir          string          `json:"run_dir"`
	Scenario        string          `json:"scenario"`
	Seed            json.Number     `json:"seed"`
}

// ScenarioEntry is the exporter's wrapper of one SCENARIOS.json entry.
type ScenarioEntry struct {
	Schema          string   `json:"schema"`
	ScenariosSHA256 string   `json:"scenarios_sha256"`
	PackKind        string   `json:"pack_kind"`
	Entry           Scenario `json:"entry"`
}

// SequenceEval is the mapped part of the independent evaluator's odys.decision-sequence-eval.v1.
type SequenceEval struct {
	Schema            string          `json:"schema"`
	ContentSHA256     string          `json:"content_sha256"`
	EpisodeID         string          `json:"episode_id"`
	Scenario          string          `json:"scenario"`
	DataState         string          `json:"data_state"`
	Overall           string          `json:"overall"`
	Blinding          string          `json:"blinding"`
	BlindingNote      string          `json:"blinding_note"`
	SealedBeforeTruth bool            `json:"sealed_before_truth"`
	EvaluatorTool     string          `json:"evaluator_tool_sha256"`
	MissionControl    json.RawMessage `json:"mission_control"`
	FirstDecision     json.RawMessage `json:"first_decision"`
	FutureInformation json.RawMessage `json:"future_information"`
	LeakagePostSeal   json.RawMessage `json:"leakage_post_seal"`
	Recovery          json.RawMessage `json:"recovery"`
	Trajectory        json.RawMessage `json:"trajectory"`
	Sequence          struct {
		ContentSHA256 string `json:"content_sha256"`
		SequenceID    string `json:"sequence_id"`
		// NDecisions is required, an integer and equal to the
		// evaluation's decision list (Parse) and to the verified Brain
		// sequence and decision records (CheckDecisionCount, MEDIUM-1)
		NDecisions  *int   `json:"n_decisions"`
		FinalReason string `json:"final_reason"`
	} `json:"sequence"`
	Decisions []struct {
		DecisionID    string `json:"decision_id"`
		ContentSHA256 string `json:"content_sha256"`
	} `json:"decisions"`
	Truth struct {
		EpisodeJSONSHA256 string `json:"episode_json_sha256"`
		TruthSeal         string `json:"truth_seal"`
		Files             []struct {
			SHA256 string `json:"sha256"`
		} `json:"files"`
	} `json:"truth"`
	// 5 s versioned evaluator only (SequenceEval5sSchema)
	EvaluatorVersion string `json:"evaluator_version,omitempty"`
	ViewBinding      *struct {
		BoundCadence        string  `json:"bound_cadence"`
		BoundProfile        string  `json:"bound_profile"`
		BoundSHA256         string  `json:"bound_sha256"`
		ScannedViewSHA256   string  `json:"scanned_view_sha256"`
		GridStepS           float64 `json:"grid_step_s"`
		DatasetRecordSHA256 string  `json:"dataset_record_sha256"`
	} `json:"view_binding,omitempty"`
}

// Intake is the independent evaluator's sealed intake of the decision sequence (before truth).
type Intake struct {
	Schema              string `json:"schema"`
	ContentSHA256       string `json:"content_sha256"`
	EpisodeID           string `json:"episode_id"`
	SequenceID          string `json:"sequence_id"`
	SequenceContentSHA  string `json:"sequence_content_sha256"`
	TruthReadBeforeSeal bool   `json:"truth_read_before_seal"`
	SealedAt            string `json:"sealed_at"`
}

// GovSequenceRef is the mapped part of the governance sequence record.
type GovSequenceRef struct {
	ContentSHA256 string `json:"content_sha256"`
	SequenceID    string `json:"sequence_id"`
	LedgerHead    string `json:"ledger_head"`
	// identity (negative tests M4): bound to the evaluated sequence (Parse)
	// and to the verified Brain sequence (CheckGovSequence)
	SequenceSHA256 string `json:"sequence_sha256"`
	EpisodeRef     string `json:"episode_ref"`
	DataState      string `json:"data_state"`
}

// PostSealV2Verdict is the mapped part of odys.post-seal-leakage.v2.
type PostSealV2Verdict struct {
	Schema        string `json:"schema"`
	RuleVersion   string `json:"rule_version"`
	ContentSHA256 string `json:"content_sha256"`
	EpisodeID     string `json:"episode_id"`
	OK            *bool  `json:"ok"`
	// Status (amendment A2): PASS (ok), LEAK (a counted hit) or
	// NOT_VERIFIED (no hit, but the governance verdicts were not all scanned
	// and bound); ok is exactly Status == PASS
	Status      string `json:"status"`
	OutputPlane struct {
		O2 struct {
			Coverage string `json:"coverage"`
			Binding  struct {
				SequenceGovernanceSHA256 string `json:"sequence_governance_sha256"`
				LedgerHead               string `json:"ledger_head"`
			} `json:"binding"`
		} `json:"o2"`
	} `json:"output_plane"`
	Evaluation struct {
		Schema        string `json:"schema"`
		ContentSHA256 string `json:"content_sha256"`
		FileSHA256    string `json:"file_sha256"`
	} `json:"evaluation"`
	SequenceContentSHA256 string `json:"sequence_content_sha256"`
	ViewBinding           struct {
		BoundCadence        string  `json:"bound_cadence"`
		BoundProfile        string  `json:"bound_profile"`
		BoundSHA256         string  `json:"bound_sha256"`
		ScannedViewSHA256   string  `json:"scanned_view_sha256"`
		GridStepS           float64 `json:"grid_step_s"`
		DatasetRecordSHA256 string  `json:"dataset_record_sha256"`
	} `json:"view_binding"`
	Truth struct {
		TruthSeal         string `json:"truth_seal"`
		EpisodeJSONSHA256 string `json:"episode_json_sha256"`
	} `json:"truth"`
}

// postSealV2Of verifies the separately versioned post-seal verdict against
// the verified sequence evaluation se (raw bytes seRaw): exact schema and
// rule, content stamp, episode, the same evaluation (schema, stamp, file
// digest), sequence and view binding (for a v1 evaluation: the episode's
// 15 s view, step 15), dataset record, truth seal and lifecycle, and a
// boolean ok. An ok:true verdict may stand beside a recorded ok:false only
// when the recorded verdict counted nothing in the Brain-side output
// (decision_hits present and empty): LEAK-VERDICT-V2 keeps the output rule,
// so it can never clear an output hit (a contradiction refuses).
//
// Amendment A2: Status must be PASS, LEAK or NOT_VERIFIED and agree with ok,
// and an ok:true verdict must show its governance coverage: VERIFIED and
// bound to this source's governance sequence (stamp, sequence, ledger head),
// or NOT_APPLICABLE for a sequence with no decisions.
func postSealV2Of(raw []byte, se *SequenceEval, seRaw []byte, x Expect, ds []byte, truthSeal, lifecycleSHA string, recorded *bool,
	gov *GovSequenceRef) (*PostSealV2Verdict, error) {
	var v PostSealV2Verdict
	if err := unmarshalExact(raw, &v); err != nil {
		return nil, refuse("post-seal verdict v2: %v", err)
	}
	if v.Schema != PostSealV2Schema || v.RuleVersion != PostSealV2Rule {
		return nil, refuse("post-seal verdict v2: schema %q rule %q", v.Schema, v.RuleVersion)
	}
	if err := stamped(raw, "content_sha256", v.ContentSHA256); err != nil {
		return nil, refuse("post-seal verdict v2: %v", err)
	}
	if v.OK == nil {
		return nil, refuse("post-seal verdict v2: ok is not a boolean")
	}
	e, vb := v.Evaluation, v.ViewBinding
	switch {
	case v.EpisodeID != x.EpisodeID:
		return nil, refuse("post-seal verdict v2 names episode %q", v.EpisodeID)
	case e.Schema != se.Schema || e.ContentSHA256 != se.ContentSHA256 || e.FileSHA256 != sha256Hex(seRaw) || v.SequenceContentSHA256 != se.Sequence.ContentSHA256:
		return nil, refuse("post-seal verdict v2 is not bound to this sequence evaluation")
	case v.Truth.TruthSeal != truthSeal || v.Truth.EpisodeJSONSHA256 != lifecycleSHA || vb.DatasetRecordSHA256 != sha256Hex(ds):
		return nil, refuse("post-seal verdict v2 is not bound to this episode's truth, lifecycle and dataset record")
	case vb.BoundSHA256 == "" || vb.BoundSHA256 != vb.ScannedViewSHA256:
		return nil, refuse("post-seal verdict v2: view binding")
	}
	if se.Schema == SequenceEval5sSchema {
		sb := se.ViewBinding
		if vb.BoundSHA256 != sb.BoundSHA256 || vb.ScannedViewSHA256 != sb.ScannedViewSHA256 || vb.BoundCadence != sb.BoundCadence ||
			vb.BoundProfile != sb.BoundProfile || vb.GridStepS != sb.GridStepS || vb.DatasetRecordSHA256 != sb.DatasetRecordSHA256 {
			return nil, refuse("post-seal verdict v2 is not bound to the evaluation's view")
		}
	} else if vb.BoundSHA256 != x.BrainViewSHA256 || vb.BoundCadence != "15s" || vb.BoundProfile != "FACTORY_72427B7" || vb.GridStepS != 15 {
		return nil, refuse("post-seal verdict v2 is not bound to the episode's 15 s view")
	}
	if *v.OK && recorded != nil && !*recorded {
		var lp struct {
			DecisionHits *[]json.RawMessage `json:"decision_hits"`
		}
		if unmarshalExact(se.LeakagePostSeal, &lp) != nil || lp.DecisionHits == nil || len(*lp.DecisionHits) != 0 {
			return nil, refuse("post-seal verdict v2 is ok:true, but the recorded verdict counted a hit in the Brain-side output (or does not say it did not): a contradiction")
		}
	}

	switch {
	case v.Status != "PASS" && v.Status != "LEAK" && v.Status != "NOT_VERIFIED":
		return nil, refuse("post-seal verdict v2: status %q", v.Status)
	case (v.Status == "PASS") != *v.OK:
		return nil, refuse("post-seal verdict v2: status %s with ok %t", v.Status, *v.OK)
	}
	if *v.OK {
		o2 := v.OutputPlane.O2
		switch {
		case o2.Coverage == "NOT_APPLICABLE" && se.Sequence.NDecisions != nil && *se.Sequence.NDecisions == 0 && len(se.Decisions) == 0:
		case o2.Coverage != "VERIFIED":
			return nil, refuse("post-seal verdict v2 is ok:true without verified governance coverage (%q)", o2.Coverage)
		case gov == nil:
			return nil, refuse("post-seal verdict v2 is ok:true, but the source has no governance sequence to bind its governance coverage to")
		case o2.Binding.SequenceGovernanceSHA256 != gov.ContentSHA256 || o2.Binding.LedgerHead != gov.LedgerHead || gov.SequenceID != se.Sequence.SequenceID:
			return nil, refuse("post-seal verdict v2's governance coverage is not bound to this source's governance sequence and ledger head")
		}
	}

	return &v, nil
}

// Parsed is one verified episode.
type Parsed struct {
	EpisodeID   string
	Lifecycle   Lifecycle
	Events      []Event
	EventsTail  []Event // events after the lifecycle head (RUN_END only)
	Truth       arenafmt.Truth
	TruthSeal   string
	Dataset     science.DatasetManifest
	Journals    []science.JournalRecord
	World       *science.MaterializedWorld
	Guard       *science.Guard
	Scenario    ScenarioEntry
	SeqEval     *SequenceEval
	Intake      *Intake
	GovSequence *GovSequenceRef
	StageSums   map[string]string
	// DatasetRemediation is the dataset record's remediation section,
	// verbatim (arena 72427b7)
	DatasetRemediation json.RawMessage
	// Plane5s is the dual-cadence Brain plane the dataset record states,
	// bound to the archive (zero for a 72427b7 record)
	Plane5s Plane5s
	// PostSeal is the independent evaluator's own post-seal leakage verdict (the sequence
	// evaluation's leakage_post_seal.ok): nil without a sequence evaluation;
	// PostSealMalformed when the evaluation has none or an unreadable one
	PostSeal          *bool
	PostSealMalformed bool
	// PostSealV2 is the separately versioned verdict's ok (nil without
	// one); Parse accepts it only bound to this sequence evaluation, its
	// view binding and truth (postSealV2Of). See PostSealOK.
	PostSealV2 *bool
	// PostSealV2Record is the accepted verdict (nil without one)
	PostSealV2Record *PostSealV2Verdict
	// SeqEvalRaw keeps the record's unmapped fields for tokens.
	seqRaw map[string]json.RawMessage
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

// stamped verifies a Python-canonical content stamp (common.stamp): the
// sha256 of the record's canonical JSON without the stamp key.
func stamped(raw []byte, key, want string) error {
	c, err := odysrec.Canonical(raw, key)
	if err != nil {
		return err
	}
	if !hex64.MatchString(want) || sha256Hex(c) != want {
		return errors.New("content stamp does not verify")
	}

	return nil
}

// Parse verifies the sources and returns the episode.
func Parse(src Sources, x Expect) (*Parsed, error) {
	if !arenaID.MatchString(x.EpisodeID) {
		return nil, refuse("episode id %q", x.EpisodeID)
	}
	p := &Parsed{EpisodeID: x.EpisodeID, StageSums: map[string]string{}}
	ep := x.EpisodeID

	// 1. lifecycle record: content stamp, schema, identity (every evaluator
	// record is read case-exactly: Exact, strictkeys.go, MEDIUM-2)
	if err := Exact(src.Lifecycle, &p.Lifecycle); err != nil {
		return nil, refuse("lifecycle EPISODE.json: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(src.Lifecycle))
	dec.UseNumber()
	if err := dec.Decode(&p.Lifecycle); err != nil {
		return nil, refuse("lifecycle EPISODE.json: %v", err)
	}
	var seedProbe struct {
		Seed json.Number `json:"seed"`
	}
	d2 := json.NewDecoder(bytes.NewReader(src.Lifecycle))
	d2.UseNumber()
	_ = d2.Decode(&seedProbe)
	p.Lifecycle.Seed = seedProbe.Seed
	l := &p.Lifecycle
	if l.Schema != LifecycleSchema {
		return nil, refuse("lifecycle schema %q", l.Schema)
	}
	if err := stamped(src.Lifecycle, "content_sha256", l.ContentSHA256); err != nil {
		return nil, refuse("lifecycle EPISODE.json: %v", err)
	}
	if l.Verdict.EpisodeID != ep {
		return nil, refuse("lifecycle verdict names episode %q", l.Verdict.EpisodeID)
	}
	if l.Verdict.TrainingEligibility == "" || l.Verdict.ExecutionValidity == "" {
		return nil, refuse("lifecycle verdict lacks execution validity or training eligibility")
	}

	// 2. event chain (common.sha256_obj per event, prev links, contiguous
	// seq); the record's head is the event at its count, and the only
	// events after it are the run's terminal RUN_END
	prev := strings.Repeat("0", 64)
	sc := bufio.NewScanner(bytes.NewReader(src.Events))
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	headSeen := false
	for n := 1; sc.Scan(); n++ {
		line := sc.Bytes()
		var e struct {
			Seq     int    `json:"seq"`
			Kind    string `json:"kind"`
			Phase   string `json:"phase"`
			Status  string `json:"status"`
			Outcome string `json:"outcome"`
			At      string `json:"at"`
			Prev    string `json:"prev"`
			SHA256  string `json:"sha256"`
		}
		if err := unmarshalExact(line, &e); err != nil {
			return nil, refuse("EVENTS.jsonl line %d: %v", n, err)
		}
		if e.Seq != n || e.Prev != prev {
			return nil, refuse("EVENTS.jsonl line %d: chain broken (seq %d)", n, e.Seq)
		}
		if err := stamped(line, "sha256", e.SHA256); err != nil {
			return nil, refuse("EVENTS.jsonl line %d: %v", n, err)
		}
		at, err := time.Parse(time.RFC3339, e.At)
		if err != nil {
			return nil, refuse("EVENTS.jsonl line %d: at", n)
		}
		ev := Event{Seq: e.Seq, Kind: e.Kind, Phase: e.Phase, Status: e.Status, At: at}
		switch {
		case n <= l.Events.Count:
			p.Events = append(p.Events, ev)
			if n == l.Events.Count {
				headSeen = e.SHA256 == l.Events.Head
			}
		case e.Kind == "RUN_END" && e.Outcome == l.Outcome:
			p.EventsTail = append(p.EventsTail, ev)
		default:
			return nil, refuse("EVENTS.jsonl line %d: %s after the lifecycle head", n, e.Kind)
		}
		prev = e.SHA256
	}
	if err := sc.Err(); err != nil {
		return nil, refuse("EVENTS.jsonl: %v", err)
	}
	if !headSeen || len(p.Events) != l.Events.Count || len(p.EventsTail) > 1 {
		return nil, refuse("EVENTS.jsonl does not reach the lifecycle head %s at event %d", short(l.Events.Head), l.Events.Count)
	}

	// 3. stage seal: the lifecycle names its digest; every consumed run
	// record must be listed in it with its digest
	sumsSHA := sha256Hex(src.StageSums)
	if l.Evidence.Sealed.SHA256 != sumsSHA || l.Verdict.SealSHA256 != sumsSHA || l.Evidence.Sealed.Status != "OK" {
		return nil, refuse("the stage SHA256SUMS is not the one the lifecycle sealed (%s)", short(sumsSHA))
	}
	for i, line := range strings.Split(strings.TrimRight(string(src.StageSums), "\n"), "\n") {
		m := sumsLine.FindStringSubmatch(line)
		if m == nil || strings.Contains(m[2], "..") {
			return nil, refuse("SHA256SUMS line %d", i+1)
		}
		p.StageSums[m[2]] = m[1]
	}
	if len(p.StageSums) != l.Evidence.Sealed.Files {
		return nil, refuse("SHA256SUMS lists %d files, the lifecycle sealed %d", len(p.StageSums), l.Evidence.Sealed.Files)
	}
	sealed := func(rel string, b []byte) error {
		want, ok := p.StageSums[rel]
		if !ok {
			return refuse("%s is not sealed by the stage SHA256SUMS", rel)
		}
		if sha256Hex(b) != want {
			return refuse("%s does not match its stage seal", rel)
		}

		return nil
	}
	archiveRel := "run/archive/episodes/" + ep + "/archive.tar.zst"
	if p.StageSums[archiveRel] != x.ArchiveSHA256 || !hex64.MatchString(x.ArchiveSHA256) {
		return nil, refuse("the stage seal does not list the verified archive")
	}

	// 4. sealed experiment truth (CP6 evaluator/truth.json)
	if err := Exact(src.Truth, &arenafmt.Truth{}); err != nil {
		return nil, refuse("sealed truth: %v", err)
	}
	t, err := arenafmt.VerifyTruth(src.Truth, src.TruthSeal)
	if err != nil {
		return nil, refuse("sealed truth: %v", err)
	}
	if t.EpisodeID != ep || len(t.Faults) == 0 {
		return nil, refuse("sealed truth names %s with %d faults", t.EpisodeID, len(t.Faults))
	}
	p.Truth, p.TruthSeal = t, src.TruthSeal

	// 5. dataset record (arena 72427b7 adds a remediation section; it is
	// kept out of the Day 9 decoder, which stays strict)
	dsRel := "run/dataset/" + ep + ".json"
	if err := sealed(dsRel, src.Dataset); err != nil {
		return nil, err
	}
	ds72, err := DecodeDataset(src.Dataset)
	if err != nil {
		return nil, refuse("dataset record: %v", err)
	}
	p.Dataset, p.DatasetRemediation = ds72.Manifest(), ds72.Remediation
	if p.Plane5s, err = plane5sOf(ds72.BrainView5sStatus, ds72.BrainView5sSHA256, x.BrainView5sSHA256); err != nil {
		return nil, refuse("dataset record: %v", err)
	}
	ds := p.Dataset
	switch {
	case ds.EpisodeID != ep:
		return nil, refuse("dataset record names %s", ds.EpisodeID)
	case ds.ArchiveSHA256 != x.ArchiveSHA256 || ds.BrainViewSHA256 != x.BrainViewSHA256 || ds.TruthSeal != src.TruthSeal:
		return nil, refuse("dataset record is not bound to the verified archive, BrainView and truth seal")
	case ds.Phases == nil:
		return nil, refuse("dataset record has no phases")
	}

	// 6. one journal per sealed fault, bound to the stage seal
	for _, f := range t.Faults {
		raw, ok := src.Journals[f.FaultID]
		if !ok {
			return nil, refuse("no journal for fault %s", f.FaultID)
		}
		if err := sealed("run/journal/"+ep+"/"+f.FaultID+".json", raw); err != nil {
			return nil, err
		}
		if err := Exact(raw, &science.JournalRecord{}); err != nil {
			return nil, refuse("journal %s: %v", f.FaultID, err)
		}
		j, err := science.DecodeJournal(raw, ep, f.FaultID)
		if err != nil {
			return nil, refuse("journal %s: %v", f.FaultID, err)
		}
		if j.ProviderRef != f.Target.ProviderRef || j.RecoveryMode != f.RecoveryMode {
			return nil, refuse("journal %s differs from the sealed truth (target or recovery mode)", f.FaultID)
		}
		p.Journals = append(p.Journals, j)
	}
	if len(src.Journals) != len(t.Faults) {
		return nil, refuse("%d journals for %d sealed faults", len(src.Journals), len(t.Faults))
	}

	// 7. optional world and guard, both sealed by the stage
	if src.World != nil {
		rel := "run/world-artifacts/worlds/materialized-" + src.WorldDigest + ".json"
		if err := sealed(rel, src.World); err != nil {
			return nil, err
		}
		if err := KeysStrict(src.World); err != nil {
			return nil, refuse("materialized world: %v", err)
		}
		w, err := science.DecodeMaterializedWorld(src.World, ep, src.WorldDigest)
		if err != nil {
			return nil, refuse("materialized world: %v", err)
		}
		if w.WorldBundleSHA256 != t.World.WorldBundleSHA256 {
			return nil, refuse("materialized world digest differs from the sealed truth")
		}
		p.World = &w
	}
	if src.GuardLedger != nil {
		if err := sealed("GUARD-LEDGER.jsonl", src.GuardLedger); err != nil {
			return nil, err
		}
		if err := sealed("GUARD-RESULT.json", src.GuardResult); err != nil {
			return nil, err
		}
		if err := Exact(src.GuardResult, &science.GuardResult{}); err != nil {
			return nil, refuse("guard result: %v", err)
		}
		if err := exactLines(src.GuardLedger, &science.GuardRecord{}); err != nil {
			return nil, refuse("guard ledger: %v", err)
		}
		g, err := science.VerifyGuard(src.GuardLedger, src.GuardResult)
		if err != nil {
			return nil, refuse("guard ledger: %v", err)
		}
		if g.Namespace != "arena-"+ep {
			return nil, refuse("guard ledger belongs to %s", g.Namespace)
		}
		p.Guard = &g
	}

	// 8. the evidence pack's scenario entry
	if err := Exact(src.Scenario, &p.Scenario); err != nil {
		return nil, refuse("scenario entry: %v", err)
	}
	if err := strictJSON(src.Scenario, &p.Scenario); err != nil || p.Scenario.Schema != ScenarioEntrySchema || !hex64.MatchString(p.Scenario.ScenariosSHA256) {
		return nil, refuse("scenario entry: %v", err)
	}
	se := p.Scenario.Entry
	if se.EpisodeID != ep || se.ArchiveSHA256 != x.ArchiveSHA256 || se.BrainViewSHA256 != x.BrainViewSHA256 || len(se.Families) == 0 {
		return nil, refuse("scenario entry is not bound to this episode, archive and BrainView")
	}
	if se.Seed.String() != l.Seed.String() || strconv.FormatInt(ds.EpisodeSeed, 10) != l.Seed.String() {
		return nil, refuse("scenario, lifecycle and dataset seeds differ")
	}
	fam := map[string]bool{}
	for _, f := range se.Families {
		fam[f] = true
	}
	for _, st := range l.Steps {
		if !fam[st.Family] {
			return nil, refuse("lifecycle step family %s is not a scenario family", st.Family)
		}
	}

	// 9. the independent evaluator's sequence evaluation and its pre-truth intake (optional)
	if src.PostSealV2 != nil && src.SeqEval == nil {
		return nil, refuse("post-seal verdict v2 without the sequence evaluation it is bound to")
	}
	if src.SeqEval != nil {
		var se SequenceEval
		if err := Exact(src.SeqEval, &se); err != nil {
			return nil, refuse("sequence evaluation: %v", err)
		}
		if err := json.Unmarshal(src.SeqEval, &se); err != nil {
			return nil, refuse("sequence evaluation: %v", err) // e.g. a non-integer sequence.n_decisions
		}
		if se.Schema != SequenceEvalSchema && se.Schema != SequenceEval5sSchema {
			return nil, refuse("sequence evaluation: schema")
		}
		if se.Schema == SequenceEval5sSchema {
			// the bound view is one of this episode's sealed views, named by
			// the dataset record (the 5 s one only when it is ARCHIVED), and
			// the step is that view's
			vb := se.ViewBinding
			switch {
			case vb == nil || vb.BoundSHA256 != vb.ScannedViewSHA256 || vb.DatasetRecordSHA256 != sha256Hex(src.Dataset):
				return nil, refuse("5 s sequence evaluation: view binding")
			case vb.BoundSHA256 == x.BrainViewSHA256 && vb.BoundCadence == "15s" && vb.BoundProfile == "FACTORY_72427B7" && vb.GridStepS == 15:
			case p.Plane5s.Exported && vb.BoundSHA256 == p.Plane5s.SHA256 && vb.BoundCadence == "5s" && vb.BoundProfile == "BRAIN_5S" && vb.GridStepS == 5:
			default:
				return nil, refuse("5 s sequence evaluation is not bound to a sealed view of this episode with its cadence and step")
			}
		} else if se.ViewBinding != nil || se.EvaluatorVersion != "" {
			return nil, refuse("sequence evaluation v1 carries 5 s fields")
		}
		if err := stamped(src.SeqEval, "content_sha256", se.ContentSHA256); err != nil {
			return nil, refuse("sequence evaluation: %v", err)
		}
		// MEDIUM-1: the decision count is required and agrees with the list
		// (and, at export and bundle open, with the verified Brain records)
		if se.Sequence.NDecisions == nil || *se.Sequence.NDecisions < 0 || *se.Sequence.NDecisions != len(se.Decisions) {
			return nil, refuse("sequence evaluation: sequence.n_decisions is absent or is not the evaluation's %d decisions", len(se.Decisions))
		}
		if se.EpisodeID != ep || se.Truth.EpisodeJSONSHA256 != l.ContentSHA256 || se.Truth.TruthSeal != src.TruthSeal {
			return nil, refuse("sequence evaluation is not bound to this episode's lifecycle and truth")
		}
		files := map[string]bool{}
		for _, f := range se.Truth.Files {
			files[f.SHA256] = true
		}
		if !files[sha256Hex(src.Lifecycle)] || !files[sha256Hex(src.Dataset)] {
			return nil, refuse("sequence evaluation read a lifecycle or dataset record other than these")
		}
		p.SeqEval = &se
		_ = json.Unmarshal(src.SeqEval, &p.seqRaw)
		var ps struct {
			OK *bool `json:"ok"`
		}
		if len(se.LeakagePostSeal) == 0 || unmarshalExact(se.LeakagePostSeal, &ps) != nil || ps.OK == nil {
			p.PostSealMalformed = true
		} else {
			p.PostSeal = ps.OK
		}
		if src.Intake == nil {
			return nil, refuse("sequence evaluation without its intake")
		}
		var in Intake
		if err := Exact(src.Intake, &in); err != nil {
			return nil, refuse("intake: %v", err)
		}
		if err := json.Unmarshal(src.Intake, &in); err != nil || in.Schema != IntakeSchema {
			return nil, refuse("intake: schema")
		}
		if err := stamped(src.Intake, "content_sha256", in.ContentSHA256); err != nil {
			return nil, refuse("intake: %v", err)
		}
		if in.EpisodeID != ep || in.SequenceID != se.Sequence.SequenceID || in.SequenceContentSHA != se.Sequence.ContentSHA256 || in.TruthReadBeforeSeal {
			return nil, refuse("intake is not the pre-truth seal of the evaluated sequence")
		}
		p.Intake = &in
	}
	if src.GovSequence != nil {
		var g struct {
			Schema         string `json:"schema"`
			ContentSHA256  string `json:"content_sha256"`
			SequenceID     string `json:"sequence_id"`
			LedgerHead     string `json:"ledger_head"`
			SequenceSHA256 string `json:"sequence_sha256"`
			EpisodeRef     string `json:"episode_ref"`
			DataState      string `json:"data_state"`
		}
		if err := Exact(src.GovSequence, &g); err != nil {
			return nil, refuse("governance sequence: %v", err)
		}
		if err := json.Unmarshal(src.GovSequence, &g); err != nil || g.Schema != GovSequenceSchema {
			return nil, refuse("governance sequence: schema")
		}
		if err := stamped(src.GovSequence, "content_sha256", g.ContentSHA256); err != nil {
			return nil, refuse("governance sequence: %v", err)
		}
		// M4: the governance sequence is the evaluated sequence's (id and seal digest)
		if se := p.SeqEval; se != nil && (g.SequenceID != se.Sequence.SequenceID || g.SequenceSHA256 != se.Sequence.ContentSHA256) {
			return nil, refuse("governance sequence: sequence_id or sequence_sha256 is not the evaluated sequence's")
		}
		p.GovSequence = &GovSequenceRef{ContentSHA256: g.ContentSHA256, SequenceID: g.SequenceID, LedgerHead: g.LedgerHead,
			SequenceSHA256: g.SequenceSHA256, EpisodeRef: g.EpisodeRef, DataState: g.DataState}
	}
	// P5: the separately versioned post-seal verdict, bound to the verified
	// evaluation and (A2) to the verified governance sequence
	if src.PostSealV2 != nil {
		v, err := postSealV2Of(src.PostSealV2, p.SeqEval, src.SeqEval, x, src.Dataset, src.TruthSeal, l.ContentSHA256, p.PostSeal, p.GovSequence)
		if err != nil {
			return nil, err
		}
		p.PostSealV2, p.PostSealV2Record = v.OK, v
	}

	return p, nil
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}

	return s
}

func strictJSON(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}

	return nil
}

// Tokens are the evaluator facts that must never reach the Brain partition
// (scanned by Scanner, scan.go).
//
//   - Long tokens (4 bytes or more) are matched in six spellings by
//     internal/leakscan, case-insensitively, in the member's bytes and in
//     their JSON-unescaped form.
//   - Short tokens (family and catalogue codes such as F06, E2) are matched
//     as whole tokens, case-insensitively: as substrings they occur in every
//     hex digest. The one exemption is shape- and member-scoped: in the
//     log-bearing members (the view, the log chunks) a lowercase match that
//     is exactly the counter of an arena request id ("req-<16 hex>-f06")
//     is not a hit.
//   - Grid tokens are instant spellings identical to one of the view's own
//     15 s sample times: a hit anywhere except as the exact value of one of
//     the view's own time keys ("at", "observed_at", "start", "end").
//
// Every truth instant is a token in its full-precision and millisecond
// spellings (InstantSpellings).
type Tokens struct {
	Long  []string
	Short []string
	Grid  []string
	// Second are the second-precision spellings of the truth instants
	// (scan.go, SecondSpellings): a hit everywhere except as the exact value
	// of one of the Brain's own time keys (BrainTimeKeys).
	Second []string
	// Numeric are numeric spellings of the truth instants (scan.go,
	// NumericSpellings): window-relative seconds with sub-millisecond
	// digits and epoch milliseconds, microseconds and nanoseconds, matched
	// as whole numbers.
	Numeric []string
	// GridSample are the 5 s lattice spellings that are not on the 15 s
	// lattice (a dual-cadence bundle only): in the view they are exempt
	// only as the exact value of a metric sample time
	// (metrics[].samples[].at), never at an event, log or span time;
	// everywhere else they are hits in every spelling.
	GridSample []string
}

// TruthTokens derives the token set from the verified records. The arena
// episode id is not a token for this kind: the Brain's own ODYS records and
// the replay index carry it. Neither is the absolute window start: the
// Brain-safe view carries absolute times. The Brain's own diagnosis
// vocabulary (a mechanism name such as BAD_DEPLOY) is not a token either;
// the fault and actuator identities, parameters, journal instants and
// seals are.
//
// A bundle that exports the dual-cadence BRAIN_5S view is scanned on the
// 5 s lattice (GridDual): its sample instants and offsets are the view's
// own, exactly as the 15 s ones are for a 72427b7 bundle.
// CheckDecisionCount (MEDIUM-1) binds the sequence evaluation's decision
// count to the verified Brain records: n_decisions (already equal to the
// evaluation's decision list, Parse) must equal the decisions of the
// verified sequence record the evaluation scores (seqDecisions, ok false when
// that sequence is not a verified record) and the number of verified
// decision records (verifiedDecisions). Without a sequence evaluation there
// is nothing to bind.
func (p *Parsed) CheckDecisionCount(seqDecisions int, seqFound bool, verifiedDecisions int) error {
	se := p.SeqEval
	if se == nil {
		return nil
	}
	n := len(se.Decisions)
	if se.Sequence.NDecisions == nil || *se.Sequence.NDecisions != n {
		return refuse("sequence evaluation: sequence.n_decisions is absent or is not its decision list")
	}
	if !seqFound || seqDecisions != n || verifiedDecisions != n {
		return refuse("sequence evaluation scores %d decisions; the verified Brain sequence it names lists %d (found %t) and %d decision records are verified",
			n, seqDecisions, seqFound, verifiedDecisions)
	}

	return nil
}

// CheckGovSequence (negative tests M4) binds the governance sequence's
// remaining identity, episode_ref and data_state, to the verified Brain
// sequence the evaluation scores (found false when that sequence is not a
// verified record). Without a governance sequence there is nothing to bind.
func (p *Parsed) CheckGovSequence(episodeRef, dataState string, found bool) error {
	g := p.GovSequence
	if g == nil {
		return nil
	}
	if !found || g.EpisodeRef != episodeRef || g.DataState != dataState {
		return refuse("governance sequence: episode_ref or data_state is not the verified Brain sequence's")
	}

	return nil
}

// PostSealOK is the post-seal verdict Mission Control acts on (P5): with a
// verified LEAK-VERDICT-V2 verdict, its ok; without one, exactly as before,
// the sequence evaluation's leakage_post_seal.ok. It is false without a
// sequence evaluation or with an unreadable recorded verdict (a v2 verdict
// never stands in for either). The recorded verdict is never rewritten.
func (p *Parsed) PostSealOK() bool {
	if p.SeqEval == nil || p.PostSealMalformed || p.PostSeal == nil {
		return false
	}
	if p.PostSealV2 != nil {
		return *p.PostSealV2
	}

	return *p.PostSeal
}

// PostSealCovers5s reports whether the independent evaluator's post-seal verdict covers the 5 s
// view sha: the chain scans only the view its
// evaluation is bound to, so only a 5 s evaluation (SequenceEval5sSchema)
// bound to exactly that view (cadence 5s, profile BRAIN_5S, step 5, bound
// and scanned digest sha, the dataset record naming it ARCHIVED) with an ok
// verdict (PostSealOK: the v2 verdict when present, bound by Parse to that
// same evaluation and view, else leakage_post_seal.ok exactly true) does.
// A v1 evaluation, one bound to the 15 s view, another digest or an
// unreadable verdict does not.
func (p *Parsed) PostSealCovers5s(sha string) bool {
	se := p.SeqEval
	if se == nil || se.Schema != SequenceEval5sSchema || se.ViewBinding == nil || !p.PostSealOK() {
		return false
	}
	vb := se.ViewBinding

	return sha != "" && p.Plane5s.Exported && p.Plane5s.SHA256 == sha && vb.BoundSHA256 == sha && vb.ScannedViewSHA256 == sha &&
		vb.BoundCadence == "5s" && vb.BoundProfile == "BRAIN_5S" && vb.GridStepS == 5
}

func (p *Parsed) TruthTokens() Tokens { return p.TruthTokensFor(p.Plane5s.Exported) }

// TruthTokensFor is TruthTokens for a bundle that does (dual) or does not
// export the BRAIN_5S view.
func (p *Parsed) TruthTokensFor(dual bool) Tokens {
	vals, instants := p.TruthValues()
	g := Grid15s
	if dual {
		g = GridDual
	}

	return TokensOfGrid(vals, instants, p.Dataset.WindowStart, p.Dataset.WindowEnd, g)
}

// TokensOf classifies evaluator values and instants into Tokens for a view
// whose window is [start, end] (15 s lattice).
func TokensOf(vals []string, instants []time.Time, start, end time.Time) Tokens {
	return TokensOfGrid(vals, instants, start, end, Grid15s)
}

// TokensOfGrid is TokensOf on the sample lattice g.
func TokensOfGrid(vals []string, instants []time.Time, start, end time.Time, g Grid) Tokens {
	long, short, grid := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, x := range vals {
		switch {
		case len(x) >= 4:
			long[x] = true
		case shortCode.MatchString(x):
			// matched case-insensitively: one spelling per code
			short[strings.ToUpper(x)] = true
		}
	}
	// every truth instant in each spelling a Brain-side record could use;
	// a spelling identical to one of the view's own sample times is a grid
	// token, any other a long one
	samples, samples15 := SampleSpellingsGrid(start, end, g), SampleSpellingsGrid(start, end, Grid15s)
	gridSample := map[string]bool{}
	for _, x := range instants {
		for _, sp := range InstantSpellings(x) {
			switch {
			case samples15[sp]:
				grid[sp] = true // the 15 s rule, unchanged
			case samples[sp]:
				gridSample[sp] = true
			default:
				long[sp] = true
			}
		}
	}
	second, numeric := map[string]bool{}, map[string]bool{}
	for _, x := range instants {
		for _, sp := range SecondSpellings(x) {
			if !long[sp] && !grid[sp] {
				second[sp] = true
			}
		}
		for _, n := range NumericSpellingsGrid(x, start, end, g) {
			numeric[n] = true
		}
	}
	out := Tokens{}
	for k := range second {
		out.Second = append(out.Second, k)
	}
	for k := range numeric {
		out.Numeric = append(out.Numeric, k)
	}
	sort.Strings(out.Second)
	sort.Strings(out.Numeric)
	for k := range long {
		out.Long = append(out.Long, k)
	}
	for k := range short {
		out.Short = append(out.Short, k)
	}
	for k := range grid {
		out.Grid = append(out.Grid, k)
	}
	for k := range gridSample {
		out.GridSample = append(out.GridSample, k)
	}
	sort.Strings(out.GridSample)
	sort.Strings(out.Long)
	sort.Strings(out.Short)
	sort.Strings(out.Grid)

	return out
}

// TruthValues returns the evaluator values TruthTokens classifies: every
// named string value (any length, unclassified) and every non-zero truth
// instant.
func (p *Parsed) TruthValues() ([]string, []time.Time) {
	var vals []string
	var instants []time.Time
	add := func(xs ...string) {
		for _, x := range xs {
			if x != "" {
				vals = append(vals, x)
			}
		}
	}
	ts := func(xs ...time.Time) {
		for _, x := range xs {
			if !x.IsZero() {
				instants = append(instants, x)
			}
		}
	}
	l, ds, t := p.Lifecycle, p.Dataset, p.Truth
	add("truth_seal", "fault_family", "CONTROLLED_FAULT", "EXPERIMENT_RESTORATION", "FAULT_INJECTION_START", "HARNESS_RECOVERY_COMPLETE")
	add(p.TruthSeal, strings.TrimPrefix(p.TruthSeal, "sha256:"), l.ExperimentID, l.SpecSHA256, l.ContentSHA256, l.Evidence.Sealed.SHA256,
		l.Evidence.VerdictSHA256, l.Seed.String(), l.Profile.SHA256)
	add(ds.ScenarioDigest, strings.TrimPrefix(ds.ScenarioDigest, "sha256:"), ds.ArchiveSHA256, ds.CatalogueID)
	if ph := ds.Phases; ph != nil {
		for _, f := range ph.Faults {
			add(f.FaultID)
			ts(f.AppliedAt, f.ClearedAt)
		}
	}
	if t.PlanID != p.EpisodeID {
		add(t.PlanID)
	}
	add(t.World.WorldBundleSHA256, t.World.WorldTruthSHA256)
	for _, f := range t.Faults {
		add(f.FaultID, f.Target.ProviderRef, f.RecoveryMode)
		for _, pr := range f.Params {
			add(pr.Name)
		}
	}
	for _, j := range p.Journals {
		add(j.FaultID, j.IdempotencyKey, j.WorldOwnerID, j.ProviderRef, j.RecoveryMode, j.RecoveryIntent)
		ts(j.AppliedAt, j.RemovedAt, j.Deadline, j.RecoveryDeadline, j.LastProgressAt)
		for n := range j.Params {
			add(n)
		}
	}
	for _, st := range l.Steps {
		add(st.Family)
	}
	se := p.Scenario.Entry
	add(se.Scenario, se.Key, se.CampaignID)
	add(se.Families...)
	if len(se.Compound) > 0 && string(se.Compound) != "null" {
		var c any
		if json.Unmarshal(se.Compound, &c) == nil {
			collectStrings(c, add)
		}
	}
	if len(p.DatasetRemediation) > 0 {
		var rem struct {
			Faults []struct {
				FaultID  string `json:"fault_id"`
				Decision struct {
					ActuatorID string `json:"actuator_id"`
				} `json:"decision"`
			} `json:"faults"`
		}
		if json.Unmarshal(p.DatasetRemediation, &rem) == nil {
			for _, f := range rem.Faults {
				add(f.FaultID, f.Decision.ActuatorID)
			}
		}
	}
	if p.World != nil {
		add(p.World.MaterializedBundleSHA256, p.World.ArtifactSHA256)
	}
	if p.Guard != nil {
		add(p.Guard.Step)
	}

	return vals, instants
}

func collectStrings(v any, add func(...string)) {
	switch x := v.(type) {
	case string:
		add(x)
	case []any:
		for _, e := range x {
			collectStrings(e, add)
		}
	case map[string]any:
		for _, e := range x {
			collectStrings(e, add)
		}
	}
}

// Dataset72427b7 is arena 72427b7's arena.dataset.manifest.v1, in its
// field order: the Day 9 manifest plus the remediation and pre-injection
// gate sections (kept verbatim, label side) and the FACTORY_NOT_QUALIFIED
// reason.
type Dataset72427b7 struct {
	Schema           string                    `json:"schema"`
	EpisodeID        string                    `json:"episode_id"`
	CatalogueID      string                    `json:"catalogue_id"`
	CatalogueVersion int                       `json:"catalogue_version"`
	CatalogueVariant string                    `json:"catalogue_variant,omitempty"`
	ScenarioShape    string                    `json:"scenario_shape"`
	ScenarioVersion  int                       `json:"scenario_version"`
	ScenarioDigest   string                    `json:"scenario_digest"`
	EpisodeSeed      int64                     `json:"episode_seed"`
	WindowStart      time.Time                 `json:"window_start"`
	WindowEnd        time.Time                 `json:"window_end"`
	Provenance       science.DatasetProvenance `json:"provenance"`
	BrainViewSHA256  string                    `json:"brainview_sha256,omitempty"`
	// dual-cadence (arena exact-stage afacd2d6): the archived BRAIN_5S
	// view's digest and the Brain plane's status; absent on a 72427b7 record
	BrainView5sSHA256 string                  `json:"brainview_5s_sha256,omitempty"`
	BrainView5sStatus string                  `json:"brainview_5s_status,omitempty"`
	TruthSeal         string                  `json:"truth_seal,omitempty"`
	ArchiveSHA256     string                  `json:"archive_sha256,omitempty"`
	ArchiveComplete   bool                    `json:"archive_complete"`
	EpisodeState      string                  `json:"episode_state"`
	CleanupState      string                  `json:"cleanup_state"`
	Phases            *science.Phases         `json:"phases,omitempty"`
	Remediation       json.RawMessage         `json:"remediation,omitempty"`
	PreInjectionGate  json.RawMessage         `json:"pre_injection_gate,omitempty"`
	Decision          science.DatasetDecision `json:"decision"`
	Diagnostics       []string                `json:"diagnostics"`
}

// Manifest is the Day 9 view of the record.
func (d Dataset72427b7) Manifest() science.DatasetManifest {
	return science.DatasetManifest{Schema: d.Schema, EpisodeID: d.EpisodeID, CatalogueID: d.CatalogueID, CatalogueVersion: d.CatalogueVersion,
		CatalogueVariant: d.CatalogueVariant, ScenarioShape: d.ScenarioShape, ScenarioVersion: d.ScenarioVersion, ScenarioDigest: d.ScenarioDigest,
		EpisodeSeed: d.EpisodeSeed, WindowStart: d.WindowStart, WindowEnd: d.WindowEnd, Provenance: d.Provenance, BrainViewSHA256: d.BrainViewSHA256,
		TruthSeal: d.TruthSeal, ArchiveSHA256: d.ArchiveSHA256, ArchiveComplete: d.ArchiveComplete, EpisodeState: d.EpisodeState,
		CleanupState: d.CleanupState, Phases: d.Phases, Decision: d.Decision, Diagnostics: d.Diagnostics}
}

// DecodeDataset decodes an arena 72427b7 dataset record strictly: no
// unknown field, the producer's exact encoding, the Day 9 phase rules, the
// 72427b7 reason vocabulary (Day 9's plus FACTORY_NOT_QUALIFIED), and a
// FACTORY episode is never TRAINABLE without its required evidence.
func DecodeDataset(raw []byte) (Dataset72427b7, error) {
	var d Dataset72427b7
	if err := Exact(raw, &d); err != nil {
		return d, fmt.Errorf("case-exact keys: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil || dec.More() {
		return d, fmt.Errorf("strict decode: %v", err)
	}
	if d.Schema != science.DatasetManifestSchema || !arenaID.MatchString(d.EpisodeID) {
		return d, errors.New("schema or episode_id")
	}
	if d.Diagnostics == nil || d.Decision.Reasons == nil {
		return d, errors.New("diagnostics and reasons must be lists")
	}
	for _, r := range d.Decision.Reasons {
		if !science.DatasetReasonKnown(r) && r != "FACTORY_NOT_QUALIFIED" {
			return d, fmt.Errorf("reason %q", r)
		}
	}
	switch d.Decision.Disposition {
	case "TRAINABLE":
		if len(d.Decision.Reasons) != 0 || !d.ArchiveComplete || d.BrainViewSHA256 == "" || d.TruthSeal == "" || d.ArchiveSHA256 == "" ||
			d.Decision.RecoveryClass == "" || d.Phases == nil || d.Phases.Baseline == nil || d.Phases.Observation == nil {
			return d, errors.New("TRAINABLE without its required evidence")
		}
	case "NOT_TRAINABLE":
		if len(d.Decision.Reasons) == 0 {
			return d, errors.New("NOT_TRAINABLE without a reason")
		}
	default:
		return d, fmt.Errorf("disposition %q", d.Decision.Disposition)
	}
	if d.Phases != nil {
		if err := d.Phases.Validate(); err != nil {
			return d, err
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(d); err != nil || !bytes.Equal(buf.Bytes(), raw) {
		return d, errors.New("record bytes are not the producer's encoding")
	}

	return d, nil
}
