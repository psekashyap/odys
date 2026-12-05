package odysrec

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// bundleRules is contracts/odys_contracts.py _bundle_rules: the cross-field
// rules of explanation.bundle (optional): evidence links, the confidence
// arithmetic, the scores it names, one record per gate, and no SELECTED
// remediation past a failed gate. Messages match the Python wording.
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
		if g.Result == "FAIL" {
			failed = append(failed, g.Gate)
		}
	}
	if x := dupes(gates); len(x) > 0 {
		p = append(p, "explanation.bundle.gates: duplicate gate "+strings.Join(x, ", "))
	}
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
