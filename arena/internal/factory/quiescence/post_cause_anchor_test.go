package quiescence

import (
	"strings"
	"testing"
)

// Release candidate v10, review E4V9 MINOR-7: no Q01 contract pre-registers
// a criterion for the E4 v11 post-cause anchor (AFTER_CAUSE_REMOVAL). Q01
// recognises it and fails closed: the v3 anchored exception refuses it under
// C2 with an explicit reason, and v4's Q01-RECOVERY-ANCHOR FAILs it when the
// record froze no anchor. Every existing anchor keeps its result and detail.

func TestQ01V3RefusesThePostCauseAnchor(t *testing.T) {
	f := def033()
	dir := def033Build(t, f, func(m, fault, conf, j map[string]any) { fault["recovery_anchor"] = RecoveryAnchorAfterCauseRemoval })
	v := Evaluate(v3Input(dir, f01, v3Tolerances()))
	if v.Outcome == OutcomePass {
		t.Fatal("a post-cause anchored recovery PASSed")
	}
	r := check(v, "Q01-RECOVERY")
	if r.Status != StatusFail || !strings.Contains(r.Detail, `C2 recovery anchor "AFTER_CAUSE_REMOVAL" (the E4 v11 post-cause anchor`) ||
		!strings.HasPrefix(r.Detail, "journal recovery ") {
		t.Fatalf("Q01-RECOVERY %s %q", r.Status, r.Detail)
	}
	// Any other unknown anchor keeps its unchanged C2 detail.
	dir = def033Build(t, def033(), func(m, fault, conf, j map[string]any) { fault["recovery_anchor"] = "CLEARED" })
	if r := check(Evaluate(v3Input(dir, f01, v3Tolerances())), "Q01-RECOVERY"); r.Status != StatusFail ||
		!strings.HasSuffix(r.Detail, `C2 recovery anchor "CLEARED"`) || strings.Contains(r.Detail, "E4 v11") {
		t.Fatalf("CLEARED: %s %q", r.Status, r.Detail)
	}
	if PostCauseAnchorNote("EFFECT_END") != "" || PostCauseAnchorNote("") != "" || PostCauseAnchorNote(RecoveryAnchorAfterRestoreTail) != "" {
		t.Fatal("the note reaches another anchor")
	}
}

func TestQ01V4RefusesAnUnfrozenNewAnchor(t *testing.T) {
	for anchor, status := range map[string]string{
		"":                              StatusPass,
		"EFFECT_END":                    StatusPass,
		RecoveryAnchorAfterCauseRemoval: StatusFail,
		"SOMETHING_NEW":                 StatusFail,
	} {
		f := newFixture()
		dir := f.build(t)
		if anchor != "" {
			editJSON(t, dir+"/run/dataset/"+fxEpisode+".json", func(m map[string]any) {
				m["phases"].(map[string]any)["faults"].([]any)[0].(map[string]any)["recovery_anchor"] = anchor
			})
		}
		in := input(dir)
		in.Tolerances = v4Tolerances()
		got := check(Evaluate(in), "Q01-RECOVERY-ANCHOR")
		if got.Status != status {
			t.Fatalf("anchor %q: %s %q, want %s", anchor, got.Status, got.Detail, status)
		}
		if status == StatusFail && !strings.Contains(got.Detail, "which the record did not freeze") {
			t.Fatalf("anchor %q detail %q", anchor, got.Detail)
		}
		if anchor == RecoveryAnchorAfterCauseRemoval && !strings.Contains(got.Detail, "E4 v11 post-cause anchor") {
			t.Fatalf("detail %q", got.Detail)
		}
		if Evaluate(in).Outcome == OutcomePass && status == StatusFail {
			t.Fatalf("anchor %q PASSed", anchor)
		}
	}
}
