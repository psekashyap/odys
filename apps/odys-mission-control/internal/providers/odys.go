package providers

import (
	"context"
	"encoding/json"
)

// The ODYS record seam: verified, file-based records of the shared ODYS
// integration contracts (contracts/schemas: odys.model.features.v1,
// odys.model.score.v1, odys.decision.v2, odys.investigation.trace.v1) and
// the sealed Factory Brain-safe views (arena.brainview.v1) they cite.
//
// Unlike the v1 capability providers above (which no producer may fill),
// an ODYSSource is served: its only implementation (internal/odysrec)
// schema-validates every record against the pinned contract, re-derives its
// seal, applies the contract's cross-field rules and derives the data state
// itself. Records it cannot verify are listed as refusals, never served.
// Nothing here carries evaluator truth: evaluator records are refused by
// the reader and never reach this seam.

// Data states of ODYS records. LIVE is reserved and never derived.
const (
	DataReplay    = "REPLAY"
	DataShadow    = "SHADOW"
	DataSynthetic = "SYNTHETIC"
)

// ReasonNotConfigured answers an ODYS route on a server started without
// an ODYS record source.
const ReasonNotConfigured = "NOT_CONFIGURED"

// ODYSAnswer is one served answer. State is the least trusted data state
// of everything in Data (REPLAY > SHADOW > SYNTHETIC); Digest binds the
// answer to the verified bytes it came from (a content seal, a brainview
// sha256, or the digest of a verified set). Absent is set, and Data nil,
// when there is no answer.
type ODYSAnswer struct {
	State    string
	Contract string
	Digest   string
	Data     any
	Absent   *Availability
}

// ODYSSource serves verified ODYS records.
type ODYSSource interface {
	Index(ctx context.Context) ODYSAnswer
	Decisions(ctx context.Context) ODYSAnswer
	// Decision answers one decision's Brain view; ok is false when no
	// verified decision has the id.
	Decision(ctx context.Context, id string) (a ODYSAnswer, ok bool)
	Observability(ctx context.Context) ODYSAnswer
	Replays(ctx context.Context) ODYSAnswer
	// Sequences answers the verified decision sequences (revision 2).
	Sequences(ctx context.Context) ODYSAnswer
	// Sequence answers one sequence; ok is false when none has the id.
	Sequence(ctx context.Context, id string) (a ODYSAnswer, ok bool)
	// World answers one REPLAY BrainView's observed topology and service
	// symptoms; ok is false when no verified view has the episode id.
	World(ctx context.Context, episode string) (a ODYSAnswer, ok bool)
	// Governance answers the verified governance verdicts.
	Governance(ctx context.Context) ODYSAnswer
}

// ---------------------------------------------------------------- DTOs

// RecordRef is one verified record.
type RecordRef struct {
	Contract      string `json:"contract"`
	RecordID      string `json:"record_id"`
	ContentSHA256 string `json:"content_sha256"`
	SealStatus    string `json:"seal_status"`
	DataState     string `json:"data_state"`
	// SourceDataState is the data state of the input a SHADOW score was
	// computed from (scores only).
	SourceDataState string `json:"source_data_state,omitempty"`
}

// Refusal is one record that was not served, and why. It names the record
// by id (when one could be read from a verified shape: a BrainView's
// episode, a contract record's id) and by the sha256 of its bytes, never by
// file path: a directory laid out by scenario would otherwise put that
// layout on the Brain plane (the server log has the paths).
type Refusal struct {
	RecordID   string   `json:"record_id"`
	FileSHA256 string   `json:"file_sha256"`
	Contract   string   `json:"contract"`
	Code       string   `json:"code"`
	Problems   []string `json:"problems"`
}

// TimeWindow is an absolute window (RFC 3339).
type TimeWindow struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// PlaneCompleteness is the completeness status of each BrainView plane.
type PlaneCompleteness struct {
	Logs       string `json:"logs"`
	Metrics    string `json:"metrics"`
	Traces     string `json:"traces"`
	Kubernetes string `json:"kubernetes"`
}

// ViewCounts are a BrainView's element counts.
type ViewCounts struct {
	Logs        int `json:"logs"`
	Metrics     int `json:"metrics"`
	Spans       int `json:"spans"`
	Pods        int `json:"pods"`
	Deployments int `json:"deployments"`
	Events      int `json:"events"`
}

