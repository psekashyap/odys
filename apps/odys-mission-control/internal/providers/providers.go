// Package providers is the read-only seam where a future Brain and its
// models plug into the Brain plane. Every record type mirrors its JSON
// Schema in api/schemas (pinned by TestRecordsMirrorSchemas), and every
// interface is read-only. No producer is authorized yet: the default
// implementations answer NOT_IMPLEMENTED (or UNAVAILABLE) and never return
// a value, so nothing on the Brain plane is ever fabricated.
//
// Brain-plane records reference evidence only through BrainView digests
// and JSON pointers. They carry no truth, fault, family or actuator field
// (TestNoTruthFields), and this package never depends on the evaluator
// plane: evaluator scoring of frozen Brain outputs lives in
// internal/evalplane and never flows back here.
package providers

import "context"

// States of a capability without data (the envelope states).
const (
	StateNotImplemented = "NOT_IMPLEMENTED"
	StateUnavailable    = "UNAVAILABLE"
)

// Availability explains why a capability has no data.
type Availability struct {
	State    string
	Reason   string
	Contract string
}

// Result is one provider answer: either Items (possibly empty) from a real
// producer, or a non-nil Absent saying why there is no producer.
type Result[T any] struct {
	Items  []T
	Absent *Availability
}

// Query scopes a Brain-plane request to one episode and a window-relative
// time range.
type Query struct {
	EpisodeID string
	FromS     float64
	ToS       float64
}

// ---------------------------------------------------------------- records

// WindowRel is a window-relative interval in seconds.
type WindowRel struct {
	FromS float64 `json:"from_s"`
	ToS   float64 `json:"to_s"`
}

// EvidenceRef points into a BrainView.
type EvidenceRef struct {
	BrainViewSHA256 string `json:"brainview_sha256"`
	JSONPointer     string `json:"json_pointer"`
}

// ModelDescriptor is odys.model.descriptor.v1.
type ModelDescriptor struct {
	ModelID                  string `json:"model_id"`
	Kind                     string `json:"kind"`
	Version                  string `json:"version"`
	ArtifactSHA256           string `json:"artifact_sha256"`
	FeatureContractSHA256    string `json:"feature_contract_sha256"`
	TrainingCatalogueVersion string `json:"training_catalogue_version"`
	TrainingSplitRef         string `json:"training_split_ref"`
	CreatedAt                string `json:"created_at"`
	Status                   string `json:"status"`
}

// FeatureDrift is one drift statistic.
type FeatureDrift struct {
	Feature string  `json:"feature"`
	Stat    string  `json:"stat"`
	Value   float64 `json:"value"`
	Ref     float64 `json:"ref"`
}

// HealthLatency is the latency summary of odys.model.health.v1.
type HealthLatency struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
}

// ModelHealth is odys.model.health.v1.
type ModelHealth struct {
	ModelID           string         `json:"model_id"`
	WindowRel         WindowRel      `json:"window_rel"`
	InputCompleteness float64        `json:"input_completeness"`
	FeatureDrift      []FeatureDrift `json:"feature_drift"`
	LatencyMs         HealthLatency  `json:"latency_ms"`
	ErrorRate         float64        `json:"error_rate"`
}

// TelemetryLatency is the latency summary of inference telemetry.
type TelemetryLatency struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
}

// InferenceTelemetry is odys.model.inference.telemetry.v1.
type InferenceTelemetry struct {
	ModelID   string           `json:"model_id"`
	WindowRel WindowRel        `json:"window_rel"`
	Requests  int64            `json:"requests"`
	LatencyMs TelemetryLatency `json:"latency_ms"`
	Errors    int64            `json:"errors"`
}

// InputRef names the BrainView inputs of one inference.
type InputRef struct {
	BrainViewSHA256 string   `json:"brainview_sha256"`
	JSONPointers    []string `json:"json_pointers"`
}

// InferenceRecord is odys.inference.record.v1 (detections and inference
// logs).
type InferenceRecord struct {
	InferenceID   string    `json:"inference_id"`
	ModelID       string    `json:"model_id"`
	EpisodeID     string    `json:"episode_id"`
	WindowRel     WindowRel `json:"window_rel"`
	InputRef      InputRef  `json:"input_ref"`
	Score         float64   `json:"score"`
	Threshold     float64   `json:"threshold"`
	ProducedAtRel float64   `json:"produced_at_rel"`
}

// Histogram is a score histogram.
type Histogram struct {
	Edges  []float64 `json:"edges"`
	Counts []int64   `json:"counts"`
}

