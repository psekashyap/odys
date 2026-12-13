package odysrec

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// fusedModelWeight is odys_contracts.FUSED_MODEL_WEIGHT: the model share of
// a fused confidence.
const fusedModelWeight = 0.3

// bundleRules is contracts/odys_contracts.py _bundle_rules: the cross-field
// rules of explanation.bundle (optional): evidence links, the confidence rule
// and the action basis under earned model authority (authorityRules),
// the scores it names, one record per gate, ROLLOUT PASS tied to cited
// rollout evidence, the expected effect of the SELECTED action, bundle times
// within the cutoff, and no SELECTED remediation past a failed gate. Messages
// match the Python wording.
func bundleRules(d *Decision) []string {
	b := d.Explanation.Bundle
	if b == nil {
		return nil
	}
	var p []string
	evs := map[string]bool{}
	for _, e := range d.Evidence {
		evs[e.EvidenceID] = true
	}
	var cited []string
	for _, s := range b.TopSignals {
		cited = append(cited, s.EvidenceIDs...)
	}
	for _, g := range b.Gates {
		cited = append(cited, g.EvidenceIDs...)
	}
	cited = append(cited, b.DeployRisk.EvidenceIDs...)
	if m := missingFrom(cited, evs); len(m) > 0 {
		p = append(p, "explanation.bundle cites unknown evidence: "+strings.Join(m, ", "))
	}
	c := b.Confidence
	if math.Abs(c.Value-d.Confidence.Value) > 1e-9 {
		p = append(p, "explanation.bundle.confidence.value is not confidence.value")
	}
	if c.Basis == "EVIDENCE_ONLY" {
		if c.ModelPart != nil || c.EvidenceOnlyReason == nil || *c.EvidenceOnlyReason == "" || math.Abs(c.Value-c.EvidencePart) > 1e-6 {
			p = append(p, "explanation.bundle.confidence: EVIDENCE_ONLY needs model_part null, an evidence_only_reason and value = evidence_part")
		}
	} else if c.ModelPart == nil || c.EvidenceOnlyReason != nil ||
		math.Abs(c.Value-((1-c.ModelWeight)*c.EvidencePart+c.ModelWeight*(*c.ModelPart))) > 1e-6 {
		p = append(p, "explanation.bundle.confidence: EVIDENCE_AND_MODELS needs model_part, no evidence_only_reason and "+
			"value = (1 - model_weight) x evidence_part + model_weight x model_part")
	}
	p = append(p, authorityRules(d, b)...)
	used := set(d.Inputs.ScoreSHA256s)
	for _, x := range c.Contributions {
		if x.ScoreSHA256 != nil && !used[*x.ScoreSHA256] {
			p = append(p, "explanation.bundle.confidence: a contribution names a score the decision did not use")
			break
		}
	}
	var gates, failed []string
	for _, g := range b.Gates {
		gates = append(gates, g.Gate)
		// MODEL_HEALTH is advisory for an action on rule evidence (owner decision
		// 2026-12-07): the frozen SHADOW streams never drive an action, a veto
		// included. It still binds an action on model authority.
		if g.Result == "FAIL" && (g.Gate != "MODEL_HEALTH" || b.ActionBasis.Basis != "RULE_EVIDENCE") {
			failed = append(failed, g.Gate)
		}
	}
	if x := dupes(gates); len(x) > 0 {
		p = append(p, "explanation.bundle.gates: duplicate gate "+strings.Join(x, ", "))
	}
	p = append(p, rolloutRules(b)...)
	if !effectNamesSelected(b.ExpectedEffect, d) {
		p = append(p, "explanation.bundle.expected_effect does not name the SELECTED action")
	}
	p = append(p, bundleTimeRules(b, d.DataCutoff)...)
	sort.Strings(failed)
	for _, a := range d.CandidateActions {
		if a.Status != "SELECTED" {
			continue
		}
		if a.Kind != "escalate" && len(failed) > 0 {
			p = append(p, fmt.Sprintf("SELECTED action %s past failed gate(s): %s", a.ActionID, strings.Join(failed, ", ")))
		}
		if a.Kind == "rollback" && !gatePassed(b.Gates, "ROLLOUT") {
			p = append(p, fmt.Sprintf("SELECTED rollback %s needs the ROLLOUT gate PASS", a.ActionID))
		}
	}

	return p
}

// highFloorActions is odys_contracts.HIGH_FLOOR_ACTIONS: the actions a model
// never triggers or justifies (the policy's always-HIGH actions).
var highFloorActions = []string{"rollback", "terminate_db_connections", "load_shed"}

