package odysrec

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Contract revision 2 (contracts/README.md "Revision 2"): score binding,
// the score admission gate, decision sequences. A port of
// contracts/odys_contracts.py features_rules / score_rules (the binding
// rules), _decision_rev2_rules, sequence_rules, sequence_problems,
// score_admission and select_scores. Messages, reasons and details match
// the Python wording; parity is tested against Python-generated records
// (testdata/gen_incident_records.py).

// epochF is odys_contracts.ts_epoch: float epoch seconds of a schema ts,
// computed exactly as Python does (integer seconds as a double, plus
// float('0.'+frac)), so every comparison, tolerance included, decides as
// Python decides, even at nanosecond precision.
func epochF(s string) (float64, error) {
	base, frac, _ := strings.Cut(strings.TrimSuffix(s, "Z"), ".")
	t, err := time.Parse("2006-01-02T15:04:05", base)
	if err != nil {
		return 0, err
	}
	v := float64(t.Unix())
	if frac != "" {
		f, err := strconv.ParseFloat("0."+frac, 64)
		if err != nil {
			return 0, err
		}
		v += f
	}

	return v, nil
}

// ep is epochF for schema-valid timestamps (the schema pattern guarantees
// the form; an unparseable value reads as 0 and fails the rules closed).
func ep(s string) float64 {
	v, _ := epochF(s)
	return v
}

const tol = 1e-6

// scoreBindingRules are score_rules' revision-2 binding checks.
func scoreBindingRules(r *Score) []string {
	b := r.Binding
	if b == nil {
		return nil
	}
	var p []string
	if ep(b.Window.To) <= ep(b.Window.From) {
		p = append(p, "binding.window: to must be after from")
	}
	if ep(b.ObservedThrough) > ep(b.Window.To)+tol {
		p = append(p, "binding.observed_through is after binding.window.to")
	}

	return p
}

// featuresRev2Rules is features_rules' observed_through check.
func featuresRev2Rules(r *Features) []string {
	if ot := r.Source.ObservedThrough; ot != nil && ep(*ot) > ep(r.Window.To)+tol {
		return []string{"source.observed_through is after window.to (a feature read a sample from after its window)"}
	}

	return nil
}

// ActionKey is odys_contracts.action_key: the idempotency identity of one
// action of one incident, sha256(canonical {incident_id, kind, target}).
func ActionKey(incidentID, kind, target string) string {
	raw, err := json.Marshal(map[string]string{"incident_id": incidentID, "kind": kind, "target": target})
	if err != nil {
		return ""
	}
	c, err := Canonical(raw)
	if err != nil {
		return ""
	}

	return sha256Hex(c)
}

func strp(p *string) string {
	if p == nil {
		return "\x00nil"
	}

	return *p
}

func eqp(a, b *string) bool { return strp(a) == strp(b) }

