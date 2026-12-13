package odysrec

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// Typed views of the four contracts: only the fields the cross-field rules
// and the Mission Control views read. A record is decoded into these only
// after its JSON Schema validation passed (the schema is closed, so no
// field is silently dropped from what is served: the served body is the
// verified record itself).

type seal struct {
	Method        string `json:"method"`
	ContentSHA256 string `json:"content_sha256"`
}

type head struct {
	Schema        string  `json:"schema"`
	SchemaVersion string  `json:"schema_version"`
	DataState     *string `json:"data_state"`
	// evaluator-record markers (odys.*.evaluation.v1 and truth records);
	// a Brain-plane reader refuses any record carrying one
	TruthSeal     json.RawMessage `json:"truth_seal"`
	SubjectSHA256 json.RawMessage `json:"subject_sha256"`
}

// Features is odys.model.features.v1.
type Features struct {
	FeatureRecordID string `json:"feature_record_id"`
	DataState       string `json:"data_state"`
	FeatureContract struct {
		ContractID        string   `json:"contract_id"`
		NFeatures         int      `json:"n_features"`
		Names             []string `json:"names"`
		NamesSHA256       string   `json:"names_sha256"`
		RequiredIntervalS float64  `json:"required_interval_s"`
	} `json:"feature_contract"`
	Source struct {
		CadenceOK       bool    `json:"cadence_ok"`
		EpisodeRef      string  `json:"episode_ref"`
		SampleIntervalS float64 `json:"sample_interval_s"`
		SchemaVersion   string  `json:"schema_version"`
		SHA256          string  `json:"sha256"`
		// ObservedThrough (revision 2) is the latest source sample any
		// present feature read.
		ObservedThrough *string `json:"observed_through"`
	} `json:"source"`
	// Subject (revision 2) is the service or view the features describe.
	Subject *Subject `json:"subject"`
	Window  struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Index *int   `json:"index"`
	} `json:"window"`
	Features []struct {
		Name          string          `json:"name"`
		Value         json.RawMessage `json:"value"`
		Missing       bool            `json:"missing"`
		MissingReason *string         `json:"missing_reason"`
		Inputs        []string        `json:"inputs"`
	} `json:"features"`
	Missingness struct {
		NMissing        int     `json:"n_missing"`
		MissingFraction float64 `json:"missing_fraction"`
	} `json:"missingness"`
	Seal seal `json:"seal"`
}

// Score is odys.model.score.v1.
type Score struct {
	ScoreID   string `json:"score_id"`
	DataState string `json:"data_state"`
	Stream    struct {
		StreamID  string `json:"stream_id"`
		Direction string `json:"direction"`
	} `json:"stream"`
	Artifact struct {
		HashVerified bool `json:"hash_verified"`
	} `json:"artifact"`
	FeatureRecord struct {
		ContentSHA256   string `json:"content_sha256"`
		FeatureRecordID string `json:"feature_record_id"`
	} `json:"feature_record"`
	// Binding (revision 2) states what the score may be evidence for.
	Binding      *ScoreBinding `json:"binding"`
	Status       string        `json:"status"`
	Score        *float64      `json:"score"`
	NotScoreable *struct {
		Reason string `json:"reason"`
		Detail string `json:"detail"`
	} `json:"not_scoreable"`
	Threshold struct {
		Defined bool     `json:"defined"`
		Value   *float64 `json:"value"`
	} `json:"threshold"`
	Verdict       *string `json:"verdict"`
	Contributions struct {
		Supported bool    `json:"supported"`
		Method    *string `json:"method"`
		Values    []struct {
			Feature      string  `json:"feature"`
			Contribution float64 `json:"contribution"`
		} `json:"values"`
	} `json:"contributions"`
	Runtime struct {
		DurationMs float64 `json:"duration_ms"`
		Platform   string  `json:"platform"`
		Python     string  `json:"python"`
	} `json:"runtime"`
	DataQuality struct {
		CadenceOK       bool    `json:"cadence_ok"`
		MissingFraction float64 `json:"missing_fraction"`
	} `json:"data_quality"`
	ProducedAt string `json:"produced_at"`
	Seal       seal   `json:"seal"`
	// ParityEvidence (optional, added 2026-11-24) is present exactly when the
	// stream scored under an evidence class other than historical
	// golden-vector parity (M5_SHADOW_COMPUTATIONAL_PARITY).
	ParityEvidence *ScoreParityEvidence `json:"parity_evidence"`
}