// authorityRules is odys_contracts._authority_rules: the fused confidence and
// the action basis under earned model authority. A model counts only at
// ADVISE or ACT_LOW (SHADOW is recorded only), the model part is the
// ANOMALOUS share of the counted models, the model-health status follows
// them, every model contribution names its level in bundle.authority, and an
// automatic action rests on rule evidence or, for a LOW action only, on
// counted ACT_LOW streams scoring the subject ANOMALOUS.
func authorityRules(d *Decision, b *providers.ExplanationBundle) []string {
	var p []string
	c, mh := b.Confidence, b.ModelHealth
	fused := c.Basis == "EVIDENCE_AND_MODELS"
	want := 0.0
	if fused {
		want = fusedModelWeight
	}
	if math.Abs(c.ModelWeight-want) > 1e-9 {
		p = append(p, "explanation.bundle.confidence: model_weight must be 0 for EVIDENCE_ONLY and 0.3 for EVIDENCE_AND_MODELS")
	}
	var models, rows []providers.ExplanationContribution
	for _, x := range c.Contributions {
		if x.Source == "M1" || x.Source == "M3" || x.Source == "M4" {
			models = append(models, x)
			if x.Counted {
				rows = append(rows, x)
			}
		}
	}
	anomalous, actLow, shadowCounted := 0, map[string]bool{}, false
	for _, x := range rows {
		lv := str(x.Level)
		if lv != "ADVISE" && lv != "ACT_LOW" {
			shadowCounted = true
		}
		if x.Verdict != nil && *x.Verdict == "ANOMALOUS" {
			anomalous++
			if lv == "ACT_LOW" {
				actLow[x.Source] = true
			}
		}
	}
	if shadowCounted {
		p = append(p, "explanation.bundle.confidence: a counted M1/M3/M4 contribution needs authority ADVISE or ACT_LOW "+
			"(SHADOW is recorded only)")
	}
	if fused && len(rows) == 0 {
		p = append(p, "explanation.bundle.confidence: EVIDENCE_AND_MODELS needs at least one counted M1/M3/M4 contribution")
	}
	share := 0.0
	if len(rows) > 0 {
		share = float64(anomalous) / float64(len(rows))
	}
	if fused && len(rows) > 0 && c.ModelPart != nil && (len(rows) != mh.Counted || math.Abs(*c.ModelPart-share) > 1e-6) {
		p = append(p, "explanation.bundle.confidence: model_part must be the ANOMALOUS share of the counted M1/M3/M4 "+
			"contributions, one per counted model")
	}
	if !fused && len(rows) > 0 {
		p = append(p, "explanation.bundle.confidence: EVIDENCE_ONLY counts no M1/M3/M4 contribution")
	}
	var statusOK bool
	switch {
	case len(rows) == 0:
		statusOK = mh.Status == "ADVISORY" || mh.Status == "NO_MODEL_EVIDENCE"
	case 2*anomalous > len(rows):
		statusOK = mh.Status == "CORROBORATES"
	case 2*anomalous < len(rows):
		statusOK = mh.Status == "CONTRADICTS"
	default:
		statusOK = mh.Status == "ADVISORY"
	}
	if !statusOK || mh.Counted > mh.Healthy {
		p = append(p, "explanation.bundle.model_health: status must follow the counted models (CORROBORATES above half "+
			"ANOMALOUS, CONTRADICTS below half, ADVISORY at half or with none counted)")
	}
	named := map[string]bool{}
	var streams []string
	for _, s := range b.Authority.Streams {
		named[s.Stream+"\x00"+s.ModelVersion+"\x00"+s.Level] = true
		streams = append(streams, s.Stream)
	}
	for _, x := range models {
		if !named[x.Source+"\x00"+str(x.ModelVersion)+"\x00"+str(x.Level)] {
			p = append(p, "explanation.bundle.authority: every M1/M3/M4 contribution needs its stream, model_version and "+
				"level in authority.streams")
			break
		}
	}
	for _, s := range dupes(streams) {
		p = append(p, "explanation.bundle.authority: duplicate stream "+s)
	}
	ab := b.ActionBasis
	acting, high := false, false
	for _, a := range d.CandidateActions {
		if a.Status == "SELECTED" && a.Kind != "escalate" {
			acting = true
			for _, h := range highFloorActions {
				if a.Kind == h {
					high = true
				}
			}
		}
	}
	if (ab.Basis == "NONE") != !acting {
		p = append(p, "explanation.bundle.action_basis: NONE exactly when no non-escalate action is SELECTED")
	}
	if ab.Basis == "RULE_EVIDENCE" && d.Confidence.EvidenceGrade != "STRONG" && d.Confidence.EvidenceGrade != "MODERATE" {
		p = append(p, "explanation.bundle.action_basis: RULE_EVIDENCE needs evidence_grade STRONG or MODERATE")
	}
	if ab.Basis != "RULE_EVIDENCE" && high {
		p = append(p, "explanation.bundle.action_basis: a model never triggers or justifies a HIGH action ("+
			strings.Join(highFloorActions, ", ")+"): RULE_EVIDENCE only")
	}
	if (len(ab.StreamIDs) > 0) != (ab.Basis == "MODEL_AUTHORITY") {
		p = append(p, "explanation.bundle.action_basis: stream_ids name the ACT_LOW streams of MODEL_AUTHORITY only")
	}
	if ab.Basis == "MODEL_AUTHORITY" {
		ok := len(ab.StreamIDs) > 0 && mh.Status == "CORROBORATES"
		for _, s := range ab.StreamIDs {
			ok = ok && actLow[s]
		}
		if !ok {
			p = append(p, "explanation.bundle.action_basis: MODEL_AUTHORITY needs every named stream counted at ACT_LOW "+
				"scoring the subject ANOMALOUS, and model_health CORROBORATES")
		}
	}

	return p
}

