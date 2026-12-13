package classify

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/arenafmt"
)

// TestBrainMembersAreArenaBrainClass: the members a BRAIN rule may name are
// exactly the arena member table's BRAIN class, and the raw 5 s record
// (EVALUATOR class) is never one of them.
func TestBrainMembersAreArenaBrainClass(t *testing.T) {
	var arena []string
	for name, spec := range arenafmt.MemberTable {
		if spec.Class == arenafmt.ClassBrain {
			arena = append(arena, name)
		}
	}
	got := append([]string(nil), BrainMembers...)
	sort.Strings(arena)
	sort.Strings(got)
	if strings.Join(arena, ",") != strings.Join(got, ",") {
		t.Fatalf("BrainMembers %v, arena BRAIN class %v", got, arena)
	}
	if spec := arenafmt.MemberTable[arenafmt.EntryObsBrainMetrics5s]; spec.Class != arenafmt.ClassEvaluator {
		t.Fatalf("raw 5 s record class %s", spec.Class)
	}
}

// TestBrainRuleInvariant: the changed invariant. brain/brainview.json is
// required; at most the two BRAIN-class members, each once; never a glob,
// another namespace, an EVALUATOR member or an unknown name.
func TestBrainRuleInvariant(t *testing.T) {
	head := `{"schema":"odys.classification.v1","default":"DENY","note":"n","rules":[`
	rule := func(p, c string) string { return `{"pattern":"` + p + `","class":"` + c + `","why":"w"}` }
	for name, tc := range map[string]struct {
		rules []string
		ok    bool
	}{
		"15 s only (pre dual-cadence)": {[]string{rule("archive:brain/brainview.json", "BRAIN")}, true},
		"both members":                 {[]string{rule("archive:brain/brainview.json", "BRAIN"), rule("archive:brain/brainview-5s.json", "BRAIN")}, true},
		"5 s only":                     {[]string{rule("archive:brain/brainview-5s.json", "BRAIN")}, false},
		"none":                         {[]string{rule("archive:manifest.json", "EVAL")}, false},
		"duplicate":                    {[]string{rule("archive:brain/brainview.json", "BRAIN"), rule("archive:brain/brainview.json", "BRAIN")}, false},
		"raw 5 s record as BRAIN":      {[]string{rule("archive:brain/brainview.json", "BRAIN"), rule("archive:observation/brain-metrics-5s.json", "BRAIN")}, false},
		"glob":                         {[]string{rule("archive:brain/brainview.json", "BRAIN"), rule("archive:brain/*.json", "BRAIN")}, false},
		"other member":                 {[]string{rule("archive:brain/brainview.json", "BRAIN"), rule("archive:brain/other.json", "BRAIN")}, false},
		"other namespace":              {[]string{rule("archive:brain/brainview.json", "BRAIN"), rule("pack:brain/brainview-5s.json", "BRAIN")}, false},
	} {
		f := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(f, []byte(head+strings.Join(tc.rules, ",")+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(f)
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