// ScoreParityEvidence names a non-golden evidence class and its limitations.
type ScoreParityEvidence struct {
	Class                  string   `json:"class"`
	HistoricalGoldenParity bool     `json:"historical_golden_parity"`
	Scope                  string   `json:"scope"`
	EvidenceSHA256SUMS     string   `json:"evidence_sha256sums_sha256"`
	ReferencePackageSHA256 string   `json:"reference_package_sha256"`
	Limitations            []string `json:"limitations"`
}

// m5Stream reports whether id is one of the two M5 streams. Their historical
// golden-vector parity is unverified, so their SCORED records count as
// attested only with parity_evidence.
func m5Stream(id string) bool { return id == "M5-D01" || id == "M5-D02" }

// ShadowComputationalParity is the one non-golden evidence class.
const ShadowComputationalParity = "M5_SHADOW_COMPUTATIONAL_PARITY"

// Trace is odys.investigation.trace.v1.
type Trace struct {
	TraceID    string `json:"trace_id"`
	IncidentID string `json:"incident_id"`
	DecisionID string `json:"decision_id"`
	DataState  string `json:"data_state"`
	Budget     struct {
		MaxRounds  int `json:"max_rounds"`
		MaxQueries int `json:"max_queries"`
	} `json:"budget"`
	Rounds []struct {
		Round   int `json:"round"`
		Queries []struct {
			QueryID              string   `json:"query_id"`
			EvidenceIDs          []string `json:"evidence_ids"`
			PurposeHypothesisIDs []string `json:"purpose_hypothesis_ids"`
		} `json:"queries"`
		HypothesisUpdates []struct {
			HypothesisID string   `json:"hypothesis_id"`
			Prior        float64  `json:"prior"`
			Posterior    float64  `json:"posterior"`
			EvidenceIDs  []string `json:"evidence_ids"`
		} `json:"hypothesis_updates"`
	} `json:"rounds"`
	Termination string `json:"termination"`
	StartedAt   string `json:"started_at"`
	EndedAt     string `json:"ended_at"`
	Seal        seal   `json:"seal"`
}

