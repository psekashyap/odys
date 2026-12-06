package odysrec

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// Revision-2 views of a verified set: the score admission gate per
// decision, decision sequences, the per-subject stream view, the replayed
// world and governance.

// Admission gate results that are not refusal reasons.
const (
	GateAdmitted      = "ADMITTED"
	GateCutoffUnknown = "CUTOFF_UNKNOWN"
	GateNotLoaded     = "NOT_LOADED"
)

// Agreement between the gate and the Brain's own record.
const (
	AgreeYes        = "AGREES"
	AgreeNo         = "DISAGREES"
	AgreeBrainParam = "BRAIN_PARAMETER"
	AgreeNotRecomp  = "NOT_RECOMPUTED"
	AgreeNotConsid  = "NOT_CONSIDERED"
	AgreePreGate    = "PRE_GATE"
)

// Sequence binding states.
const (
	SeqBound      = "BOUND"
	SeqInvalid    = "INVALID"
	SeqIncomplete = "INCOMPLETE"
)

// MaxAdmissionEntries bounds the entries listed for one decision (the
// Brain's used and rejected scores come first).
const MaxAdmissionEntries = 400

func deref(p *string) string {
	if p == nil {
		return ""
	}

	return *p
}

func subjectKind(s *Subject) string {
	if s == nil {
		return ""
	}

	return s.Kind
}

func subjectID(s *Subject) string {
	if s == nil {
		return ""
	}

	return s.ID
}

func changesOf(q *DecisionSequence) *providers.DecisionChanges {
	c := q.Changes
	out := &providers.DecisionChanges{LeadingBefore: deref(c.LeadingBefore), LeadingAfter: deref(c.LeadingAfter), DiagnosisChanged: c.DiagnosisChanged,
		OutcomeBefore: deref(c.OutcomeBefore), OutcomeAfter: c.OutcomeAfter, ActionBefore: deref(c.ActionBefore), ActionAfter: deref(c.ActionAfter),
		Reasons: []providers.ChangeReason{}}
	for _, r := range c.Reasons {
		ids := append([]string{}, r.EvidenceIDs...)
		out.Reasons = append(out.Reasons, providers.ChangeReason{Text: r.Text, EvidenceIDs: ids})
	}

	return out
}

func expiresOf(d *Decision) string {
	var s string
	if len(d.ExpiresAt) > 0 && json.Unmarshal(d.ExpiresAt, &s) == nil {
		return s
	}

	return ""
}

func revision2Of(d *Decision) providers.DecisionRevision2 {
	r := providers.DecisionRevision2{DataCutoff: deref(d.DataCutoff), ExpiresAt: expiresOf(d)}
	r.Present = d.DataCutoff != nil || len(d.ExpiresAt) > 0 || d.Sequence != nil || len(d.Inputs.RejectedScores) > 0
	for _, a := range d.CandidateActions {
		r.Present = r.Present || a.IdempotencyKey != nil
	}
	if q := d.Sequence; q != nil {
		r.Index, r.Trigger, r.Final, r.FinalReason, r.Changes = ptr(q.Index), q.Trigger, q.Final, deref(q.FinalReason), changesOf(q)
	}

	return r
}

