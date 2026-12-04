package providers

import "encoding/json"

// odys.live-operation.v1 (written by ops/factory/v2/governance.py
// operations): the operational record of one governed LIVE decision,
// projected read-only from the governance state. It links the observation,
// the decision, the governance verdict and its live authority, the
// connector's answer or refusal, the recorded outcome and an attribution
// status computed without evaluator truth. It is not evaluator truth, it is
// never a scientific result, and Mission Control only displays it.

// LiveOpObservation is the sealed observation the decision bound.
type LiveOpObservation struct {
	SHA256         string          `json:"sha256"`
	EpisodeRef     *string         `json:"episode_ref"`
	File           *string         `json:"file"`
	Window         json.RawMessage `json:"window"`
	EvidenceCutoff *string         `json:"evidence_cutoff"`
	TraceSHA256    *string         `json:"trace_sha256"`
}

// LiveOpAction is the decision's action.
type LiveOpAction struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
}

// LiveOpDecision names the sealed decision.
type LiveOpDecision struct {
	DecisionID     string        `json:"decision_id"`
	DecisionSHA256 string        `json:"decision_sha256"`
	IncidentID     *string       `json:"incident_id"`
	Action         *LiveOpAction `json:"action"`
}

// LiveOpLedgerRef is a governance ledger entry reference.
type LiveOpLedgerRef struct {
	Seq    int    `json:"seq"`
	SHA256 string `json:"sha256"`
}

// LiveOpGovernance is the verdict and its live authorization.
type LiveOpGovernance struct {
	VerdictSHA256       string          `json:"verdict_sha256"`
	Ledger              LiveOpLedgerRef `json:"ledger"`
	Result              string          `json:"result"`
	EffectiveMode       string          `json:"effective_mode"`
	EvaluatedAt         string          `json:"evaluated_at"`
	AuthorizedBy        *string         `json:"authorized_by"`
	ClusterContext      *string         `json:"cluster_context"`
	Namespace           *string         `json:"namespace"`
	ApprovalSupplied    bool            `json:"approval_supplied"`
	LiveAuthoritySHA256 string          `json:"live_authority_sha256"`
}

// LiveOpExecution is the connector's answer, refusal or its absence.
// Executed is null when it cannot be known (submitted, never answered).
type LiveOpExecution struct {
	State                  string   `json:"state"`
	Status                 *string  `json:"status"`
	FinalOutcome           *string  `json:"final_outcome"`
	Executed               *bool    `json:"executed"`
	ExecutionReceiptSHA256 *string  `json:"execution_receipt_sha256"`
	ConnectorRuleCodes     []string `json:"connector_rule_codes"`
	Problems               []string `json:"problems"`
	Reconciled             bool     `json:"reconciled"`
}

// LiveOpEvidence names the sealed telemetry stage the outcome was measured on.
type LiveOpEvidence struct {
	StageSumsSHA256 *string `json:"stage_sums_sha256"`
	ExportSHA256    *string `json:"export_sha256"`
	SummarySHA256   *string `json:"summary_sha256"`
}

// LiveOpOutcome is the recorded outcome, pending, or not applicable.
type LiveOpOutcome struct {
	State             string          `json:"state"`
	Outcome           *string         `json:"outcome"`
	RecoveryS         *float64        `json:"recovery_s"`
	MeasurementSHA256 *string         `json:"measurement_sha256"`
	Evidence          *LiveOpEvidence `json:"evidence"`
	Reasons           []string        `json:"reasons"`
}

// LiveOpAttribution is the operational attribution status (no evaluator
// truth): never a credit to the Brain.
type LiveOpAttribution struct {
	Status                   string `json:"status"`
	RecoveryFollowedAction   bool   `json:"recovery_followed_action"`
	BrainCreditedForRecovery bool   `json:"brain_credited_for_recovery"`
}

// LiveOperation is one served record.
type LiveOperation struct {
	Seq           int               `json:"seq"`
	OperationRef  string            `json:"operation_ref"`
	Statement     string            `json:"statement"`
	Observation   LiveOpObservation `json:"observation"`
	Decision      LiveOpDecision    `json:"decision"`
	Governance    LiveOpGovernance  `json:"governance"`
	Execution     LiveOpExecution   `json:"execution"`
	Outcome       LiveOpOutcome     `json:"outcome"`
	Attribution   LiveOpAttribution `json:"attribution"`
	ContentSHA256 string            `json:"content_sha256"`
	FileSHA256    string            `json:"file_sha256"`
}

// LiveOpRefusal names a record that was not served.
type LiveOpRefusal struct {
	Seq  int    `json:"seq"`
	Code string `json:"code"`
}

// LiveOperationSet is what the live-operations route answers.
type LiveOperationSet struct {
	Statement  string          `json:"statement"`
	Operations []LiveOperation `json:"operations"`
	Refusals   []LiveOpRefusal `json:"refusals"`
}