// Decision is odys.decision.v2.
type Decision struct {
	DecisionID string `json:"decision_id"`
	DataState  string `json:"data_state"`
	Mode       string `json:"mode"`
	Incident   struct {
		IncidentID         string   `json:"incident_id"`
		EpisodeRef         string   `json:"episode_ref"`
		OpenedAt           string   `json:"opened_at"`
		TriggerEvidenceIDs []string `json:"trigger_evidence_ids"`
	} `json:"incident"`
	Inputs struct {
		BrainViewSHA256      string   `json:"brainview_sha256"`
		FeatureRecordSHA256s []string `json:"feature_record_sha256s"`
		ScoreSHA256s         []string `json:"score_sha256s"`
		// RejectedScores (revision 2) are the score records the Brain was
		// offered and its admission gate refused.
		RejectedScores []ScoreRejection `json:"rejected_scores"`
	} `json:"inputs"`
	Evidence []struct {
		EvidenceID   string `json:"evidence_id"`
		Kind         string `json:"kind"`
		SourceSHA256 string `json:"source_sha256"`
		JSONPointer  string `json:"json_pointer"`
		Summary      string `json:"summary"`
	} `json:"evidence"`
	Hypotheses []struct {
		HypothesisID             string   `json:"hypothesis_id"`
		Mechanism                string   `json:"mechanism"`
		SuspectedComponent       string   `json:"suspected_component"`
		Prior                    float64  `json:"prior"`
		Posterior                float64  `json:"posterior"`
		Status                   string   `json:"status"`
		Statement                string   `json:"statement"`
		SupportingEvidenceIDs    []string `json:"supporting_evidence_ids"`
		ContradictingEvidenceIDs []string `json:"contradicting_evidence_ids"`
	} `json:"hypotheses"`
	Investigation struct {
		TraceID     string `json:"trace_id"`
		TraceSHA256 string `json:"trace_sha256"`
		Rounds      int    `json:"rounds"`
		Queries     int    `json:"queries"`
		Termination string `json:"termination"`
	} `json:"investigation"`
	CandidateActions []struct {
		ActionID               string   `json:"action_id"`
		Kind                   string   `json:"kind"`
		Target                 string   `json:"target"`
		Status                 string   `json:"status"`
		RejectionReason        *string  `json:"rejection_reason"`
		AddressesHypothesisIDs []string `json:"addresses_hypothesis_ids"`
		// IdempotencyKey (revision 2): absent (nil) or a sha256 (the schema
		// admits no null).
		IdempotencyKey *string `json:"idempotency_key"`
	} `json:"candidate_actions"`
	Outcome struct {
		Kind             string  `json:"kind"`
		SelectedActionID *string `json:"selected_action_id"`
		RefusalReason    *string `json:"refusal_reason"`
	} `json:"outcome"`
	Confidence struct {
		Value         float64 `json:"value"`
		EvidenceGrade string  `json:"evidence_grade"`
	} `json:"confidence"`
	Policy struct {
		Result  string   `json:"result"`
		Reasons []string `json:"reasons"`
	} `json:"policy"`
	Explanation struct {
		Summary string `json:"summary"`
		Claims  []struct {
			EvidenceIDs []string `json:"evidence_ids"`
		} `json:"claims"`
		// Bundle (revision 2) is the explanation bundle; nil when absent.
		Bundle *providers.ExplanationBundle `json:"bundle"`
	} `json:"explanation"`
	DecidedAt string `json:"decided_at"`
	// DataCutoff (revision 2) is the observation cutoff.
	DataCutoff *string `json:"data_cutoff"`
	// ExpiresAt (revision 2) is kept raw: absent (empty) and null differ.
	ExpiresAt json.RawMessage   `json:"expires_at"`
	Sequence  *DecisionSequence `json:"sequence"`
	Seal      seal              `json:"seal"`
}

// Subject is the service (or whole view) a feature or score describes.
type Subject struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Window is a contract time window.
type Window struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// ScoreBinding is odys.model.score.v1 binding (revision 2).
type ScoreBinding struct {
	BrainViewSHA256 string  `json:"brainview_sha256"`
	EpisodeRef      string  `json:"episode_ref"`
	Subject         Subject `json:"subject"`
	Window          Window  `json:"window"`
	ObservedThrough string  `json:"observed_through"`
}

// ScoreRejection is one inputs.rejected_scores entry (revision 2).
type ScoreRejection struct {
	ScoreSHA256 string `json:"score_sha256"`
	Reason      string `json:"reason"`
	Detail      string `json:"detail"`
}

// DecisionSequence is odys.decision.v2 sequence (revision 2).
type DecisionSequence struct {
	Index                  int     `json:"index"`
	PreviousDecisionSHA256 *string `json:"previous_decision_sha256"`
	Trigger                string  `json:"trigger"`
	Final                  bool    `json:"final"`
	FinalReason            *string `json:"final_reason"`
	Changes                struct {
		LeadingBefore    *string `json:"leading_before"`
		LeadingAfter     *string `json:"leading_after"`
		DiagnosisChanged bool    `json:"diagnosis_changed"`
		OutcomeBefore    *string `json:"outcome_before"`
		OutcomeAfter     string  `json:"outcome_after"`
		ActionBefore     *string `json:"action_before"`
		ActionAfter      *string `json:"action_after"`
		Reasons          []struct {
			Text        string   `json:"text"`
			EvidenceIDs []string `json:"evidence_ids"`
		} `json:"reasons"`
	} `json:"changes"`
}