// admission re-runs the contract score admission gate for one decision
// over the scores the Brain used, the scores it rejected, and every other
// loaded score that describes the same view.
func (s *Set) admission(r *record) providers.ScoreAdmissionView {
	d := r.decision
	out := providers.ScoreAdmissionView{Status: GateCutoffUnknown, DataState: d.DataState, Entries: []providers.AdmissionEntry{}}
	// the Brain's parameters: view_window and list_future=False, no
	// subject, no max_age_s
	in := AdmissionInputs{BrainViewSHA256: d.Inputs.BrainViewSHA256, EpisodeRef: d.Incident.EpisodeRef, DataState: d.DataState, SkipFuture: true}
	if d.DataCutoff != nil {
		out.Status, out.Cutoff, in.Cutoff = "EVALUATED", *d.DataCutoff, *d.DataCutoff
	}
	if v := s.views[d.Inputs.BrainViewSHA256]; v != nil {
		in.ViewWindow = &[2]string{v.ref.Window.Start, v.ref.Window.End}
	}
	used := set(d.Inputs.ScoreSHA256s)
	rejected := map[string]ScoreRejection{}
	var order []string
	seen := map[string]bool{}
	add := func(sha string) {
		if !seen[sha] {
			seen[sha] = true
			order = append(order, sha)
		}
	}
	for _, h := range d.Inputs.ScoreSHA256s {
		add(h)
	}
	for _, x := range d.Inputs.RejectedScores {
		rejected[x.ScoreSHA256] = x
		add(x.ScoreSHA256)
	}
	var others []string
	for _, x := range s.records {
		if x.contract != ContractScore || seen[x.sha] {
			continue
		}
		about := false
		if b := x.score.Binding; b != nil {
			about = b.BrainViewSHA256 == d.Inputs.BrainViewSHA256
		} else if fr := s.find(ContractFeatures, x.score.FeatureRecord.ContentSHA256); fr != nil {
			about = fr.features.Source.SHA256 == d.Inputs.BrainViewSHA256
		}
		if about {
			others = append(others, x.sha)
		}
	}
	sort.Strings(others)
	order = append(order, others...)
	if len(order) > MaxAdmissionEntries {
		out.Truncated = len(order) - MaxAdmissionEntries
		order = order[:MaxAdmissionEntries]
	}
	type pick struct {
		i  int
		to float64
	}
	latest := map[SelectionKey]pick{}
	for _, sha := range order {
		e := providers.AdmissionEntry{ScoreSHA256: sha, Gate: GateNotLoaded, UsedByBrain: used[sha]}
		if x, ok := rejected[sha]; ok {
			e.BrainRejection, e.BrainDetail = x.Reason, x.Detail
		}
		rec := s.find(ContractScore, sha)
		if rec != nil {
			sc := rec.score
			e.ScoreID, e.StreamID, e.Status = sc.ScoreID, sc.Stream.StreamID, sc.Status
			if b := sc.Binding; b != nil {
				e.Subject = &providers.SubjectRef{Kind: b.Subject.Kind, ID: b.Subject.ID}
				e.Window = &providers.RecordWindow{From: b.Window.From, To: b.Window.To}
				e.ObservedThrough = b.ObservedThrough
			}
			reason, detail, err := admitTyped(sc, in)
			switch {
			case err != nil:
				e.Gate = GateCutoffUnknown
			case reason == "":
				e.Gate = GateAdmitted
				k := SelectionKey{sc.Stream.StreamID, sc.Binding.Subject.Kind, sc.Binding.Subject.ID}
				if p, ok := latest[k]; !ok || ep(sc.Binding.Window.To) > p.to {
					latest[k] = pick{len(out.Entries), ep(sc.Binding.Window.To)}
				}
			default:
				e.Gate, e.Detail = reason, detail
			}
		}
		e.Agreement = agreement(e, d.DataCutoff == nil)
		switch e.Gate {
		case GateAdmitted:
			out.Admitted++
		case GateCutoffUnknown, GateNotLoaded:
			out.NotEvaluable++
		default:
			out.Refused++
		}
		if e.Agreement == AgreeNo {
			out.Disagreements++
		}
		out.Entries = append(out.Entries, e)
	}
	for _, p := range latest {
		out.Entries[p.i].Selected = true
	}

	return out
}

func agreement(e providers.AdmissionEntry, preGate bool) string {
	refused := e.Gate != GateAdmitted && e.Gate != GateCutoffUnknown && e.Gate != GateNotLoaded
	switch {
	case e.Gate == GateNotLoaded:
		return AgreeNotRecomp
	case preGate && (e.UsedByBrain || e.BrainRejection != ""):
		// a revision-1 decision was made before the gate existed
		return AgreePreGate
	case e.Gate == GateCutoffUnknown:
		return AgreeNotRecomp
	case e.UsedByBrain:
		if e.Gate == GateAdmitted {
			return AgreeYes
		}
		return AgreeNo
	case !e.UsedByBrain && e.BrainRejection == "" && e.Gate == AdmitFutureData:
		// the Brain selects with list_future=False: a correctly bound
		// score that is merely not yet due is left unlisted
		return AgreeYes
	case e.BrainRejection != "":
		switch {
		case refused && e.Gate == e.BrainRejection:
			return AgreeYes
		case e.Gate == GateAdmitted && (e.BrainRejection == AdmitSubjectMisatch || e.BrainRejection == AdmitStale):
			return AgreeBrainParam
		}
		return AgreeNo
	}

	return AgreeNotConsid
}