// decisionRev2Rules is _decision_rev2_rules; selected are the SELECTED
// actions' indexes in d.CandidateActions.
func decisionRev2Rules(d *Decision) []string {
	var p []string
	inc := d.Incident.IncidentID
	var sel []int
	for i, a := range d.CandidateActions {
		if a.Status == "SELECTED" {
			sel = append(sel, i)
		}
		if a.IdempotencyKey != nil && *a.IdempotencyKey != ActionKey(inc, a.Kind, a.Target) {
			p = append(p, fmt.Sprintf("action %s: idempotency_key is not action_key(incident_id, kind, target)", a.ActionID))
		}
	}
	cut := d.DataCutoff
	if cut != nil && ep(d.Incident.OpenedAt) > ep(*cut)+tol {
		p = append(p, "incident.opened_at is after data_cutoff")
	}
	if len(d.ExpiresAt) > 0 {
		isNull := string(d.ExpiresAt) == "null"
		if isNull != (d.Outcome.Kind != "RECOMMEND") {
			p = append(p, "expires_at must be set exactly when the outcome is RECOMMEND")
		}
		if !isNull {
			var exp string
			if err := json.Unmarshal(d.ExpiresAt, &exp); err != nil || ep(exp) <= ep(d.DecidedAt) {
				p = append(p, "expires_at must be after decided_at")
			}
		}
	}
	if q := d.Sequence; q != nil {
		if cut == nil {
			p = append(p, "sequence needs data_cutoff")
		}
		if (q.Index == 0) != (q.PreviousDecisionSHA256 == nil) {
			p = append(p, "sequence: previous_decision_sha256 must be null exactly at index 0")
		}
		if (q.Index == 0) != (q.Trigger == "DETECTION") {
			p = append(p, "sequence: trigger DETECTION exactly at index 0")
		}
		if q.Final != (q.FinalReason != nil) {
			p = append(p, "sequence: final_reason must be set exactly when final")
		}
		ch := q.Changes
		if ch.OutcomeAfter != d.Outcome.Kind {
			p = append(p, "sequence.changes.outcome_after is not outcome.kind")
		}
		var leading *string
		for _, h := range d.Hypotheses {
			if h.Status == "LEADING" {
				leading = ptr(h.HypothesisID)
				break
			}
		}
		if !eqp(ch.LeadingAfter, leading) {
			p = append(p, "sequence.changes.leading_after is not the LEADING hypothesis")
		}
		if ch.DiagnosisChanged != (q.Index > 0 && !eqp(ch.LeadingBefore, ch.LeadingAfter)) {
			p = append(p, "sequence.changes.diagnosis_changed must equal (index > 0 and leading_before != leading_after)")
		}
		var selKey *string
		if len(sel) > 0 {
			selKey = d.CandidateActions[sel[0]].IdempotencyKey
		}
		if !eqp(ch.ActionAfter, selKey) {
			p = append(p, "sequence.changes.action_after is not the SELECTED action idempotency_key")
		}
		if q.Index == 0 && (ch.LeadingBefore != nil || ch.OutcomeBefore != nil || ch.ActionBefore != nil) {
			p = append(p, "sequence: index 0 has no \"before\" state")
		}
		changed := ch.DiagnosisChanged || strp(ch.OutcomeBefore) != ch.OutcomeAfter || !eqp(ch.ActionBefore, ch.ActionAfter)
		if q.Index > 0 && changed && len(ch.Reasons) == 0 {
			p = append(p, "sequence: a changed diagnosis, outcome or action needs at least one reason")
		}
		evs := map[string]bool{}
		for _, e := range d.Evidence {
			evs[e.EvidenceID] = true
		}
		for _, x := range ch.Reasons {
			if len(missingFrom(append([]string(nil), x.EvidenceIDs...), evs)) > 0 {
				p = append(p, "sequence.changes.reasons cite unknown evidence")
			}
		}
	}
	used := set(d.Inputs.ScoreSHA256s)
	for _, x := range d.Inputs.RejectedScores {
		if used[x.ScoreSHA256] {
			p = append(p, "inputs: a score is both used and rejected")
		}
	}

	return p
}

// sequenceRules is sequence_rules.
func sequenceRules(s *Sequence) []string {
	var p []string
	ds := s.Decisions
	for i, x := range ds {
		if x.Index != i {
			p = append(p, "decisions: must be indexed 0..n-1 in order")
			break
		}
	}
	cuts := make([]float64, len(ds))
	for i, x := range ds {
		cuts[i] = ep(x.DataCutoff)
	}
	for i := 1; i < len(cuts); i++ {
		if cuts[i] <= cuts[i-1] {
			p = append(p, "decisions: data_cutoff must strictly increase")
			break
		}
	}
	if len(ds) > 0 {
		bad := ds[0].Trigger != "DETECTION"
		for _, x := range ds[1:] {
			bad = bad || x.Trigger != "SCHEDULED_REASSESSMENT"
		}
		if bad {
			p = append(p, "decisions: the first is DETECTION, every later one SCHEDULED_REASSESSMENT")
		}
	}
	if len(ds) > 1+s.Schedule.MaxReassessments {
		p = append(p, "decisions: more reassessments than schedule.max_reassessments")
	}
	if len(ds) > 0 && cuts[len(cuts)-1]-cuts[0] > s.Schedule.HorizonS+tol {
		p = append(p, "decisions: a reassessment cutoff lies beyond schedule.horizon_s after detection")
	}
	if (s.IncidentID == nil) != (s.FinalReason == "NO_INCIDENT") {
		p = append(p, "incident_id is null exactly when final_reason is NO_INCIDENT")
	}
	if s.IncidentID == nil && len(ds) > 0 {
		p = append(p, "a sequence without an incident lists no decisions")
	}
	if s.IncidentID != nil && len(ds) == 0 {
		p = append(p, "a sequence with an incident lists its detection decision")
	}

	return p
}

