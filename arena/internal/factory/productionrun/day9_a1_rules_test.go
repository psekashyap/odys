package productionrun

import "testing"

// Day 9 contract section 2: the reserved rule IDs exist exactly once with
// the contracted name and class, and every rule ID is unique.
func TestDay9A1ReservedRulesMatchTheContract(t *testing.T) {
	want := []Rule{
		{"G01", "GATE_A_NOT_QUALIFIED", ClassPause},
		{"G02", "GATE_A_BINDING_MISMATCH", ClassPause},
		{"G03", "GATE_A_RECEIPT_FORGED", ClassAbort},
		{"X01", "EXTERNAL_DQ_VERDICT_MISSING", ClassReview},
		{"X02", "EXTERNAL_DQ_TOOL_IDENTITY_MISMATCH", ClassAbort},
		{"X03", "INTERNAL_EXTERNAL_ADMISSION_DISAGREE", ClassReview},
		{"B01", "SLOT_WALLCLOCK_EXCEEDED", ClassPause},
		{"B02", "EPOCH_WALLCLOCK_EXCEEDED", ClassPause},
		{"B03", "GUARD_CEILING_BREACH", ClassPause},
		{"B04", "GUARD_VERDICT_MISSING", ClassPause},
		{"C01", "SLOT_SEAL_REVERIFY_FAILED", ClassPause},
		{"C02", "OFFVM_READBACK_FAILED", ClassPause},
		{"R01", "RESUME_RESOLUTION_UNVERIFIED", ClassAbort},
		{"Q01", "GATE_A_QUIESCENCE_NOT_ESTABLISHED", ClassReview},
	}
	for _, w := range want {
		if !Known(w.ID) {
			t.Fatalf("reserved rule %s missing", w.ID)
		}
		if got := RuleFor(w.ID); got != w {
			t.Fatalf("rule %s = %+v, contract %+v", w.ID, got, w)
		}
		if s := NewStop(w.ID, 1, "TEST", "x"); s.Class != w.Class || s.Name != w.Name {
			t.Fatalf("stop %+v", s)
		}
	}
	ids, names := map[RuleID]int{}, map[string]int{}
	for _, r := range Rules {
		ids[r.ID]++
		names[r.Name]++
		switch r.Class {
		case ClassAbort, ClassPause, ClassReview, ClassHumanStop, ClassTerminal:
		default:
			t.Fatalf("rule %s has unknown class %q", r.ID, r.Class)
		}
	}
	for id, n := range ids {
		if n != 1 {
			t.Fatalf("rule id %s defined %d times", id, n)
		}
	}
	for name, n := range names {
		if n != 1 {
			t.Fatalf("rule name %s defined %d times", name, n)
		}
	}
	if len(ruleByID) != len(Rules) {
		t.Fatalf("rule index %d != table %d", len(ruleByID), len(Rules))
	}
}
