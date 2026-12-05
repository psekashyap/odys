package odysrec

import (
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// TestDecisionViewProjectsTheExplanationBundle: every SYNTHETIC revision-2
// decision is served with its explanation summary and bundle (fused
// confidence and its parts, the three gates, deploy risk, expected effect).
func TestDecisionViewProjectsTheExplanationBundle(t *testing.T) {
	s := load(t, Options{RecordsDir: filepath.Join("testdata", "records", "rev2-synthetic"), ReplayIndexes: []string{p6Index()},
		AllowSynthetic: true})
	seqs := s.Sequences(ctx).Data.([]providers.SequenceSummary)
	if len(seqs) != 1 {
		t.Fatalf("sequences %+v", seqs)
	}
	v, _ := s.Sequence(ctx, seqs[0].SequenceID)
	for i, st := range v.Data.(providers.SequenceView).Steps {
		d, ok := s.Decision(ctx, st.DecisionID)
		if !ok {
			t.Fatalf("decision %d not served", i)
		}
		dv := d.Data.(providers.DecisionView)
		e := dv.Explanation
		if !e.Present || e.Bundle == nil || e.Summary == "" {
			t.Fatalf("decision %d explanation %+v", i, e)
		}
		b := e.Bundle
		if b.Confidence.Basis != "EVIDENCE_ONLY" || b.Confidence.EvidenceOnlyReason == nil || dv.Summary.Confidence != b.Confidence.Value {
			t.Errorf("decision %d confidence %+v (summary %v)", i, b.Confidence, dv.Summary.Confidence)
		}
		gates := map[string]string{}
		for _, g := range b.Gates {
			gates[g.Gate] = g.Result
		}
		if len(gates) != 3 || gates["ROLLOUT"] != "PASS" || gates["TELEMETRY_HEALTH"] != "PASS" || gates["MODEL_HEALTH"] != "NOT_APPLICABLE" {
			t.Errorf("decision %d gates %v", i, gates)
		}
		if b.DeployRisk.Level != "MEDIUM" || b.DeployRisk.Revision == nil || *b.DeployRisk.Revision != 7 || b.DeployRisk.ImageID != nil {
			t.Errorf("decision %d deploy risk %+v", i, b.DeployRisk)
		}
		if b.ExpectedEffect.Kind == nil || *b.ExpectedEffect.Kind != "rollback" || b.EvaluationWindow.Rule == "" {
			t.Errorf("decision %d effect %+v window %+v", i, b.ExpectedEffect, b.EvaluationWindow)
		}
	}
}

// TestBundleRulesRefuseWhatPythonRefuses spot-checks the Go port beside the
// parity manifest: a SELECTED rollback past a failed gate.
func TestBundleRulesRefuseWhatPythonRefuses(t *testing.T) {
	got := Problems(readCase(t, "d1-bundle-failed-gates.json"))
	want := []string{"SELECTED action a-rollback past failed gate(s): MODEL_HEALTH, ROLLOUT, TELEMETRY_HEALTH",
		"SELECTED rollback a-rollback needs the ROLLOUT gate PASS"}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("problems %q", got)
	}
	if p := Problems(readCase(t, "d1-no-bundle.json")); len(p) != 0 {
		t.Fatalf("a decision without a bundle: %q", p)
	}
}