// IndexRef names the replay index that vouches for a BrainView.
type IndexRef struct {
	Kind   string `json:"kind"`
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

// BrainViewRef is one sealed Factory BrainView served as REPLAY: its
// sha256 is listed by a replay index and re-verified on load.
type BrainViewRef struct {
	EpisodeID    string            `json:"episode_id"`
	SHA256       string            `json:"sha256"`
	Bytes        int64             `json:"bytes"`
	DataState    string            `json:"data_state"`
	Window       TimeWindow        `json:"window"`
	Completeness PlaneCompleteness `json:"completeness"`
	Counts       ViewCounts        `json:"counts"`
	// Reduced marks a reduced test fixture (a subset of the sealed view);
	// FullSHA256 is the sealed view it was reduced from.
	Reduced    bool   `json:"reduced"`
	FullSHA256 string `json:"full_sha256,omitempty"`
	// Origin is what the vouching index says the view is:
	// FACTORY_SEALED_VIEW, FACTORY_P6_REDUCED_FIXTURE, or
	// DAY9_CUSTODY_5S_FIXTURE (a historical Day 9 custody fixture projected
	// to the BrainView metric plane: not a Factory episode).
	Origin string `json:"origin"`
	// DisplayLabel is what a person is shown: REPLAY OF FRESH LIVE
	// EXPERIMENT (an evidence pack of kind CAMPAIGN), REPLAY (development)
	// (CREDITED_14), HISTORICAL FIXTURE or REDUCED TEST FIXTURE.
	DisplayLabel string `json:"display_label"`
	// PackKind is the evidence pack's pack_kind ("" when not stated).
	PackKind string `json:"pack_kind"`
	// EvidenceLabel is a bundle index's provenance label of the evidence
	// source (odys-export --evidence-label), shown beside DisplayLabel.
	EvidenceLabel string `json:"evidence_label,omitempty"`
	// Shape is the rule set the view verified under: ARENA_72427B7, or
	// RC_5S_EB3F29D7 (the release-candidate 5 s shape, only when the view
	// uses a candidate-only feature).
	Shape string   `json:"shape"`
	Index IndexRef `json:"index"`
	// ArenaCheck is VERIFIED when the bytes pass the arena.brainview.v1
	// strict decode, Validate rules and canonical form, or NOT_CANONICAL
	// when strict decode and the schema version pass and the verifier's
	// first finding is canonical form (ArenaDetail says where; later
	// Validate findings are not reported). REPLAY rests on the index sha256.
	ArenaCheck  string `json:"arena_check"`
	ArenaDetail string `json:"arena_detail,omitempty"`
}

// RecordIndex is everything a record source loaded.
type RecordIndex struct {
	Records    []RecordRef    `json:"records"`
	Refusals   []Refusal      `json:"refusals"`
	BrainViews []BrainViewRef `json:"brainviews"`
	// SetSHA256 is sha256 over the sorted content seals and BrainView
	// digests of everything served.
	SetSHA256 string `json:"set_sha256"`
}

// DecisionSummary is one decision in a list.
type DecisionSummary struct {
	DecisionID        string  `json:"decision_id"`
	IncidentID        string  `json:"incident_id"`
	EpisodeRef        string  `json:"episode_ref"`
	DataState         string  `json:"data_state"`
	Mode              string  `json:"mode"`
	DecidedAt         string  `json:"decided_at"`
	Outcome           string  `json:"outcome"`
	SelectedAction    string  `json:"selected_action"`
	Confidence        float64 `json:"confidence"`
	EvidenceGrade     string  `json:"evidence_grade"`
	PolicyResult      string  `json:"policy_result"`
	LeadingHypothesis string  `json:"leading_hypothesis"`
	ContentSHA256     string  `json:"content_sha256"`
	TraceBinding      string  `json:"trace_binding"`
}

// Binding is one hash link from a decision to another record.
type Binding struct {
	SHA256    string `json:"sha256"`
	Status    string `json:"status"`
	RecordID  string `json:"record_id"`
	DataState string `json:"data_state"`
}

// TraceBinding is the investigation trace a decision binds by hash.
// Status is BOUND (sealed trace found and every decision/trace rule
// holds), INVALID (found, rules fail: Problems), or NOT_LOADED.
type TraceBinding struct {
	Status    string          `json:"status"`
	SHA256    string          `json:"sha256"`
	DataState string          `json:"data_state"`
	Problems  []string        `json:"problems"`
	Record    json.RawMessage `json:"record"`
}

// EvidenceLink resolves one decision evidence item (claim -> evidence ->
// source JSON pointer). Status is RESOLVED (Value is the exact JSON at the
// pointer of the verified source), NOT_FOUND, TOO_LARGE, SOURCE_NOT_LOADED
// or SOURCE_INTEGRITY_FAILED; only RESOLVED carries a value.
type EvidenceLink struct {
	EvidenceID   string          `json:"evidence_id"`
	Kind         string          `json:"kind"`
	SourceSHA256 string          `json:"source_sha256"`
	JSONPointer  string          `json:"json_pointer"`
	Summary      string          `json:"summary"`
	SourceKind   string          `json:"source_kind"`
	SourceState  string          `json:"source_state"`
	Status       string          `json:"status"`
	Bytes        int             `json:"bytes"`
	Value        json.RawMessage `json:"value"`
}

// InputBindings are a decision's declared inputs and whether each is a
// loaded, verified record.
type InputBindings struct {
	BrainView Binding   `json:"brainview"`
	Features  []Binding `json:"features"`
	Scores    []Binding `json:"scores"`
}

// DecisionView is one decision's Brain view: the verified decision record
// (served as sealed), its trace binding, its evidence links and inputs.
type DecisionView struct {
	Summary  DecisionSummary `json:"summary"`
	Record   json.RawMessage `json:"record"`
	Trace    TraceBinding    `json:"trace"`
	Evidence []EvidenceLink  `json:"evidence"`
	Inputs   InputBindings   `json:"inputs"`
	// Revision2 is the decision's cutoff and sequence position.
	Revision2 DecisionRevision2 `json:"revision2"`
	// Explanation is the decision's explanation summary and bundle.
	Explanation DecisionExplanation `json:"explanation"`
	// Admission is the contract score admission gate re-run by Mission
	// Control for this decision.
	Admission ScoreAdmissionView `json:"admission"`
	// Governance is the verified governance verdict bound to this decision
	// (null when none is loaded).
	Governance *GovernanceView `json:"governance"`
}

// StreamRuntime is the runtime of a stream's latest score.
type StreamRuntime struct {
	DurationMs float64 `json:"duration_ms"`
	Platform   string  `json:"platform"`
	Python     string  `json:"python"`
}

// StreamStatus is one frozen SHADOW scoring stream. Status is SCORED,
// NOT_SCOREABLE or NO_RECORD (no verified score record for the stream);
// the value fields describe the latest verified record and are null when
// it has none.
type StreamStatus struct {
	StreamID             string         `json:"stream_id"`
	Status               string         `json:"status"`
	Reason               string         `json:"reason"`
	Detail               string         `json:"detail"`
	Parity               string         `json:"parity"`
	Records              int            `json:"records"`
	Scored               int            `json:"scored"`
	NotScoreable         int            `json:"not_scoreable"`
	LatestScoreID        string         `json:"latest_score_id"`
	Score                *float64       `json:"score"`
	Threshold            *float64       `json:"threshold"`
	Verdict              string         `json:"verdict"`
	ArtifactHashVerified *bool          `json:"artifact_hash_verified"`
	MissingFraction      *float64       `json:"missing_fraction"`
	CadenceOK            *bool          `json:"cadence_ok"`
	Runtime              *StreamRuntime `json:"runtime"`
	DataState            string         `json:"data_state"`
	SourceDataState      string         `json:"source_data_state"`
}

// FeatureSummary is one verified feature record's quality.
type FeatureSummary struct {
	FeatureRecordID string  `json:"feature_record_id"`
	ContractID      string  `json:"contract_id"`
	DataState       string  `json:"data_state"`
	SourceSHA256    string  `json:"source_sha256"`
	WindowFrom      string  `json:"window_from"`
	WindowTo        string  `json:"window_to"`
	NFeatures       int     `json:"n_features"`
	NMissing        int     `json:"n_missing"`
	MissingFraction float64 `json:"missing_fraction"`
	CadenceOK       bool    `json:"cadence_ok"`
	SampleIntervalS float64 `json:"sample_interval_s"`
	RequiredS       float64 `json:"required_interval_s"`
	ContentSHA256   string  `json:"content_sha256"`
	// SubjectKind and SubjectID (revision 2) are empty when the record has
	// no subject; ObservedThrough is empty when not stated.
	SubjectKind     string `json:"subject_kind"`
	SubjectID       string `json:"subject_id"`
	ObservedThrough string `json:"observed_through"`
}

// Disagreement compares SCORED, thresholded verdicts of different streams
// over the same source window. Status is COMPUTED, or NOT_COMPUTABLE with
// Reason when fewer than two streams scored one window.
type Disagreement struct {
	Status             string `json:"status"`
	Reason             string `json:"reason"`
	WindowsCompared    int    `json:"windows_compared"`
	WindowsDisagreeing int    `json:"windows_disagreeing"`
}

// Observability is the AI Observability view of the six SHADOW streams.
type Observability struct {
	Streams      []StreamStatus   `json:"streams"`
	Features     []FeatureSummary `json:"features"`
	Disagreement Disagreement     `json:"disagreement"`
	// Subjects is the latest score per (stream, subject).
	Subjects []StreamSubject `json:"subjects"`
}

// notConfigured answers every ODYS route UNAVAILABLE.
type notConfigured struct{}

func unconfigured() ODYSAnswer {
	return ODYSAnswer{Absent: &Availability{State: StateUnavailable, Reason: ReasonNotConfigured}}
}

func (notConfigured) Index(context.Context) ODYSAnswer         { return unconfigured() }
func (notConfigured) Decisions(context.Context) ODYSAnswer     { return unconfigured() }
func (notConfigured) Observability(context.Context) ODYSAnswer { return unconfigured() }
func (notConfigured) Replays(context.Context) ODYSAnswer       { return unconfigured() }
func (notConfigured) Decision(context.Context, string) (ODYSAnswer, bool) {
	return unconfigured(), true
}
func (notConfigured) Sequences(context.Context) ODYSAnswer  { return unconfigured() }
func (notConfigured) Governance(context.Context) ODYSAnswer { return unconfigured() }
func (notConfigured) Sequence(context.Context, string) (ODYSAnswer, bool) {
	return unconfigured(), true
}
func (notConfigured) World(context.Context, string) (ODYSAnswer, bool) {
	return unconfigured(), true
}

// NoODYSRecords is the ODYS source of a server started without one.
func NoODYSRecords() ODYSSource { return notConfigured{} }

// ---------------------------------------------------------------- contract revision 2

// SubjectRef is the service (or whole view) a score or feature record
// describes (revision 2).
type SubjectRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// RecordWindow is a contract window (from, to).
type RecordWindow struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// AdmissionEntry is one score record checked by Mission Control's port of
// the contract admission gate (contracts.score_admission) for one
// decision. Gate is ADMITTED, a refusal reason, CUTOFF_UNKNOWN (a
// revision-1 decision has no data_cutoff: the gate stops where it needs
// one) or NOT_LOADED (no verified record has that seal). Agreement compares
// the gate with what the Brain recorded: AGREES, DISAGREES,
// BRAIN_PARAMETER (the Brain refused for SUBJECT_MISMATCH or STALE, whose
// parameters Mission Control does not have), NOT_RECOMPUTED, or
// NOT_CONSIDERED (a loaded score for this view the Brain neither used nor
// rejected).
type AdmissionEntry struct {
	ScoreSHA256     string        `json:"score_sha256"`
	ScoreID         string        `json:"score_id"`
	StreamID        string        `json:"stream_id"`
	Status          string        `json:"status"`
	Subject         *SubjectRef   `json:"subject"`
	Window          *RecordWindow `json:"window"`
	ObservedThrough string        `json:"observed_through"`
	Gate            string        `json:"gate"`
	Detail          string        `json:"detail"`
	Selected        bool          `json:"selected"`
	UsedByBrain     bool          `json:"used_by_brain"`
	BrainRejection  string        `json:"brain_rejection"`
	BrainDetail     string        `json:"brain_detail"`
	Agreement       string        `json:"agreement"`
}

// ScoreAdmissionView is the admission gate re-run for one decision. Status
// is EVALUATED (the decision has a data_cutoff) or CUTOFF_UNKNOWN.
type ScoreAdmissionView struct {
	Status        string           `json:"status"`
	Cutoff        string           `json:"cutoff"`
	DataState     string           `json:"data_state"`
	Admitted      int              `json:"admitted"`
	Refused       int              `json:"refused"`
	NotEvaluable  int              `json:"not_evaluable"`
	Disagreements int              `json:"disagreements"`
	Entries       []AdmissionEntry `json:"entries"`
	Truncated     int              `json:"truncated"`
}

// ChangeReason is one reason a reassessment changed (revision 2).
type ChangeReason struct {
	Text        string   `json:"text"`
	EvidenceIDs []string `json:"evidence_ids"`
}

// DecisionChanges is a decision's before/after state in its sequence.
type DecisionChanges struct {
	LeadingBefore    string         `json:"leading_before"`
	LeadingAfter     string         `json:"leading_after"`
	DiagnosisChanged bool           `json:"diagnosis_changed"`
	OutcomeBefore    string         `json:"outcome_before"`
	OutcomeAfter     string         `json:"outcome_after"`
	ActionBefore     string         `json:"action_before"`
	ActionAfter      string         `json:"action_after"`
	Reasons          []ChangeReason `json:"reasons"`
}

// DecisionRevision2 is a decision's revision-2 position: Present is false
// for a revision-1 decision (every other field empty).
type DecisionRevision2 struct {
	Present     bool             `json:"present"`
	DataCutoff  string           `json:"data_cutoff"`
	ExpiresAt   string           `json:"expires_at"`
	Index       *int             `json:"index"`
	Trigger     string           `json:"trigger"`
	Final       bool             `json:"final"`
	FinalReason string           `json:"final_reason"`
	Changes     *DecisionChanges `json:"changes"`
	// SequenceID names the verified sequence that indexes this decision.
	SequenceID string `json:"sequence_id"`
}

// DecisionExplanation is a decision's explanation as Mission Control shows
// it: the summary and, when the decision carries one (revision 2,
// explanation.bundle), the explanation bundle. Present is false without a
// bundle.
type DecisionExplanation struct {
	Present bool               `json:"present"`
	Summary string             `json:"summary"`
	Bundle  *ExplanationBundle `json:"bundle"`
}

// ExplanationBundle is odys.decision.v2 explanation.bundle, field for field.
type ExplanationBundle struct {
	EvidenceWindow struct {
		From  string  `json:"from"`
		Onset *string `json:"onset"`
		To    string  `json:"to"`
	} `json:"evidence_window"`
	TopSignals       []ExplanationSignal    `json:"top_signals"`
	Confidence       ExplanationConfidence  `json:"confidence"`
	ModelHealth      ExplanationModelHealth `json:"model_health"`
	Authority        ExplanationAuthority   `json:"authority"`
	ActionBasis      ExplanationBasis       `json:"action_basis"`
	Gates            []ExplanationGate      `json:"gates"`
	DeployRisk       ExplanationDeployRisk  `json:"deploy_risk"`
	ExpectedEffect   ExplanationEffect      `json:"expected_effect"`
	EvaluationWindow struct {
		From string `json:"from"`
		To   string `json:"to"`
		Rule string `json:"rule"`
	} `json:"evaluation_window"`
}

// ExplanationSignal is one top signal: a telemetry likelihood factor or a
// healthy model with its own largest feature contributions.
type ExplanationSignal struct {
	Label       string   `json:"label"`
	Source      string   `json:"source"`
	Weight      float64  `json:"weight"`
	EvidenceIDs []string `json:"evidence_ids"`
	StreamID    *string  `json:"stream_id"`
	Features    []struct {
		Feature      string  `json:"feature"`
		Contribution float64 `json:"contribution"`
	} `json:"features"`
}

// ExplanationConfidence is the fused confidence and its parts.
type ExplanationConfidence struct {
	Rule               string                    `json:"rule"`
	Value              float64                   `json:"value"`
	Basis              string                    `json:"basis"`
	EvidencePart       float64                   `json:"evidence_part"`
	ModelPart          *float64                  `json:"model_part"`
	ModelWeight        float64                   `json:"model_weight"`
	EvidenceOnlyReason *string                   `json:"evidence_only_reason"`
	Contributions      []ExplanationContribution `json:"contributions"`
}

// ExplanationContribution is one source of the fused confidence.
type ExplanationContribution struct {
	Source      string  `json:"source"`
	ScoreSHA256 *string `json:"score_sha256"`
	Verdict     *string `json:"verdict"`
	Counted     bool    `json:"counted"`
	Weight      float64 `json:"weight"`
	Reason      string  `json:"reason"`
	// Level is the earned authority (SHADOW, ADVISE, ACT_LOW) of the
	// stream's model version; null for EVIDENCE.
	Level *string `json:"level"`
	// ModelVersion is the score record's stream.frozen_candidate_id.
	ModelVersion *string `json:"model_version"`
}

// ExplanationModelHealth counts the healthy, abstaining and counted models
// (healthy models at ADVISE or ACT_LOW).
type ExplanationModelHealth struct {
	Status     string `json:"status"`
	Healthy    int    `json:"healthy"`
	Abstaining int    `json:"abstaining"`
	Counted    int    `json:"counted"`
	Reason     string `json:"reason"`
}

// ExplanationAuthority is the earned model authority a decision used: the
// sha256 of the MODEL-AUTHORITY.json it read at campaign start and the level
// of each M1/M3/M4 stream version it saw.
type ExplanationAuthority struct {
	FileSHA256 string                       `json:"file_sha256"`
	Streams    []ExplanationAuthorityStream `json:"streams"`
}

// ExplanationAuthorityStream is one stream version and its level.
type ExplanationAuthorityStream struct {
	Stream       string `json:"stream"`
	ModelVersion string `json:"model_version"`
	Level        string `json:"level"`
}

// ExplanationBasis is why the selected action may be automatic:
// RULE_EVIDENCE, MODEL_AUTHORITY (a LOW action on ACT_LOW streams alone) or
// NONE (no non-escalate action selected).
type ExplanationBasis struct {
	Basis     string   `json:"basis"`
	StreamIDs []string `json:"stream_ids"`
	Reason    string   `json:"reason"`
}

// ExplanationGate is one gate (MODEL_HEALTH, TELEMETRY_HEALTH, ROLLOUT).
type ExplanationGate struct {
	Gate        string   `json:"gate"`
	Result      string   `json:"result"`
	Reason      string   `json:"reason"`
	EvidenceIDs []string `json:"evidence_ids"`
}

// ExplanationDeployRisk is the deploy risk of the leading workload, from
// Brain-visible rollout fields only (revision, opaque image id, timing).
type ExplanationDeployRisk struct {
	Level              string   `json:"level"`
	Score              float64  `json:"score"`
	Basis              string   `json:"basis"`
	Workload           *string  `json:"workload"`
	Revision           *int     `json:"revision"`
	ImageID            *string  `json:"image_id"`
	ImageChange        *string  `json:"image_change"`
	RolloutAt          *string  `json:"rollout_at"`
	SecondsBeforeOnset *float64 `json:"seconds_before_onset"`
	Reason             string   `json:"reason"`
	EvidenceIDs        []string `json:"evidence_ids"`
}

// ExplanationEffect is the expected effect of the selected action.
type ExplanationEffect struct {
	ActionID *string  `json:"action_id"`
	Kind     *string  `json:"kind"`
	Effect   string   `json:"effect"`
	Signals  []string `json:"signals"`
}

// HypothesisBrief is one hypothesis in a sequence step.
type HypothesisBrief struct {
	HypothesisID       string  `json:"hypothesis_id"`
	Mechanism          string  `json:"mechanism"`
	Statement          string  `json:"statement"`
	SuspectedComponent string  `json:"suspected_component"`
	Posterior          float64 `json:"posterior"`
	Status             string  `json:"status"`
}

// SequenceStep is one decision of a sequence. Loaded is false when no
// verified decision has the entry's seal (then only the entry's own
// fields are set).
type SequenceStep struct {
	Index             int              `json:"index"`
	DecisionID        string           `json:"decision_id"`
	DecisionSHA256    string           `json:"decision_sha256"`
	DataCutoff        string           `json:"data_cutoff"`
	Trigger           string           `json:"trigger"`
	Outcome           string           `json:"outcome"`
	Loaded            bool             `json:"loaded"`
	DecidedAt         string           `json:"decided_at"`
	ExpiresAt         string           `json:"expires_at"`
	Leading           *HypothesisBrief `json:"leading"`
	Hypotheses        int              `json:"hypotheses"`
	SelectedAction    string           `json:"selected_action"`
	SelectedActionKey string           `json:"selected_action_key"`
	Confidence        *float64         `json:"confidence"`
	EvidenceGrade     string           `json:"evidence_grade"`
	PolicyResult      string           `json:"policy_result"`
	Changes           *DecisionChanges `json:"changes"`
	Final             bool             `json:"final"`
	FinalReason       string           `json:"final_reason"`
	ScoresAdmitted    int              `json:"scores_admitted"`
	ScoresRefused     int              `json:"scores_refused"`
	Governance        string           `json:"governance"`
}

// SequenceSchedule is a sequence's fixed reassessment schedule.
type SequenceSchedule struct {
	Detection        string  `json:"detection"`
	ReassessEveryS   float64 `json:"reassess_every_s"`
	MaxReassessments int     `json:"max_reassessments"`
	HorizonS         float64 `json:"horizon_s"`
	ResolutionRule   string  `json:"resolution_rule"`
	PolicySHA256     string  `json:"policy_sha256"`
}

// SequenceSummary is one verified odys.decision.sequence.v1 record.
// Binding is BOUND (every decision is loaded and sequence_problems holds),
// INVALID (Problems) or INCOMPLETE (a decision is not loaded).
type SequenceSummary struct {
	SequenceID      string           `json:"sequence_id"`
	IncidentID      string           `json:"incident_id"`
	EpisodeRef      string           `json:"episode_ref"`
	BrainViewSHA256 string           `json:"brainview_sha256"`
	DataState       string           `json:"data_state"`
	Mode            string           `json:"mode"`
	FinalReason     string           `json:"final_reason"`
	Decisions       int              `json:"decisions"`
	Binding         string           `json:"binding"`
	Problems        []string         `json:"problems"`
	Schedule        SequenceSchedule `json:"schedule"`
	BrainName       string           `json:"brain_name"`
	BrainVersion    string           `json:"brain_version"`
	SourceGitSHA    string           `json:"source_git_sha"`
	ContentSHA256   string           `json:"content_sha256"`
}

// SequenceView is one sequence and its time-ordered steps.
type SequenceView struct {
	Summary SequenceSummary `json:"summary"`
	Steps   []SequenceStep  `json:"steps"`
}

// GovernanceRule is one governance rule result (values are not served).
type GovernanceRule struct {
	Rule   string `json:"rule"`
	Result string `json:"result"`
	Detail string `json:"detail"`
}

// GovernanceBudget is one safety budget after the verdict.
type GovernanceBudget struct {
	BudgetID string  `json:"budget_id"`
	Scope    string  `json:"scope"`
	Limit    float64 `json:"limit"`
	Consumed float64 `json:"consumed"`
}

// GovernanceAction is the governed action.
type GovernanceAction struct {
	ActionID     string `json:"action_id"`
	Kind         string `json:"kind"`
	Target       string `json:"target"`
	Refused      bool   `json:"refused"`
	BlastPods    int    `json:"blast_radius_pods"`
	BlastService int    `json:"blast_radius_services"`
}

// GovernanceView is an allowlisted projection of one verified
// odys.governance.verdict.v1 bound by seal to a verified decision. The
// verdict is computed from the decision, its trace, the governance config,
// an injected clock and an approval record only (no evaluator truth).
type GovernanceView struct {
	VerdictSHA256  string `json:"verdict_sha256"`
	DecisionID     string `json:"decision_id"`
	DecisionSHA256 string `json:"decision_sha256"`
	IncidentID     string `json:"incident_id"`
	DataState      string `json:"data_state"`
	Result         string `json:"result"`
	// Disposition is governance's classification of the verdict within its
	// incident (for example ACTION_REFUSED, REPEAT_OF_REFUSED, NO_ACTION,
	// DUPLICATE_OF_ALLOWED); empty when the verdict states none.
	Disposition      string             `json:"disposition"`
	EffectiveMode    string             `json:"effective_mode"`
	Execution        string             `json:"execution"`
	Action           *GovernanceAction  `json:"action"`
	ApprovalRequired bool               `json:"approval_required"`
	ApprovalSupplied bool               `json:"approval_supplied"`
	Rules            []GovernanceRule   `json:"rules"`
	Refusals         []GovernanceRule   `json:"refusals"`
	PolicyID         string             `json:"policy_id"`
	PolicyVersion    int                `json:"policy_version"`
	ConfigSHA256     string             `json:"config_sha256"`
	EvaluatedAt      string             `json:"evaluated_at"`
	LedgerSeq        int                `json:"ledger_seq"`
	LedgerSHA256     string             `json:"ledger_sha256"`
	Budgets          []GovernanceBudget `json:"budgets"`
}

// GovernanceSet is every verified governance verdict and every refusal.
type GovernanceSet struct {
	Verdicts []GovernanceView `json:"verdicts"`
	Refusals []Refusal        `json:"refusals"`
}

// WorldBucket is one time bucket of a service's server-side traffic.
type WorldBucket struct {
	Requests int      `json:"requests"`
	Errors   int      `json:"errors"`
	P95Ms    *float64 `json:"p95_ms"`
}

// WorldDatastore is one datastore slot a service uses.
type WorldDatastore struct {
	Slot   string `json:"slot"`
	Kind   string `json:"kind"`
	Ops    int    `json:"ops"`
	Errors int    `json:"errors"`
}

// WorldEvent is one Kubernetes event about a service's workload.
type WorldEvent struct {
	At     string `json:"at"`
	Type   string `json:"type"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// WorldService is one service of a replayed world, measured from the
// Brain-safe view only: SERVER spans (requests, errors, latency),
// Kubernetes status (last snapshot) and events.
type WorldService struct {
	Service     string           `json:"service"`
	Role        string           `json:"role"`
	Requests    int              `json:"requests"`
	Errors      int              `json:"errors"`
	ErrorRate   *float64         `json:"error_rate"`
	P50Ms       *float64         `json:"p50_ms"`
	P95Ms       *float64         `json:"p95_ms"`
	Buckets     []WorldBucket    `json:"buckets"`
	Pods        int              `json:"pods"`
	PodsReady   int              `json:"pods_ready"`
	Restarts    int              `json:"restarts"`
	Revision    *int             `json:"revision"`
	Datastores  []WorldDatastore `json:"datastores"`
	Events      []WorldEvent     `json:"events"`
	Symptoms    []string         `json:"symptoms"`
	PeakBucket  *int             `json:"peak_error_bucket"`
	FirstP95Ms  *float64         `json:"first_bucket_p95_ms"`
	PeakP95Ms   *float64         `json:"peak_bucket_p95_ms"`
	Application bool             `json:"application"`
}

// WorldEdge is one observed call between services (a span whose parent
// span belongs to another service). Kind is SYNC or ASYNC (a CONSUMER span).
type WorldEdge struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Kind   string `json:"kind"`
	Calls  int    `json:"calls"`
	Errors int    `json:"errors"`
}

// ReplayWorld is the observed topology and service symptoms of one REPLAY
// BrainView, derived from its bytes in the verification pass.
type ReplayWorld struct {
	EpisodeID       string         `json:"episode_id"`
	BrainViewSHA256 string         `json:"brainview_sha256"`
	Window          TimeWindow     `json:"window"`
	BucketS         float64        `json:"bucket_s"`
	Services        []WorldService `json:"services"`
	Edges           []WorldEdge    `json:"edges"`
	KubernetesFrom  string         `json:"kubernetes_covered_from"`
	Definitions     []string       `json:"definitions"`
}

// StreamSubject is one (stream, subject) of the SHADOW scoring streams:
// its latest verified score record (by window end, then production time).
// Bound is false for revision-1 scores (no binding: subject UNBOUND).
type StreamSubject struct {
	StreamID        string   `json:"stream_id"`
	SubjectKind     string   `json:"subject_kind"`
	SubjectID       string   `json:"subject_id"`
	Bound           bool     `json:"bound"`
	EpisodeRef      string   `json:"episode_ref"`
	BrainViewSHA256 string   `json:"brainview_sha256"`
	Records         int      `json:"records"`
	Scored          int      `json:"scored"`
	NotScoreable    int      `json:"not_scoreable"`
	LatestScoreID   string   `json:"latest_score_id"`
	LatestSHA256    string   `json:"latest_sha256"`
	Status          string   `json:"status"`
	Reason          string   `json:"reason"`
	Detail          string   `json:"detail"`
	Score           *float64 `json:"score"`
	Threshold       *float64 `json:"threshold"`
	Verdict         string   `json:"verdict"`
	WindowFrom      string   `json:"window_from"`
	WindowTo        string   `json:"window_to"`
	ObservedThrough string   `json:"observed_through"`
	MissingFraction float64  `json:"missing_fraction"`
	CadenceOK       bool     `json:"cadence_ok"`
	SourceDataState string   `json:"source_data_state"`
	// TopSignals are the latest record's own largest contributions (empty
	// when it abstained or its stream has no contribution method).
	TopSignals []ModelSignal `json:"top_signals"`
	// Points is every verified score record of this (stream, subject,
	// view) in window order: the served anomaly-score timeline. A
	// NOT_SCOREABLE record has a null score and states its reason.
	Points []ScorePoint `json:"points"`
}

// ScorePoint is one verified score record of a StreamSubject, exactly as
// recorded (window end, status, score, verdict, abstention reason and its
// detail, and the record's top signals).
type ScorePoint struct {
	WindowTo string   `json:"window_to"`
	Status   string   `json:"status"`
	Reason   string   `json:"reason"`
	Detail   string   `json:"detail"`
	Score    *float64 `json:"score"`
	Verdict  string   `json:"verdict"`
	// TopSignals: the record's contributions of largest magnitude (at most
	// TopSignalsN), as recorded; empty for an abstention.
	TopSignals         []ModelSignal `json:"top_signals"`
	ContributionMethod string        `json:"contribution_method"`
}

// ModelSignal is one feature contribution of a score record, as recorded.
type ModelSignal struct {
	Feature      string  `json:"feature"`
	Contribution float64 `json:"contribution"`
}

// TopSignalsN is how many contributions a ScorePoint carries.
const TopSignalsN = 3
