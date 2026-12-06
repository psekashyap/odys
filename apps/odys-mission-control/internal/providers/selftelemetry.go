package providers

// odys.self-telemetry.v1 (written by factory/self_observability.py): how
// ODYS itself ran, derived after the fact from its own records: pipeline
// stage latencies, Brain decisions, governance verdicts and the approval
// queue, token buckets and cooldowns, the model streams (health, inference
// latency, score distributions, drift, a bounded inference log), incident
// report outcomes and the safety guards and conformance status. It is ODYS's
// own telemetry, never the world's, never an input of the Brain, and Mission
// Control only displays it.

// SelfDist is a distribution summary (seconds or counts).
type SelfDist struct {
	Count int      `json:"count"`
	P50   *float64 `json:"p50"`
	P95   *float64 `json:"p95"`
	Max   *float64 `json:"max"`
}

// SelfStage is the latency of one pipeline stage.
type SelfStage struct {
	Stage string   `json:"stage"`
	Count int      `json:"count"`
	P50   *float64 `json:"p50"`
	P95   *float64 `json:"p95"`
	Max   *float64 `json:"max"`
}

// SelfCount is one labelled count; exactly one label field is set.
type SelfCount struct {
	Severity string `json:"severity,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Outcome  string `json:"outcome,omitempty"`
	Result   string `json:"result,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Count    int    `json:"count"`
}

// SelfDecisionCount counts decisions by mode and policy tier.
type SelfDecisionCount struct {
	Mode  string `json:"mode"`
	Tier  string `json:"tier"`
	Count int    `json:"count"`
}

// SelfBrain is the Brain's part.
type SelfBrain struct {
	Incidents        []SelfCount         `json:"incidents"`
	Decisions        []SelfDecisionCount `json:"decisions"`
	InvestigationEnd []SelfCount         `json:"investigation_end"`
	Rounds           *SelfDist           `json:"rounds"`
	Queries          *SelfDist           `json:"queries"`
}

// SelfVerdictCount counts governance verdicts by result and refusal rule.
type SelfVerdictCount struct {
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
	Count   int    `json:"count"`
}

// SelfApprovals is the approval queue.
type SelfApprovals struct {
	Pending       int         `json:"pending"`
	Outcomes      []SelfCount `json:"outcomes"`
	WaitS         *SelfDist   `json:"wait_s"`
	MinExpiresInS *float64    `json:"min_expires_in_s"`
}

// SelfBucket is a governance token bucket after its last verdict.
type SelfBucket struct {
	Action string   `json:"action"`
	Tokens *float64 `json:"tokens"`
}

// SelfCooldown says whether an action was cooling down at its last verdict.
type SelfCooldown struct {
	Action string `json:"action"`
	Active bool   `json:"active"`
}

// SelfActionCount counts connector answers by action and outcome.
type SelfActionCount struct {
	Action  string `json:"action"`
	Outcome string `json:"outcome"`
	Count   int    `json:"count"`
}

// SelfGovernance is the governance part.
type SelfGovernance struct {
	Verdicts     []SelfVerdictCount `json:"verdicts"`
	Approvals    SelfApprovals      `json:"approvals"`
	TokenBuckets []SelfBucket       `json:"token_buckets"`
	Cooldowns    []SelfCooldown     `json:"cooldowns"`
	Actions      []SelfActionCount  `json:"actions"`
	RecoveryS    *SelfDist          `json:"recovery_s"`
}

// SelfLatency is an inference latency summary in milliseconds.
type SelfLatency struct {
	P50 *float64 `json:"p50"`
	P95 *float64 `json:"p95"`
	P99 *float64 `json:"p99"`
}

// SelfScores is the score distribution of one stream.
type SelfScores struct {
	Count int      `json:"count"`
	Min   *float64 `json:"min"`
	P50   *float64 `json:"p50"`
	P90   *float64 `json:"p90"`
	P99   *float64 `json:"p99"`
	Max   *float64 `json:"max"`
	Mean  *float64 `json:"mean"`
}

// SelfDrift is the report-only drift indicator of one stream.
type SelfDrift struct {
	Statistic       string   `json:"statistic"`
	Value           *float64 `json:"value"`
	BaselineWindows int      `json:"baseline_windows"`
	CurrentWindows  int      `json:"current_windows"`
}

// SelfModel is the health of one model stream.
type SelfModel struct {
	Stream            string       `json:"stream"`
	ModelVersion      *string      `json:"model_version"`
	AuthorityLevel    string       `json:"authority_level"`
	Scored            int          `json:"scored"`
	Abstained         int          `json:"abstained"`
	AbstainReasons    []SelfCount  `json:"abstain_reasons"`
	InferenceMs       *SelfLatency `json:"inference_ms"`
	InputCompleteness *float64     `json:"input_completeness"`
	Scores            *SelfScores  `json:"scores"`
	Drift             SelfDrift    `json:"drift"`
}

// SelfInference is one entry of the bounded inference log.
type SelfInference struct {
	Stream     string   `json:"stream"`
	Subject    string   `json:"subject"`
	WindowTo   *string  `json:"window_to"`
	Status     *string  `json:"status"`
	Score      *float64 `json:"score"`
	Reason     *string  `json:"reason"`
	DurationMs *float64 `json:"duration_ms"`
}

// SelfTokens are the LLM tokens of the incident-report narrator.
type SelfTokens struct {
	Input  int `json:"input"`
	Output int `json:"output"`
}

// SelfReports is the incident-report part.
type SelfReports struct {
	Results         []SelfCount `json:"results"`
	AcceptanceRate  *float64    `json:"acceptance_rate"`
	FallbackRate    *float64    `json:"fallback_rate"`
	LLMLatencyS     *SelfDist   `json:"llm_latency_s"`
	Tokens          SelfTokens  `json:"tokens"`
	CostEstimateUSD *float64    `json:"cost_estimate_usd"`
}

// SelfConformance is the conformance checker's status.
type SelfConformance struct {
	Status     string `json:"status"`
	Violations int    `json:"violations"`
	Files      int    `json:"files"`
}

// SelfSafety is the safety part.
type SelfSafety struct {
	GuardEvents []SelfCount     `json:"guard_events"`
	Conformance SelfConformance `json:"conformance"`
}

// SelfTraces counts the traces of ODYS's own trace store.
type SelfTraces struct {
	Count int `json:"count"`
	Spans int `json:"spans"`
}

// SelfTelemetry is one served odys.self-telemetry.v1 record.
type SelfTelemetry struct {
	Statement     string          `json:"statement"`
	Partial       bool            `json:"partial"`
	Episodes      int             `json:"episodes"`
	Stages        []SelfStage     `json:"stages"`
	Brain         SelfBrain       `json:"brain"`
	Governance    SelfGovernance  `json:"governance"`
	Models        []SelfModel     `json:"models"`
	InferenceLog  []SelfInference `json:"inference_log"`
	Reports       SelfReports     `json:"reports"`
	Safety        SelfSafety      `json:"safety"`
	Traces        SelfTraces      `json:"traces"`
	ContentSHA256 string          `json:"content_sha256"`
	FileSHA256    string          `json:"file_sha256"`
}