// verifiedDecision is one decision given to sequenceProblems: nil d means
// the record is not a valid sealed odys.decision.v2 record.
type verifiedDecision struct {
	d   *Decision
	sha string
}

// sequenceProblems is sequence_problems: cross-checks between a sequence
// and its decisions (in index order).
func sequenceProblems(s *Sequence, decisions []verifiedDecision) []string {
	if len(decisions) != len(s.Decisions) {
		return []string{fmt.Sprintf("sequence lists %d decisions, %d given", len(s.Decisions), len(decisions))}
	}
	var p []string
	var prev *verifiedDecision
	for k, x := range s.Decisions {
		i := x.Index
		v := decisions[k]
		if v.d == nil {
			p = append(p, fmt.Sprintf("decision %d is not a valid sealed record", i))
			continue
		}
		d := v.d
		q := d.Sequence
		if q == nil || q.Index != i {
			p = append(p, fmt.Sprintf("decision %d does not carry sequence.index %d", i, i))
			continue
		}
		if v.sha != x.DecisionSHA256 || d.DecisionID != x.DecisionID {
			p = append(p, fmt.Sprintf("decision %d: seal or id differs from the sequence entry", i))
		}
		if d.Investigation.TraceSHA256 != x.TraceSHA256 {
			p = append(p, fmt.Sprintf("decision %d: trace_sha256 differs from the sequence entry", i))
		}
		if d.DataCutoff == nil || *d.DataCutoff != x.DataCutoff || q.Trigger != x.Trigger || d.Outcome.Kind != x.Outcome {
			p = append(p, fmt.Sprintf("decision %d: cutoff, trigger or outcome differs from the sequence entry", i))
		}
		if !eqp(q.Changes.LeadingAfter, x.LeadingHypothesisID) || !eqp(q.Changes.ActionAfter, x.SelectedActionKey) {
			p = append(p, fmt.Sprintf("decision %d: leading hypothesis or selected action differs from the sequence entry", i))
		}
		if s.IncidentID == nil || d.Incident.IncidentID != *s.IncidentID || d.Inputs.BrainViewSHA256 != s.BrainViewSHA256 {
			p = append(p, fmt.Sprintf("decision %d: incident or view differs from the sequence", i))
		}
		if d.Incident.EpisodeRef != s.EpisodeRef || d.DataState != s.DataState || d.Mode != s.Mode {
			p = append(p, fmt.Sprintf("decision %d: episode, data_state or mode differs from the sequence", i))
		}
		var want *string
		if prev != nil {
			want = ptr(prev.sha)
		}
		if !eqp(q.PreviousDecisionSHA256, want) {
			p = append(p, fmt.Sprintf("decision %d: previous_decision_sha256 does not name decision %d", i, i-1))
		}
		if prev != nil {
			pc, c := prev.d.Sequence.Changes, q.Changes
			if !eqp(c.LeadingBefore, pc.LeadingAfter) || strp(c.OutcomeBefore) != pc.OutcomeAfter || !eqp(c.ActionBefore, pc.ActionAfter) {
				p = append(p, fmt.Sprintf("decision %d: \"before\" state is not decision %d's \"after\" state", i, i-1))
			}
		}
		last := k == len(decisions)-1
		if q.Final != last || (q.Final && strp(q.FinalReason) != s.FinalReason) {
			p = append(p, fmt.Sprintf("decision %d: only the last decision is final, with the sequence final_reason", i))
		}
		prev = &decisions[k]
	}

	return p
}

