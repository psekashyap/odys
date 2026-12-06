package providers

// IncidentReport is one odys.incident-report.v1 record (apps/odys-reports):
// the incident report of one sealed decision, rendered from Brain-safe inputs
// only (the decision, its sequence, the governance verdict and the connector
// outcome; never evaluator truth). Markdown is what is shown: the deterministic
// template, or an LLM's rewrite of it that passed the grounding check. The
// LLM only restates what ODYS recorded; it decides and suggests nothing.
type IncidentReport struct {
	Schema                  string             `json:"schema"`
	EpisodeRef              string             `json:"episode_ref"`
	DecisionID              string             `json:"decision_id"`
	DecisionIndex           int                `json:"decision_index"`
	DecisionSHA256          string             `json:"decision_sha256"`
	SequenceSHA256          *string            `json:"sequence_sha256"`
	ExplanationBundleSHA256 *string            `json:"explanation_bundle_sha256"`
	BundleSHA256            string             `json:"bundle_sha256"`
	DataState               *string            `json:"data_state"`
	Inputs                  []IncidentInput    `json:"inputs"`
	Notes                   []string           `json:"notes"`
	Shown                   string             `json:"shown"`
	Badge                   string             `json:"badge"`
	Markdown                string             `json:"markdown"`
	TemplateMarkdown        string             `json:"template_markdown"`
	Citations               []IncidentCitation `json:"citations"`
	LLM                     IncidentLLM        `json:"llm"`
	Grounding               IncidentGrounding  `json:"grounding"`
	GeneratedAt             string             `json:"generated_at"`
	ContentSHA256           string             `json:"content_sha256"`
}

// IncidentInput is one Brain-safe file a report was made from.
type IncidentInput struct {
	File   string `json:"file"`
	Schema string `json:"schema"`
	SHA256 string `json:"sha256"`
}

// IncidentCitation is one evidence item a report may cite as [ev:ID].
type IncidentCitation struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
}

// IncidentLLM records the narrator request of a report (no key, no prompt
// text): what was asked of which model, what it cost (an estimate) and why
// its text was or was not shown.
type IncidentLLM struct {
	Provider        string   `json:"provider"`
	Model           *string  `json:"model"`
	Status          string   `json:"status"`
	Reason          *string  `json:"reason"`
	PromptSHA256    *string  `json:"prompt_sha256"`
	ResponseSHA256  *string  `json:"response_sha256"`
	InputTokens     *int     `json:"input_tokens"`
	OutputTokens    *int     `json:"output_tokens"`
	LatencyMS       *int     `json:"latency_ms"`
	CostEstimateUSD *float64 `json:"cost_estimate_usd"`
	CostNote        *string  `json:"cost_note"`
	CacheHit        bool     `json:"cache_hit"`
	StopReason      *string  `json:"stop_reason"`
	PromptVersion   string   `json:"prompt_version"`
}

// IncidentGrounding is the strict grounding check of the LLM text (nil
// Passed: no text was checked). Failures are the failing sentences, one
// entry per rule and offending word; Problems are the same in words.
type IncidentGrounding struct {
	Passed   *bool                      `json:"passed"`
	Problems []string                   `json:"problems"`
	Failures []IncidentGroundingFailure `json:"failures"`
}

// IncidentGroundingFailure is one failure of the strict grounding check: the
// section (nil for the whole text), the sentence index within it (1-based;
// nil for a structural failure), the rule and the offending word.
type IncidentGroundingFailure struct {
	Section  *string `json:"section"`
	Sentence *int    `json:"sentence"`
	Rule     string  `json:"rule"`
	Token    *string `json:"token"`
}

// IncidentReportRefusal names a record that did not verify (its path relative
// to the reports directory).
type IncidentReportRefusal struct {
	Path string `json:"path"`
	Code string `json:"code"`
}

// IncidentReports is a verified reports directory, keyed by decision id.
type IncidentReports struct {
	Reports  map[string]IncidentReport
	Refusals []IncidentReportRefusal
}