// Sequence is odys.decision.sequence.v1 (revision 2).
type Sequence struct {
	SequenceID      string  `json:"sequence_id"`
	DataState       string  `json:"data_state"`
	Mode            string  `json:"mode"`
	EpisodeRef      string  `json:"episode_ref"`
	BrainViewSHA256 string  `json:"brainview_sha256"`
	IncidentID      *string `json:"incident_id"`
	Schedule        struct {
		Detection        string  `json:"detection"`
		ReassessEveryS   float64 `json:"reassess_every_s"`
		MaxReassessments int     `json:"max_reassessments"`
		HorizonS         float64 `json:"horizon_s"`
		ResolutionRule   string  `json:"resolution_rule"`
		PolicySHA256     string  `json:"policy_sha256"`
	} `json:"schedule"`
	Decisions   []SequenceEntry `json:"decisions"`
	FinalReason string          `json:"final_reason"`
	Brain       struct {
		Name         string `json:"name"`
		Version      string `json:"version"`
		SourceGitSHA string `json:"source_git_sha"`
	} `json:"brain"`
	Seal seal `json:"seal"`
}

// SequenceEntry is one decision a sequence indexes.
type SequenceEntry struct {
	Index               int     `json:"index"`
	DecisionID          string  `json:"decision_id"`
	DecisionSHA256      string  `json:"decision_sha256"`
	TraceSHA256         string  `json:"trace_sha256"`
	DataCutoff          string  `json:"data_cutoff"`
	Trigger             string  `json:"trigger"`
	Outcome             string  `json:"outcome"`
	LeadingHypothesisID *string `json:"leading_hypothesis_id"`
	SelectedActionKey   *string `json:"selected_action_key"`
}

// ---------------------------------------------------------------- cross-field rules
//
// A port of contracts/odys_contracts.py (features_rules, score_rules,
// trace_rules, decision_rules, decision_trace_problems); the seal check is
// done separately (seal.go). Messages match the Python wording.

func tsEpoch(s string) (time.Time, error) { return time.Parse(time.RFC3339Nano, s) }

// before reports a < b for two schema-valid timestamps.
func before(a, b string) bool {
	ta, err1 := tsEpoch(a)
	tb, err2 := tsEpoch(b)

	return err1 == nil && err2 == nil && ta.Before(tb)
}

func dupes(xs []string) []string {
	seen, d := map[string]bool{}, map[string]bool{}
	for _, x := range xs {
		if seen[x] {
			d[x] = true
		}
		seen[x] = true
	}
	out := make([]string, 0, len(d))
	for x := range d {
		out = append(out, x)
	}
	sort.Strings(out)

	return out
}

func missingFrom(ids []string, have map[string]bool) []string {
	var out []string
	for _, x := range ids {
		if !have[x] {
			out = append(out, x)
		}
	}
	sort.Strings(out)

	return dedupSorted(out)
}

func dedupSorted(xs []string) []string {
	out := xs[:0]
	for i, x := range xs {
		if i == 0 || x != xs[i-1] {
			out = append(out, x)
		}
	}

	return out
}

func set(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}

	return m
}

func featuresRules(r *Features) []string {
	var p []string
	fc := r.FeatureContract
	names := make([]string, len(r.Features))
	for i, f := range r.Features {
		names[i] = f.Name
	}
	if !equalStrings(names, fc.Names) {
		p = append(p, "features: names/order differ from feature_contract.names")
	}
	if fc.NFeatures != len(fc.Names) {
		p = append(p, "feature_contract: n_features != len(names)")
	}
	if h, err := stringsSHA256(fc.Names); err != nil || h != fc.NamesSHA256 {
		p = append(p, "feature_contract: names_sha256 is not sha256(canonical(names))")
	}
	nMissing := 0
	for _, f := range r.Features {
		isNull := len(f.Value) == 0 || string(f.Value) == "null"
		if f.Missing != isNull {
			p = append(p, fmt.Sprintf("features[%s]: missing must be true exactly when value is null", f.Name))
		}
		if f.Missing != (f.MissingReason != nil) {
			p = append(p, fmt.Sprintf("features[%s]: missing_reason must be set exactly when missing", f.Name))
		}
		if !f.Missing && len(f.Inputs) == 0 {
			p = append(p, fmt.Sprintf("features[%s]: a present value must cite its source inputs (JSON pointers)", f.Name))
		}
		if f.Missing {
			nMissing++
		}
	}
	if r.Missingness.NMissing != nMissing {
		p = append(p, "missingness: n_missing != count of missing features")
	}
	if len(r.Features) == 0 || math.Abs(r.Missingness.MissingFraction-float64(nMissing)/float64(len(r.Features))) > 1e-9 {
		p = append(p, "missingness: missing_fraction != n_missing / n_features")
	}
	if r.Source.CadenceOK != (r.Source.SampleIntervalS <= fc.RequiredIntervalS) {
		p = append(p, "source: cadence_ok must equal sample_interval_s <= feature_contract.required_interval_s")
	}
	if !before(r.Window.From, r.Window.To) {
		p = append(p, "window: to must be after from")
	}

	return p
}