// ---------------------------------------------------------------- full record check

// Problems is odys_contracts.problems for raw bytes: every problem with
// one record, schema first, then the cross-field rules and the seal (only
// when the shape is valid). Schema problems are this reader's wording
// (location and keyword); rule and seal problems are Python's.
func Problems(raw []byte) []string {
	var h head
	if err := json.Unmarshal(raw, &h); err != nil {
		return []string{"not a JSON object"}
	}
	known := false
	for _, c := range Contracts {
		known = known || c == h.Schema
	}
	if !known {
		return []string{fmt.Sprintf("schema: %q is not one of %v", h.Schema, Contracts)}
	}
	sp, err := SchemaProblems(h.Schema, raw)
	if err != nil {
		return []string{err.Error()}
	}
	if len(sp) > 0 {
		return sp
	}
	p, _, err := rulesOf(h.Schema, raw)
	if err != nil {
		return []string{"typed decode: " + err.Error()}
	}

	return append(p, sealProblems(raw)...)
}

// rulesOf decodes a schema-valid record and returns its cross-field rule
// problems (without the seal) and the typed record.
func rulesOf(contract string, raw []byte) ([]string, any, error) {
	switch contract {
	case ContractFeatures:
		r := &Features{}
		if err := json.Unmarshal(raw, r); err != nil {
			return nil, nil, err
		}
		return append(featuresRules(r), featuresRev2Rules(r)...), r, nil
	case ContractScore:
		r := &Score{}
		if err := json.Unmarshal(raw, r); err != nil {
			return nil, nil, err
		}
		return append(scoreRules(r), scoreBindingRules(r)...), r, nil
	case ContractTrace:
		r := &Trace{}
		if err := json.Unmarshal(raw, r); err != nil {
			return nil, nil, err
		}
		return traceRules(r), r, nil
	case ContractDecision:
		r := &Decision{}
		if err := json.Unmarshal(raw, r); err != nil {
			return nil, nil, err
		}
		return append(append(decisionRules(r), decisionRev2Rules(r)...), bundleRules(r)...), r, nil
	case ContractSequence:
		r := &Sequence{}
		if err := json.Unmarshal(raw, r); err != nil {
			return nil, nil, err
		}
		return sequenceRules(r), r, nil
	}

	return nil, nil, fmt.Errorf("unknown contract %q", contract)
}

const sealProblem = "seal: content_sha256 does not match the record (edited after sealing, or never sealed)"

// sealProblems is _seal_problems.
func sealProblems(raw []byte) []string {
	var h struct {
		Seal *seal `json:"seal"`
	}
	_ = json.Unmarshal(raw, &h)
	c, err := ContentSHA256(raw)
	if err != nil || h.Seal == nil || c != h.Seal.ContentSHA256 {
		return []string{sealProblem}
	}

	return nil
}

// ---------------------------------------------------------------- score admission

// Score admission reasons (odys_contracts.SCORE_REJECTIONS).
const (
	AdmitSchemaOrRules  = "SCHEMA_OR_RULES_INVALID"
	AdmitSealInvalid    = "SEAL_INVALID"
	AdmitUnbound        = "UNBOUND"
	AdmitViewMismatch   = "VIEW_MISMATCH"
	AdmitEpisodeMisatch = "EPISODE_MISMATCH"
	AdmitSubjectMisatch = "SUBJECT_MISMATCH"
	AdmitWindowOutside  = "WINDOW_OUTSIDE_VIEW"
	AdmitFutureData     = "FUTURE_DATA"
	AdmitStale          = "STALE"
	AdmitDataState      = "DATA_STATE_INCOMPATIBLE"
	AdmitArtifact       = "ARTIFACT_UNVERIFIED"
	// AdmitExperimental: a valid score of an experimental evidence class
	// (odys_contracts.EXPERIMENTAL_EVIDENCE_CLASSES): observation only.
	AdmitExperimental = "EXPERIMENTAL_SHADOW_NOT_DECISION_EVIDENCE"
)

