package evalplane

import (
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
)

// TestFactoryPostSeal (P5): the evaluator view labels both post-seal verdicts with their versions and states which
// governed the export: LEAK-VERDICT-V2 when the bundle carries one, else the recorded verdict.
func TestFactoryPostSeal(t *testing.T) {
	f, tr := false, true
	five := &factoryeval.SequenceEval{Schema: factoryeval.SequenceEval5sSchema, EvaluatorVersion: "DECISION-EVAL-SEQ-5S-1"}
	v2 := &factoryeval.PostSealV2Verdict{Schema: factoryeval.PostSealV2Schema, RuleVersion: factoryeval.PostSealV2Rule, OK: &tr, Status: "PASS",
		ContentSHA256: strings.Repeat("a", 64)}
	v2.OutputPlane.O2.Coverage = "VERIFIED"

	ps := factoryPostSeal(&factoryeval.Parsed{SeqEval: five, PostSeal: &f, PostSealV2: &tr, PostSealV2Record: v2})
	if ps.Governing != PostSealGoverningV2 || ps.V2 == nil || !ps.V2.OK || ps.V2.Status != "PASS" || ps.V2.GovernanceCoverage != "VERIFIED" ||
		ps.V2.RuleVersion != "LEAK-VERDICT-V2" || ps.V2.Schema != "odys.post-seal-leakage.v2" {
		t.Errorf("v2 governing: %+v", ps)
	}
	if ps.Recorded.Version != "DECISION-EVAL-SEQ-5S-1" || ps.Recorded.OK == nil || *ps.Recorded.OK ||
		!strings.Contains(ps.Statement, "used LEAK-VERDICT-V2") || !strings.Contains(ps.Statement, "did not decide the export") {
		t.Errorf("v2 governing, recorded side: %+v", ps)
	}

	ps = factoryPostSeal(&factoryeval.Parsed{SeqEval: five, PostSeal: &tr})
	if ps.Governing != PostSealGoverningRecorded || ps.V2 != nil || ps.Recorded.OK == nil || !*ps.Recorded.OK ||
		!strings.Contains(ps.Statement, "used the recorded DECISION-EVAL-SEQ-5S-1") {
		t.Errorf("recorded governing: %+v", ps)
	}

	ps = factoryPostSeal(&factoryeval.Parsed{SeqEval: &factoryeval.SequenceEval{Schema: factoryeval.SequenceEvalSchema}, PostSeal: &tr})
	if ps.Recorded.Version != "DECISION-EVAL-SEQ-v1" || ps.Recorded.Schema != factoryeval.SequenceEvalSchema {
		t.Errorf("v1 label: %+v", ps)
	}
	ps = factoryPostSeal(&factoryeval.Parsed{SeqEval: five})
	if ps.Recorded.OK != nil || !strings.Contains(ps.Statement, "unreadable") {
		t.Errorf("an unreadable recorded verdict: %+v", ps)
	}
}