func scoreRules(r *Score) []string {
	var p []string
	st, ns, thr := r.Status, r.NotScoreable, r.Threshold
	if st == "SCORED" {
		if r.Score == nil || ns != nil {
			p = append(p, "SCORED needs a numeric score and not_scoreable null")
		}
		if !r.Artifact.HashVerified {
			p = append(p, "SCORED needs artifact.hash_verified true")
		}
	} else {
		if r.Score != nil || ns == nil {
			p = append(p, "NOT_SCOREABLE needs score null and a not_scoreable reason")
		}
		if r.Verdict != nil {
			p = append(p, "NOT_SCOREABLE needs verdict null")
		}
	}
	if thr.Defined != (thr.Value != nil) {
		p = append(p, "threshold: value must be set exactly when defined")
	}
	verdict := ""
	if r.Verdict != nil {
		verdict = *r.Verdict
	}
	if st == "SCORED" && r.Score != nil {
		if !thr.Defined {
			if verdict != "NO_THRESHOLD" {
				p = append(p, "SCORED without a defined threshold needs verdict NO_THRESHOLD")
			}
		} else if thr.Value != nil {
			high := r.Stream.Direction == "HIGHER_IS_MORE_ANOMALOUS"
			anomalous := *r.Score < *thr.Value
			if high {
				anomalous = *r.Score > *thr.Value
			}
			want := "NOT_ANOMALOUS"
			if anomalous {
				want = "ANOMALOUS"
			}
			if verdict != want {
				p = append(p, "verdict does not follow from score, threshold and direction")
			}
		}
	}
	c := r.Contributions
	if c.Supported != (c.Method != nil) || (!c.Supported && len(c.Values) > 0) {
		p = append(p, "contributions: method and values are allowed only when supported")
	}
	if len(c.Values) > 0 && st != "SCORED" {
		p = append(p, "contributions: values need status SCORED")
	}
	feats := make([]string, len(c.Values))
	for i, v := range c.Values {
		feats[i] = v.Feature
	}
	if len(dupes(feats)) > 0 {
		p = append(p, "contributions: duplicate features")
	}
	if r.ParityEvidence != nil {
		if st != "SCORED" {
			p = append(p, "parity_evidence: only a SCORED record carries an evidence class")
		}
		if r.Stream.StreamID != "M5-D01" && r.Stream.StreamID != "M5-D02" {
			p = append(p, "parity_evidence: M5_SHADOW_COMPUTATIONAL_PARITY is defined only for M5-D01 and M5-D02")
		}
		if thr.Defined || verdict != "NO_THRESHOLD" {
			p = append(p, "parity_evidence: a score under this class has no threshold and verdict NO_THRESHOLD")
		}
	}

	return p
}