// ScoreDistribution is odys.anomaly.score.dist.v1.
type ScoreDistribution struct {
	ModelID   string    `json:"model_id"`
	WindowRel WindowRel `json:"window_rel"`
	Histogram Histogram `json:"histogram"`
}

// Signal is one incident signal.
type Signal struct {
	InferenceID string `json:"inference_id,omitempty"`
	RuleID      string `json:"rule_id,omitempty"`
}

// Incident is odys.incident.v1.
type Incident struct {
	IncidentID   string        `json:"incident_id"`
	OpenedAtRel  float64       `json:"opened_at_rel"`
	Services     []string      `json:"services"`
	Signals      []Signal      `json:"signals"`
	EvidenceRefs []EvidenceRef `json:"evidence_refs"`
}

// IncidentCluster is odys.incident.cluster.v1.
type IncidentCluster struct {
	ClusterID   string   `json:"cluster_id"`
	IncidentIDs []string `json:"incident_ids"`
	MethodRef   string   `json:"method_ref"`
	OpenedAtRel float64  `json:"opened_at_rel"`
}

// RCAHypothesis is odys.rca.hypothesis.v1.
type RCAHypothesis struct {
	HypothesisID     string        `json:"hypothesis_id"`
	IncidentID       string        `json:"incident_id"`
	CandidateService string        `json:"candidate_service"`
	Rank             int           `json:"rank"`
	EvidenceRefs     []EvidenceRef `json:"evidence_refs"`
}

// Attribution is one explanation weight.
type Attribution struct {
	FeatureRef string  `json:"feature_ref"`
	Weight     float64 `json:"weight"`
}

// Explanation is odys.explanation.v1.
type Explanation struct {
	SubjectRef   string        `json:"subject_ref"`
	Method       string        `json:"method"`
	Attributions []Attribution `json:"attributions"`
	EvidenceRefs []EvidenceRef `json:"evidence_refs"`
}

// ActionParam is one numeric action parameter.
type ActionParam struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

// Action is a proposed action (never executed in v1).
type Action struct {
	Kind          string        `json:"kind"`
	TargetService string        `json:"target_service"`
	Params        []ActionParam `json:"params"`
}

// Decision is odys.decision.v1.
type Decision struct {
	DecisionID     string        `json:"decision_id"`
	IncidentID     string        `json:"incident_id"`
	PolicyID       string        `json:"policy_id"`
	Action         Action        `json:"action"`
	Status         string        `json:"status"`
	RationaleRefs  []EvidenceRef `json:"rationale_refs"`
	FrozenAtRel    float64       `json:"frozen_at_rel"`
	DecisionSHA256 string        `json:"decision_sha256"`
}

// RuleResult is one policy rule outcome.
type RuleResult struct {
	RuleID string `json:"rule_id"`
	Result string `json:"result"`
}

// Budget is a limit and its use.
type Budget struct {
	Limit float64 `json:"limit"`
	Used  float64 `json:"used"`
}

// PolicyEvaluation is odys.policy.evaluation.v1.
type PolicyEvaluation struct {
	DecisionID        string       `json:"decision_id"`
	PolicyID          string       `json:"policy_id"`
	Rules             []RuleResult `json:"rules"`
	BlastRadiusBudget Budget       `json:"blast_radius_budget"`
}

// SafetyBudget is odys.safety.budget.v1.
type SafetyBudget struct {
	BudgetID string    `json:"budget_id"`
	Scope    string    `json:"scope"`
	Limit    float64   `json:"limit"`
	Consumed float64   `json:"consumed"`
	Window   WindowRel `json:"window"`
}

// Approval is odys.approval.v1 (a human approval of a frozen decision).
type Approval struct {
	DecisionSHA256 string `json:"decision_sha256"`
	Approver       string `json:"approver"`
	Channel        string `json:"channel"`
	Verdict        string `json:"verdict"`
	At             string `json:"at"`
}

// RecoveryObservation is odys.recovery.evaluation.v1: the Brain-side
// observed recovery of a frozen decision (never scored against truth here).
type RecoveryObservation struct {
	DecisionSHA256       string        `json:"decision_sha256"`
	ObservedRecoveryRefs []EvidenceRef `json:"observed_recovery_refs"`
}

// ---------------------------------------------------------------- interfaces

// ModelRegistry lists model descriptors.
type ModelRegistry interface {
	Models(ctx context.Context) Result[ModelDescriptor]
}

// ModelHealthSource reports model health and inference telemetry.
type ModelHealthSource interface {
	Health(ctx context.Context, q Query) Result[ModelHealth]
	Telemetry(ctx context.Context, q Query) Result[InferenceTelemetry]
}

