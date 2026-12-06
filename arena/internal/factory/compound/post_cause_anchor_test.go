package compound

import (
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/quiescence"
)

// Release candidate v10, review E4V9 MINOR-7: q01c's anchored member
// exception is DC-1's (EFFECT_END only); it recognises the E4 v11
// post-cause anchor and fails closed, and a scenario_version 11 manifest is
// not the DC-1 identity at all.
func TestQ01CRefusesThePostCauseAnchor(t *testing.T) {
	f := newFixture(t)
	f.editManifest = func(m map[string]any) { faultMap(m, 1)["recovery_anchor"] = quiescence.RecoveryAnchorAfterCauseRemoval }
	v := Evaluate(f.inputs(f.build()))
	if v.Outcome == OutcomePass {
		t.Fatal("a post-cause anchored member PASSed")
	}
	c := check(v, "Q01C-RECOVERY-B")
	if c.Status != StatusFail || !strings.Contains(c.Detail, `C2 recovery anchor "AFTER_CAUSE_REMOVAL" (the E4 v11 post-cause anchor`) {
		t.Fatalf("Q01C-RECOVERY-B %s %q", c.Status, c.Detail)
	}

	g := newFixture(t)
	g.editManifest = func(m map[string]any) { m["scenario_version"] = 11 }
	v = Evaluate(g.inputs(g.build()))
	if v.Outcome == OutcomePass {
		t.Fatal("a scenario_version 11 manifest PASSed as DC-1")
	}
	if c := check(v, "Q01C-ID"); c.Status != StatusFail || !strings.Contains(c.Detail, "version 11 is not the DC-1 harness identity") {
		t.Fatalf("Q01C-ID %s %q", c.Status, c.Detail)
	}
}