func traceRules(t *Trace) []string {
	var p []string
	for i, x := range t.Rounds {
		if x.Round != i+1 {
			p = append(p, "rounds: must be numbered 1..n in order")
			break
		}
	}
	if len(t.Rounds) > t.Budget.MaxRounds {
		p = append(p, fmt.Sprintf("rounds: %d exceeds budget.max_rounds %d", len(t.Rounds), t.Budget.MaxRounds))
	}
	var qids []string
	for _, x := range t.Rounds {
		for _, q := range x.Queries {
			qids = append(qids, q.QueryID)
		}
	}
	if len(qids) > t.Budget.MaxQueries {
		p = append(p, fmt.Sprintf("queries: %d exceeds budget.max_queries %d", len(qids), t.Budget.MaxQueries))
	}
	if d := dupes(qids); len(d) > 0 {
		p = append(p, fmt.Sprintf("queries: duplicate query_id %v", d))
	}
	if before(t.EndedAt, t.StartedAt) {
		p = append(p, "ended_at is before started_at")
	}
	if t.Termination == "BUDGET_EXHAUSTED" && len(t.Rounds) < t.Budget.MaxRounds && len(qids) < t.Budget.MaxQueries {
		p = append(p, "termination BUDGET_EXHAUSTED but neither the round nor the query budget is used up")
	}

	return p
}

func decisionRules(d *Decision) []string {
	var p []string
	var ev, hy, ac []string
	for _, e := range d.Evidence {
		ev = append(ev, e.EvidenceID)
	}
	for _, h := range d.Hypotheses {
		hy = append(hy, h.HypothesisID)
	}
	for _, a := range d.CandidateActions {
		ac = append(ac, a.ActionID)
	}
	for _, w := range []struct {
		what string
		ids  []string
	}{{"evidence_id", ev}, {"hypothesis_id", hy}, {"action_id", ac}} {
		if x := dupes(w.ids); len(x) > 0 {
			p = append(p, fmt.Sprintf("duplicate %s %v", w.what, x))
		}
	}
	evs, hys := set(ev), set(hy)
	need := func(ids []string, where string) {
		if m := missingFrom(append([]string(nil), ids...), evs); len(m) > 0 {
			p = append(p, fmt.Sprintf("%s cites unknown evidence %v", where, m))
		}
	}
	need(d.Incident.TriggerEvidenceIDs, "incident.trigger_evidence_ids")
	leading := 0
	for _, h := range d.Hypotheses {
		need(append(append([]string(nil), h.SupportingEvidenceIDs...), h.ContradictingEvidenceIDs...), "hypothesis "+h.HypothesisID)
		sup := set(h.SupportingEvidenceIDs)
		for _, c := range h.ContradictingEvidenceIDs {
			if sup[c] {
				p = append(p, fmt.Sprintf("hypothesis %s: one evidence item is both supporting and contradicting", h.HypothesisID))
				break
			}
		}
		if h.Status == "LEADING" {
			leading++
		}
	}
	if leading > 1 {
		p = append(p, "at most one hypothesis may be LEADING")
	}
	for _, c := range d.Explanation.Claims {
		need(c.EvidenceIDs, "explanation claim")
	}
	var selected []string
	for _, a := range d.CandidateActions {
		if a.Status == "SELECTED" {
			selected = append(selected, a.ActionID)
		}
		if len(missingFrom(append([]string(nil), a.AddressesHypothesisIDs...), hys)) > 0 {
			p = append(p, fmt.Sprintf("action %s addresses unknown hypotheses", a.ActionID))
		}
		hasReason := a.RejectionReason != nil && *a.RejectionReason != ""
		if (a.Status == "REJECTED") != hasReason {
			p = append(p, fmt.Sprintf("action %s: rejection_reason is required exactly when REJECTED", a.ActionID))
		}
	}
	o := d.Outcome
	if o.Kind == "RECOMMEND" {
		if len(selected) != 1 || o.SelectedActionID == nil || *o.SelectedActionID != selected[0] {
			p = append(p, "RECOMMEND needs exactly one SELECTED action, named by outcome.selected_action_id")
		}
		if o.RefusalReason != nil {
			p = append(p, "RECOMMEND needs refusal_reason null")
		}
		if d.Policy.Result != "ALLOWED" {
			p = append(p, "RECOMMEND needs policy.result ALLOWED (a policy refusal is outcome REFUSE)")
		}
	} else {
		if len(selected) > 0 || o.SelectedActionID != nil {
			p = append(p, o.Kind+" allows no SELECTED action")
		}
		if (o.Kind == "REFUSE" || o.Kind == "INSUFFICIENT_EVIDENCE") && (o.RefusalReason == nil || *o.RefusalReason == "") {
			p = append(p, o.Kind+" needs a refusal_reason")
		}
	}
	if d.Policy.Result == "REFUSED" && len(d.Policy.Reasons) == 0 {
		p = append(p, "policy REFUSED needs reasons")
	}
	if d.Confidence.EvidenceGrade == "INSUFFICIENT" && o.Kind == "RECOMMEND" {
		p = append(p, "RECOMMEND is not allowed with evidence_grade INSUFFICIENT")
	}
	if before(d.DecidedAt, d.Incident.OpenedAt) {
		p = append(p, "decided_at is before incident.opened_at")
	}

	return p
}