func (s *Set) buildSequences() {
	for _, r := range s.records {
		if r.contract != ContractSequence {
			continue
		}
		q := r.sequence
		sum := providers.SequenceSummary{SequenceID: q.SequenceID, IncidentID: deref(q.IncidentID), EpisodeRef: q.EpisodeRef,
			BrainViewSHA256: q.BrainViewSHA256, DataState: r.state, Mode: q.Mode, FinalReason: q.FinalReason, Decisions: len(q.Decisions),
			Problems: []string{}, ContentSHA256: r.sha, BrainName: q.Brain.Name, BrainVersion: q.Brain.Version, SourceGitSHA: q.Brain.SourceGitSHA,
			Schedule: providers.SequenceSchedule{Detection: q.Schedule.Detection, ReassessEveryS: q.Schedule.ReassessEveryS,
				MaxReassessments: q.Schedule.MaxReassessments, HorizonS: q.Schedule.HorizonS, ResolutionRule: q.Schedule.ResolutionRule,
				PolicySHA256: q.Schedule.PolicySHA256}}
		vds := make([]verifiedDecision, len(q.Decisions))
		steps := []providers.SequenceStep{}
		for i, x := range q.Decisions {
			st := providers.SequenceStep{Index: x.Index, DecisionID: x.DecisionID, DecisionSHA256: x.DecisionSHA256, DataCutoff: x.DataCutoff,
				Trigger: x.Trigger, Outcome: x.Outcome, SelectedActionKey: deref(x.SelectedActionKey)}
			if d := s.find(ContractDecision, x.DecisionSHA256); d != nil {
				vds[i] = verifiedDecision{d: d.decision, sha: d.sha}
				s.fillStep(&st, d)
			} else {
				sum.Problems = append(sum.Problems, fmt.Sprintf("decision %d (%s) is not a loaded verified decision", x.Index, x.DecisionID))
			}
			steps = append(steps, st)
		}
		switch {
		case len(sum.Problems) > 0:
			sum.Binding = SeqIncomplete
		default:
			if p := sequenceProblems(q, vds); len(p) > 0 {
				sum.Binding, sum.Problems = SeqInvalid, p
			} else {
				sum.Binding = SeqBound
				for _, v := range vds {
					if dv, ok := s.decisions[v.d.DecisionID]; ok {
						dv.Revision2.SequenceID = q.SequenceID
						s.decisions[v.d.DecisionID] = dv
					}
				}
			}
		}
		s.seqByID[q.SequenceID] = len(s.sequences)
		s.sequences = append(s.sequences, providers.SequenceView{Summary: sum, Steps: steps})
	}
}

func (s *Set) fillStep(st *providers.SequenceStep, r *record) {
	d := r.decision
	st.Loaded, st.DecidedAt, st.ExpiresAt, st.Hypotheses = true, d.DecidedAt, expiresOf(d), len(d.Hypotheses)
	st.Confidence, st.EvidenceGrade, st.PolicyResult = ptr(d.Confidence.Value), d.Confidence.EvidenceGrade, d.Policy.Result
	for _, h := range d.Hypotheses {
		if h.Status == "LEADING" {
			st.Leading = &providers.HypothesisBrief{HypothesisID: h.HypothesisID, Mechanism: h.Mechanism, Statement: h.Statement,
				SuspectedComponent: h.SuspectedComponent, Posterior: h.Posterior, Status: h.Status}
		}
	}
	if d.Outcome.SelectedActionID != nil {
		for _, a := range d.CandidateActions {
			if a.ActionID == *d.Outcome.SelectedActionID {
				st.SelectedAction = a.Kind + " " + a.Target
			}
		}
	}
	if q := d.Sequence; q != nil {
		st.Changes, st.Final, st.FinalReason = changesOf(q), q.Final, deref(q.FinalReason)
	}
	if v, ok := s.decisions[d.DecisionID]; ok {
		st.ScoresAdmitted, st.ScoresRefused = v.Admission.Admitted, v.Admission.Refused
		if v.Governance != nil {
			st.Governance = v.Governance.Result
		}
	}
}