// ExperimentalEvidenceClasses are the parity_evidence classes whose scores
// are recorded and shown but never admitted as decision evidence. Listed by
// name, as in Python: a future class is not refused by default.
var ExperimentalEvidenceClasses = map[string]bool{ShadowComputationalParity: true}

// ScoreRejections lists the admission reasons in contract order.
var ScoreRejections = []string{AdmitSchemaOrRules, AdmitSealInvalid, AdmitUnbound, AdmitViewMismatch, AdmitEpisodeMisatch,
	AdmitSubjectMisatch, AdmitWindowOutside, AdmitFutureData, AdmitStale, AdmitDataState, AdmitArtifact, AdmitExperimental}

// AdmissionInputs are a decision's admission parameters. Subject,
// ViewWindow and MaxAgeS are optional (nil: not checked), as in Python.
type AdmissionInputs struct {
	BrainViewSHA256 string
	EpisodeRef      string
	DataState       string
	Cutoff          string
	Subject         *Subject
	ViewWindow      *[2]string // start, end
	MaxAgeS         *float64
	// SkipFuture is select_scores(list_future=False): correctly bound
	// records that are merely not yet due are not listed as refusals.
	SkipFuture bool
}

// errNoCutoff stops the gate where it would need a cutoff that a
// revision-1 decision does not have.
var errNoCutoff = errors.New("no cutoff")

// ScoreAdmission is score_admission for raw bytes: ("", "") when the score
// may be evidence for a decision with these inputs, else (reason, detail).
func ScoreAdmission(raw []byte, in AdmissionInputs) (string, string) {
	r, d, _ := scoreAdmission(raw, in)
	return r, d
}

func scoreAdmission(raw []byte, in AdmissionInputs) (string, string, error) {
	var h head
	if err := json.Unmarshal(raw, &h); err != nil || h.Schema != ContractScore {
		return AdmitSchemaOrRules, "not an odys.model.score.v1 record", nil
	}
	sp, err := SchemaProblems(ContractScore, raw)
	if err != nil || len(sp) > 0 {
		first := "schema invalid"
		if len(sp) > 0 {
			first = sp[0]
		}
		return AdmitSchemaOrRules, first, nil
	}
	if len(sealProblems(raw)) > 0 {
		return AdmitSealInvalid, "seal does not match the record content", nil
	}
	rp, typed, err := rulesOf(ContractScore, raw)
	if err != nil {
		return AdmitSchemaOrRules, "typed decode: " + err.Error(), nil
	}
	if len(rp) > 0 {
		return AdmitSchemaOrRules, rp[0], nil
	}

	return admitTyped(typed.(*Score), in)
}

// admitTyped runs the gate's binding checks on a verified score record
// (schema, seal and rules already hold). Without a cutoff it stops with
// errNoCutoff where the cutoff is first needed.
func admitTyped(rec *Score, in AdmissionInputs) (string, string, error) {
	b := rec.Binding
	if b == nil {
		return AdmitUnbound, "score record has no binding (revision 2)", nil
	}
	if b.BrainViewSHA256 != in.BrainViewSHA256 {
		return AdmitViewMismatch, fmt.Sprintf("bound to view %s, decision view %s", short12(b.BrainViewSHA256), short12(in.BrainViewSHA256)), nil
	}
	if b.EpisodeRef != in.EpisodeRef {
		return AdmitEpisodeMisatch, "bound to episode " + b.EpisodeRef, nil
	}
	if in.Subject != nil && b.Subject != *in.Subject {
		return AdmitSubjectMisatch, fmt.Sprintf("describes %s %s, not %s %s", b.Subject.Kind, b.Subject.ID, in.Subject.Kind, in.Subject.ID), nil
	}
	wf, wt, ot := ep(b.Window.From), ep(b.Window.To), ep(b.ObservedThrough)
	if in.ViewWindow != nil && (wf < ep(in.ViewWindow[0])-tol || wt > ep(in.ViewWindow[1])+tol) {
		return AdmitWindowOutside, "score window is not inside the view window", nil
	}
	if in.Cutoff == "" {
		return "", "", errNoCutoff
	}
	c := ep(in.Cutoff)
	if wt > c+tol || ot > c+tol {
		return AdmitFutureData, fmt.Sprintf("score window ends %s / observed through %s, after cutoff %s", b.Window.To, b.ObservedThrough, in.Cutoff), nil
	}
	if in.MaxAgeS != nil && c-wt > *in.MaxAgeS+tol {
		return AdmitStale, fmt.Sprintf("score window ended %.1f s before the cutoff (max %.1f s)", c-wt, *in.MaxAgeS), nil
	}
	if rec.DataState != in.DataState {
		return AdmitDataState, fmt.Sprintf("score data_state %s, decision data_state %s", rec.DataState, in.DataState), nil
	}
	if rec.Status == "SCORED" && !rec.Artifact.HashVerified {
		return AdmitArtifact, "SCORED with an unverified model artifact", nil
	}
	if pe := rec.ParityEvidence; pe != nil && ExperimentalEvidenceClasses[pe.Class] {
		return AdmitExperimental, fmt.Sprintf("score under an experimental evidence class (%s): recorded for observation only, never evidence for a decision", pe.Class), nil
	}

	return "", "", nil
}

