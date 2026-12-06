package compound

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/dc1"
)

// C14 integration: the sealed compound_proof.rule is dc1.TopologyRule (the
// go lane's ProveDependent); q01c must accept exactly that name, so that a
// valid proof is never refused and any other rule is.
func TestQ01CDependencyRuleIsTheGoLanePairRule(t *testing.T) {
	if DependencyRule != dc1.TopologyRule {
		t.Fatalf("q01c DependencyRule %q is not dc1.TopologyRule %q", DependencyRule, dc1.TopologyRule)
	}
	f := newFixture(t)
	in := f.inputs(f.build())
	in.Dependency.Rule = dc1.TopologyRule
	if c := check(Evaluate(in), "Q01C-TOPOLOGY"); c.Status != StatusPass {
		t.Fatalf("a proof under dc1.TopologyRule: TOPOLOGY %s (%s)", c.Status, c.Detail)
	}
}