// DetectionSource reports inferences (detections, inference logs) and
// anomaly-score distributions.
type DetectionSource interface {
	Detections(ctx context.Context, q Query) Result[InferenceRecord]
	ScoreDistributions(ctx context.Context, q Query) Result[ScoreDistribution]
}

// IncidentSource reports incidents and their clusters.
type IncidentSource interface {
	Incidents(ctx context.Context, q Query) Result[Incident]
	Clusters(ctx context.Context, q Query) Result[IncidentCluster]
}

// RCASource reports root-cause hypotheses.
type RCASource interface {
	Hypotheses(ctx context.Context, q Query) Result[RCAHypothesis]
}

// ExplanationSource reports explainable evidence.
type ExplanationSource interface {
	Explanations(ctx context.Context, q Query) Result[Explanation]
}

// DecisionSource reports frozen decisions and their policy evaluations.
type DecisionSource interface {
	Decisions(ctx context.Context, q Query) Result[Decision]
	PolicyEvaluations(ctx context.Context, q Query) Result[PolicyEvaluation]
}

// SafetySource reports safety budgets, human approvals and observed
// recoveries.
type SafetySource interface {
	Budgets(ctx context.Context, q Query) Result[SafetyBudget]
	Approvals(ctx context.Context, q Query) Result[Approval]
	Recoveries(ctx context.Context, q Query) Result[RecoveryObservation]
}

// Registry is the set of Brain-plane providers.
type Registry struct {
	Models      ModelRegistry
	Health      ModelHealthSource
	Detections  DetectionSource
	Incidents   IncidentSource
	RCA         RCASource
	Explanation ExplanationSource
	Decisions   DecisionSource
	Safety      SafetySource
	// ODYS serves verified ODYS contract records (odys.go); nil means
	// none is configured.
	ODYS ODYSSource
}

// notImplemented answers every capability with NOT_IMPLEMENTED and its
// contract. It never returns a value.
type notImplemented struct{}

func absent[T any](contract string) Result[T] {
	return Result[T]{Absent: &Availability{State: StateNotImplemented, Contract: contract}}
}

func (notImplemented) Models(context.Context) Result[ModelDescriptor] {
	return absent[ModelDescriptor]("odys.model.descriptor.v1")
}
func (notImplemented) Health(context.Context, Query) Result[ModelHealth] {
	return absent[ModelHealth]("odys.model.health.v1")
}
func (notImplemented) Telemetry(context.Context, Query) Result[InferenceTelemetry] {
	return absent[InferenceTelemetry]("odys.model.inference.telemetry.v1")
}
func (notImplemented) Detections(context.Context, Query) Result[InferenceRecord] {
	return absent[InferenceRecord]("odys.inference.record.v1")
}
func (notImplemented) ScoreDistributions(context.Context, Query) Result[ScoreDistribution] {
	return absent[ScoreDistribution]("odys.anomaly.score.dist.v1")
}
func (notImplemented) Incidents(context.Context, Query) Result[Incident] {
	return absent[Incident]("odys.incident.v1")
}
func (notImplemented) Clusters(context.Context, Query) Result[IncidentCluster] {
	return absent[IncidentCluster]("odys.incident.cluster.v1")
}
func (notImplemented) Hypotheses(context.Context, Query) Result[RCAHypothesis] {
	return absent[RCAHypothesis]("odys.rca.hypothesis.v1")
}
func (notImplemented) Explanations(context.Context, Query) Result[Explanation] {
	return absent[Explanation]("odys.explanation.v1")
}
func (notImplemented) Decisions(context.Context, Query) Result[Decision] {
	return absent[Decision]("odys.decision.v1")
}
func (notImplemented) PolicyEvaluations(context.Context, Query) Result[PolicyEvaluation] {
	return absent[PolicyEvaluation]("odys.policy.evaluation.v1")
}
func (notImplemented) Budgets(context.Context, Query) Result[SafetyBudget] {
	return absent[SafetyBudget]("odys.safety.budget.v1")
}
func (notImplemented) Approvals(context.Context, Query) Result[Approval] {
	return absent[Approval]("odys.approval.v1")
}
func (notImplemented) Recoveries(context.Context, Query) Result[RecoveryObservation] {
	return absent[RecoveryObservation]("odys.recovery.evaluation.v1")
}

// Default is the v1 registry: no producer is authorized, so every
// capability is NOT_IMPLEMENTED.
func Default() Registry {
	n := notImplemented{}

	return Registry{Models: n, Health: n, Detections: n, Incidents: n, RCA: n, Explanation: n, Decisions: n, Safety: n, ODYS: NoODYSRecords()}
}