func short12(s string) string {
	if len(s) > 12 {
		return s[:12]
	}

	return s
}

// SelectionKey is select_scores' key: (stream, subject kind, subject id).
type SelectionKey struct{ Stream, Kind, ID string }

// Rejected is one select_scores rejection.
type Rejected struct {
	ScoreSHA256 string `json:"score_sha256"`
	Reason      string `json:"reason"`
	Detail      string `json:"detail"`
}

var hex64Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

// SelectScores is select_scores for raw records: the admitted record
// (index into records) whose window ends last at or before the cutoff,
// per stream and subject, and every refusal in input order (deduplicated).
func SelectScores(records [][]byte, in AdmissionInputs) (map[SelectionKey]int, []Rejected) {
	latest := map[SelectionKey]int{}
	ends := map[SelectionKey]float64{}
	var rejected []Rejected
	seen := map[string]bool{}
	in.Subject = nil
	for i, raw := range records {
		reason, detail := ScoreAdmission(raw, in)
		if reason != "" {
			if reason == "FUTURE_DATA" && in.SkipFuture {
				continue
			}
			key := rejectionKey(raw)
			if !seen[key] {
				seen[key] = true
				rejected = append(rejected, Rejected{ScoreSHA256: key, Reason: reason, Detail: detail})
			}
			continue
		}
		var s Score
		_ = json.Unmarshal(raw, &s)
		k := SelectionKey{s.Stream.StreamID, s.Binding.Subject.Kind, s.Binding.Subject.ID}
		if _, ok := latest[k]; !ok || ep(s.Binding.Window.To) > ends[k] {
			latest[k], ends[k] = i, ep(s.Binding.Window.To)
		}
	}

	return latest, rejected
}

// rejectionKey is the score_sha256 select_scores reports: the record's own
// content hash (canonical JSON without its seal), so a tampered copy never
// collides with the genuine record whose seal it claims; a non-object is
// hashed whole.
func rejectionKey(raw []byte) string {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil {
		if c, err := ContentSHA256(raw); err == nil {
			return c
		}
	}
	if c, err := Canonical(raw); err == nil {
		return sha256Hex(c)
	}

	return sha256Hex(raw)
}

// SequenceProblemsRaw is sequence_problems for raw records: each decision
// is first checked as Python's problems() checks it.
func SequenceProblemsRaw(seqRaw []byte, decisions [][]byte) ([]string, error) {
	var s Sequence
	if err := json.Unmarshal(seqRaw, &s); err != nil {
		return nil, err
	}
	vds := make([]verifiedDecision, len(decisions))
	for i, raw := range decisions {
		if len(Problems(raw)) > 0 {
			continue
		}
		d := &Decision{}
		if err := json.Unmarshal(raw, d); err != nil {
			continue
		}
		vds[i] = verifiedDecision{d: d, sha: d.Seal.ContentSHA256}
	}

	return sequenceProblems(&s, vds), nil
}