// topSignals is a SCORED record's own contributions of largest magnitude
// (ties by feature name), never computed: none for an abstention or a
// record whose contributions are not supported.
func topSignals(sc *Score) []providers.ModelSignal {
	out := []providers.ModelSignal{}
	if sc.Status != "SCORED" || !sc.Contributions.Supported {
		return out
	}
	for _, v := range sc.Contributions.Values {
		if !math.IsNaN(v.Contribution) && !math.IsInf(v.Contribution, 0) {
			out = append(out, providers.ModelSignal{Feature: v.Feature, Contribution: v.Contribution})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		ai, aj := math.Abs(out[i].Contribution), math.Abs(out[j].Contribution)
		if ai != aj {
			return ai > aj
		}
		return out[i].Feature < out[j].Feature
	})
	if len(out) > providers.TopSignalsN {
		out = out[:providers.TopSignalsN]
	}
	return out
}

// buildSubjects is the latest score per (stream, subject, view).
func (s *Set) buildSubjects() {
	type key struct{ stream, kind, id, view string }
	type point struct {
		end float64
		tie string
		p   providers.ScorePoint
	}
	type acc struct {
		st     providers.StreamSubject
		latest *record
		end    float64
		points []point
	}
	m := map[key]*acc{}
	var keys []key
	for _, r := range s.records {
		if r.contract != ContractScore {
			continue
		}
		sc := r.score
		k := key{stream: sc.Stream.StreamID, kind: "UNBOUND"}
		var from, to, ot, ep2 string
		if b := sc.Binding; b != nil {
			k.kind, k.id, k.view = b.Subject.Kind, b.Subject.ID, b.BrainViewSHA256
			from, to, ot, ep2 = b.Window.From, b.Window.To, b.ObservedThrough, b.EpisodeRef
		} else if fr := s.find(ContractFeatures, sc.FeatureRecord.ContentSHA256); fr != nil {
			f := fr.features
			k.view, from, to, ot, ep2 = f.Source.SHA256, f.Window.From, f.Window.To, deref(f.Source.ObservedThrough), f.Source.EpisodeRef
			if f.Subject != nil {
				k.id = f.Subject.ID
			}
		}
		a := m[k]
		if a == nil {
			a = &acc{st: providers.StreamSubject{StreamID: k.stream, SubjectKind: k.kind, SubjectID: k.id, Bound: sc.Binding != nil,
				BrainViewSHA256: k.view, EpisodeRef: ep2}, end: -1}
			m[k] = a
			keys = append(keys, k)
		}
		a.st.Records++
		if sc.Status == "SCORED" {
			a.st.Scored++
		} else {
			a.st.NotScoreable++
		}
		end := ep(to)
		pt := providers.ScorePoint{WindowTo: to, Status: sc.Status, Score: sc.Score, TopSignals: topSignals(sc)}
		if sc.NotScoreable != nil {
			pt.Reason, pt.Detail = sc.NotScoreable.Reason, sc.NotScoreable.Detail
		}
		if len(pt.TopSignals) > 0 && sc.Contributions.Method != nil {
			pt.ContributionMethod = *sc.Contributions.Method
		}
		if sc.Verdict != nil {
			pt.Verdict = *sc.Verdict
		}
		a.points = append(a.points, point{end: end, tie: sc.ProducedAt + r.id, p: pt})
		if a.latest == nil || end > a.end || (end == a.end && sc.ProducedAt+r.id > a.latest.score.ProducedAt+a.latest.id) {
			a.latest, a.end = r, end
			a.st.WindowFrom, a.st.WindowTo, a.st.ObservedThrough = from, to, ot
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		return a.view+a.stream+a.kind+a.id < b.view+b.stream+b.kind+b.id
	})
	s.obs.Subjects = []providers.StreamSubject{}
	for _, k := range keys {
		a := m[k]
		sc := a.latest.score
		st := a.st
		st.LatestScoreID, st.LatestSHA256, st.Status, st.Score, st.Threshold = sc.ScoreID, a.latest.sha, sc.Status, sc.Score, sc.Threshold.Value
		st.MissingFraction, st.CadenceOK, st.SourceDataState = sc.DataQuality.MissingFraction, sc.DataQuality.CadenceOK, a.latest.sourceState
		if sc.NotScoreable != nil {
			st.Reason, st.Detail = sc.NotScoreable.Reason, sc.NotScoreable.Detail
		}
		if sc.Verdict != nil {
			st.Verdict = *sc.Verdict
		}
		st.TopSignals = topSignals(sc)
		sort.SliceStable(a.points, func(i, j int) bool {
			if a.points[i].end != a.points[j].end {
				return a.points[i].end < a.points[j].end
			}
			return a.points[i].tie < a.points[j].tie
		})
		st.Points = make([]providers.ScorePoint, 0, len(a.points))
		for _, p := range a.points {
			st.Points = append(st.Points, p.p)
		}
		s.obs.Subjects = append(s.obs.Subjects, st)
	}
}

