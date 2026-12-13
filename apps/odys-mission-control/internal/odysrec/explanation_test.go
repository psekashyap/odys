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
	s := load(t, Options{RecordsDir: filepath.Join("testdata", "records", "synthetic-incident"), ReplayIndexes: []string{p6Index()},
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
		rollout, kind := "PASS", "rollback" // d0 selects nothing: no rollback needs rollout evidence, no effect is expected
		if i == 0 {
			rollout, kind = "NOT_APPLICABLE", ""
		}
		if len(gates) != 3 || gates["ROLLOUT"] != rollout || gates["TELEMETRY_HEALTH"] != "PASS" || gates["MODEL_HEALTH"] != "NOT_APPLICABLE" {
			t.Errorf("decision %d gates %v", i, gates)
		}
		if b.DeployRisk.Level != "MEDIUM" || b.DeployRisk.Revision == nil || *b.DeployRisk.Revision != 7 || b.DeployRisk.ImageID != nil {
			t.Errorf("decision %d deploy risk %+v", i, b.DeployRisk)
		}
		if deref(b.ExpectedEffect.Kind) != kind || b.EvaluationWindow.Rule == "" || b.EvaluationWindow.From != dv.Revision2.DataCutoff {
			t.Errorf("decision %d effect %+v window %+v", i, b.ExpectedEffect, b.EvaluationWindow)
		}
	}
}

// TestBundleRulesRefuseWhatPythonRefuses spot-checks the Go port beside the
// parity manifest: a SELECTED rollback past a failed gate.
func TestBundleRulesRefuseWhatPythonRefuses(t *testing.T) {
	got := Problems(readCase(t, "reassessment-bundle-failed-gates.json"))
	// MODEL_HEALTH is advisory for this rule-evidence rollback (owner decision 2026-12-07)
	want := []string{"SELECTED action a-rollback past failed gate(s): ROLLOUT, TELEMETRY_HEALTH",
		"SELECTED rollback a-rollback needs the ROLLOUT gate PASS"}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("problems %q", got)
	}
	for name, msg := range map[string]string{
		"reassessment-bundle-effect-not-selected.json":      "explanation.bundle.expected_effect does not name the SELECTED action",
		"reassessment-bundle-rollout-after-cutoff.json":     "explanation.bundle: deploy_risk.rollout_at is after data_cutoff",
		"reassessment-bundle-rollout-pass-level-none.json":  "explanation.bundle.gates: ROLLOUT PASS needs deploy_risk HIGH or MEDIUM and evidence_ids cited by deploy_risk",
		"reassessment-bundle-shadow-counted.json":           "explanation.bundle.confidence: a counted M1/M3/M4 contribution needs authority ADVISE or ACT_LOW (SHADOW is recorded only)",
		"reassessment-basis-model-for-rollback.json":        "explanation.bundle.action_basis: a model never triggers or justifies a HIGH action (rollback, terminate_db_connections, load_shed): RULE_EVIDENCE only",
		"reassessment-basis-advise-restart.json":            "explanation.bundle.action_basis: MODEL_AUTHORITY needs every named stream counted at ACT_LOW scoring the subject ANOMALOUS, and model_health CORROBORATES",
		"reassessment-bundle-evaluation-not-at-cutoff.json": "explanation.bundle: evaluation_window.from is not data_cutoff",
	} {
		if p := Problems(readCase(t, name)); len(p) != 1 || p[0] != msg {
			t.Errorf("%s: problems %q", name, p)
		}
	}
	if p := Problems(readCase(t, "reassessment-no-bundle.json")); len(p) != 0 {
		t.Fatalf("a decision without a bundle: %q", p)
	}
	// earned authority: one ADVISE model counts alone, and one ACT_LOW model alone justifies a LOW restart
	for _, name := range []string{"reassessment-bundle-fused-one-advise-model.json", "reassessment-basis-act-low-restart.json"} {
		if p := Problems(readCase(t, name)); len(p) != 0 {
			t.Errorf("%s: problems %q", name, p)
		}
	}
}