// decisionTraceProblems cross-checks a decision and the trace it names.
func decisionTraceProblems(d *Decision, t *Trace) []string {
	var p []string
	inv := d.Investigation
	if t.TraceID != inv.TraceID || t.DecisionID != d.DecisionID {
		p = append(p, "trace and decision do not name each other")
	}
	if t.IncidentID != d.Incident.IncidentID {
		p = append(p, "trace incident_id differs from the decision incident")
	}
	if inv.TraceSHA256 != t.Seal.ContentSHA256 {
		p = append(p, "decision.investigation.trace_sha256 is not the trace seal")
	}
	nq := 0
	for _, x := range t.Rounds {
		nq += len(x.Queries)
	}
	if inv.Rounds != len(t.Rounds) || inv.Queries != nq {
		p = append(p, "decision round/query counts differ from the trace")
	}
	if inv.Termination != t.Termination {
		p = append(p, "decision termination differs from the trace")
	}
	if before(d.DecidedAt, t.EndedAt) {
		p = append(p, "the investigation ended after the decision")
	}
	evs := map[string]bool{}
	for _, e := range d.Evidence {
		evs[e.EvidenceID] = true
	}
	hys := map[string]float64{}
	for _, h := range d.Hypotheses {
		hys[h.HypothesisID] = h.Posterior
	}
	last := map[string]float64{}
	for _, x := range t.Rounds {
		for _, q := range x.Queries {
			if len(missingFrom(append([]string(nil), q.EvidenceIDs...), evs)) > 0 {
				p = append(p, fmt.Sprintf("query %s produced evidence absent from the decision", q.QueryID))
			}
			for _, h := range q.PurposeHypothesisIDs {
				if _, ok := hys[h]; !ok {
					p = append(p, fmt.Sprintf("query %s targets unknown hypotheses", q.QueryID))
					break
				}
			}
		}
		for _, u := range x.HypothesisUpdates {
			if _, ok := hys[u.HypothesisID]; !ok {
				p = append(p, "update names unknown hypothesis "+u.HypothesisID)
				continue
			}
			if prev, ok := last[u.HypothesisID]; ok && math.Abs(u.Prior-prev) > 1e-9 {
				p = append(p, fmt.Sprintf("update prior for %s is not the previous posterior", u.HypothesisID))
			}
			last[u.HypothesisID] = u.Posterior
			if len(missingFrom(append([]string(nil), u.EvidenceIDs...), evs)) > 0 {
				p = append(p, fmt.Sprintf("update for %s cites evidence absent from the decision", u.HypothesisID))
			}
		}
	}
	ids := make([]string, 0, len(last))
	for h := range last {
		ids = append(ids, h)
	}
	sort.Strings(ids)
	for _, h := range ids {
		if math.Abs(hys[h]-last[h]) > 1e-9 {
			p = append(p, fmt.Sprintf("hypothesis %s posterior differs from its last trace update", h))
		}
	}

	return p
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}

	return true
}

// stringsSHA256 is sha256(canonical(names)) for a list of strings.
func stringsSHA256(names []string) (string, error) {
	raw, err := json.Marshal(map[string][]string{"v": names})
	if err != nil {
		return "", err
	}
	c, err := Canonical(raw)
	if err != nil {
		return "", err
	}
	// canonical of {"v":[...]} is {"v":<canonical list>}: strip the wrapper
	return sha256Hex(c[len(`{"v":`) : len(c)-1]), nil
}