// ---------------------------------------------------------------- providers.ODYSSource (revision 2)

// Sequences answers every verified sequence's summary.
func (s *Set) Sequences(context.Context) providers.ODYSAnswer {
	out := []providers.SequenceSummary{}
	var states []string
	for _, v := range s.sequences {
		out = append(out, v.Summary)
		states = append(states, v.Summary.DataState)
	}

	return providers.ODYSAnswer{State: weakest(providers.DataSynthetic, states...), Contract: ContractSequence, Digest: s.setSHA, Data: out}
}

// Sequence answers one sequence and its steps.
func (s *Set) Sequence(_ context.Context, id string) (providers.ODYSAnswer, bool) {
	i, ok := s.seqByID[id]
	if !ok {
		return providers.ODYSAnswer{}, false
	}
	v := s.sequences[i]

	return providers.ODYSAnswer{State: weakest(providers.DataSynthetic, v.Summary.DataState), Contract: ContractSequence, Digest: v.Summary.ContentSHA256, Data: v}, true
}

// World answers one verified BrainView's observed world, in that view's own
// data state (REPLAY, or SYNTHETIC for a synthetic view).
func (s *Set) World(_ context.Context, episode string) (providers.ODYSAnswer, bool) {
	// a dual-cadence episode has two views (15 s and BRAIN_5S): the world
	// is the one its decisions and sequences bind, else the first
	bound := map[string]bool{}
	for _, r := range s.records {
		switch {
		case r.decision != nil:
			bound[r.decision.Inputs.BrainViewSHA256] = true
		case r.sequence != nil:
			bound[r.sequence.BrainViewSHA256] = true
		}
	}
	var pick *providers.BrainViewRef
	for i, ref := range s.viewList {
		if ref.EpisodeID != episode {
			continue
		}
		if pick == nil || bound[ref.SHA256] && !bound[pick.SHA256] {
			pick = &s.viewList[i]
		}
	}
	if pick == nil {
		return providers.ODYSAnswer{}, false
	}
	v := s.views[pick.SHA256]

	return providers.ODYSAnswer{State: pick.DataState, Contract: BrainViewSchema, Digest: pick.SHA256, Data: v.world}, true
}

// Governance answers the verified governance verdicts and refusals.
func (s *Set) Governance(context.Context) providers.ODYSAnswer {
	out := providers.GovernanceSet{Verdicts: append([]providers.GovernanceView{}, s.gov...), Refusals: []providers.Refusal{}}
	for _, r := range s.govRefusals {
		out.Refusals = append(out.Refusals, r.ref)
	}
	var states []string
	for _, g := range s.gov {
		states = append(states, g.DataState)
	}

	return providers.ODYSAnswer{State: weakest(providers.DataSynthetic, states...), Contract: GovernanceSchema, Digest: s.setSHA, Data: out}
}