func str(s *string) string {
	if s == nil {
		return ""
	}

	return *s
}

// rolloutRules tie deploy risk HIGH/MEDIUM and ROLLOUT PASS to cited rollout
// evidence.
func rolloutRules(b *providers.ExplanationBundle) []string {
	var p []string
	r := b.DeployRisk
	risky := r.Level == "HIGH" || r.Level == "MEDIUM"
	if risky && (len(r.EvidenceIDs) == 0 || r.RolloutAt == nil || r.SecondsBeforeOnset == nil) {
		p = append(p, "explanation.bundle.deploy_risk: HIGH or MEDIUM needs evidence_ids, rollout_at and seconds_before_onset")
	}
	cited := set(r.EvidenceIDs)
	for _, g := range b.Gates {
		if g.Gate != "ROLLOUT" || g.Result != "PASS" {
			continue
		}
		if !risky || len(g.EvidenceIDs) == 0 || len(missingFrom(g.EvidenceIDs, cited)) > 0 {
			p = append(p, "explanation.bundle.gates: ROLLOUT PASS needs deploy_risk HIGH or MEDIUM and evidence_ids cited by "+
				"deploy_risk")
			break
		}
	}

	return p
}

// effectNamesSelected: the expected effect names the SELECTED action, or
// nothing when no action is selected.
func effectNamesSelected(ee providers.ExplanationEffect, d *Decision) bool {
	for _, a := range d.CandidateActions {
		if a.Status == "SELECTED" {
			return ee.ActionID != nil && *ee.ActionID == a.ActionID && ee.Kind != nil && *ee.Kind == a.Kind
		}
	}

	return ee.ActionID == nil && ee.Kind == nil
}

// bundleTimeRules: nothing the bundle rests on is after data_cutoff, the
// evaluation starts at it, and both windows are ordered.
func bundleTimeRules(b *providers.ExplanationBundle, cut *string) []string {
	var p []string
	ew, vw := b.EvidenceWindow, b.EvaluationWindow
	if cut != nil {
		c := ep(*cut)
		for _, f := range []struct {
			name string
			v    *string
		}{{"evidence_window.to", &ew.To}, {"evidence_window.onset", ew.Onset}, {"deploy_risk.rollout_at", b.DeployRisk.RolloutAt}} {
			if f.v != nil && ep(*f.v) > c+tol {
				p = append(p, "explanation.bundle: "+f.name+" is after data_cutoff")
			}
		}
		if math.Abs(ep(vw.From)-c) > tol {
			p = append(p, "explanation.bundle: evaluation_window.from is not data_cutoff")
		}
	}
	if ep(ew.From) > ep(ew.To)+tol {
		p = append(p, "explanation.bundle: evidence_window.from is after evidence_window.to")
	}
	if ep(vw.To) <= ep(vw.From) {
		p = append(p, "explanation.bundle: evaluation_window.to is not after evaluation_window.from")
	}

	return p
}

func gatePassed(gates []providers.ExplanationGate, name string) bool {
	for _, g := range gates {
		if g.Gate == name && g.Result == "PASS" {
			return true
		}
	}

	return false
}

// explanationOf is the decision's explanation projection.
func explanationOf(d *Decision) providers.DecisionExplanation {
	return providers.DecisionExplanation{Present: d.Explanation.Bundle != nil, Summary: d.Explanation.Summary,
		Bundle: d.Explanation.Bundle}
}
