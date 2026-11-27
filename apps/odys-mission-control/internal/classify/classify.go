// Package classify applies CLASSIFICATION.json: the default-deny rule set
// that decides, for every source path the exporter meets, whether it may
// reach the Brain partition (BRAIN), only the evaluator partition (EVAL), is
// an archive opened member by member (CONTAINER), or is never copied
// (EXCLUDED). A path no rule matches is an error, never a default.
//
// A FACTORY_V2_EPISODE export (Phase H) adds three namespaces: factory: (a
// path under the isolated copy of one sealed Factory V2 episode directory),
// odys: (a path under the copy of that episode's ODYS record directory) and
// pack: (a path under the copy of the evidence pack). It adds one class,
// BRAIN_DERIVED: a file that may reach the Brain partition only after the
// exporter has re-verified it (odysrec: schema, rules, seal, binding to the
// episode's BrainView digest, evaluator-shape refusal; or, for the pack's
// view, byte identity with the one BRAIN archive member) and the pre-seal
// truth-token scan found nothing. BRAIN_DERIVED is allowed only in the odys:
// and pack: namespaces.
//
// BRAIN rules (SI3 decision 3, dual-cadence): at most two, each naming one
// distinct exact archive member of BrainMembers, and brain/brainview.json
// is always one of them. Before dual-cadence exactly one BRAIN rule existed;
// the only addition is the BRAIN_5S member brain/brainview-5s.json, which
// arena classes BRAIN. Default-deny is unchanged.
package classify

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
)

// Schema identifies the rule file.
const Schema = "odys.classification.v1"

// Class of a source path.
type Class string

const (
	Brain     Class = "BRAIN"
	Eval      Class = "EVAL"
	Container Class = "CONTAINER"
	Excluded  Class = "EXCLUDED"
	// BrainDerived is a Brain-plane file re-verified at export before it
	// may enter the Brain partition (odys: and pack: namespaces only).
	BrainDerived Class = "BRAIN_DERIVED"
)

// namespaces are the source namespaces a rule may name.
var namespaces = map[string]bool{"archive": true, "case": true, "record": true, "factory": true, "odys": true, "pack": true}

// BrainMembers is the closed set of archive members a BRAIN rule may name:
// the arena member table's BRAIN class (internal/arenafmt.MemberTable,
// cross-checked by TestBrainMembersAreArenaBrainClass). The first is
// required.
var BrainMembers = []string{"brain/brainview.json", "brain/brainview-5s.json"}

// ErrUnclassified reports a path that matches no rule (default-deny).
var ErrUnclassified = errors.New("classify: unclassified path (default-deny)")

// Rule is one ordered rule.
type Rule struct {
	Pattern string `json:"pattern"`
	Class   Class  `json:"class"`
	Why     string `json:"why"`
}

// Set is a loaded, validated rule file.
type Set struct {
	Schema  string `json:"schema"`
	Default string `json:"default"`
	Note    string `json:"note"`
	Rules   []Rule `json:"rules"`
}

// Load reads and validates a rule file.
func Load(file string) (*Set, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var s Set
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("classify: %w", err)
	}
	if s.Schema != Schema || s.Default != "DENY" {
		return nil, errors.New("classify: schema/default")
	}
	brainRules := map[string]bool{}
	for _, r := range s.Rules {
		switch r.Class {
		case Brain:
		case Eval, Container, Excluded:
		case BrainDerived:
			if ns, _, _ := strings.Cut(r.Pattern, ":"); ns != "odys" && ns != "pack" {
				return nil, fmt.Errorf("classify: a BRAIN_DERIVED rule must name an odys: or pack: path, not %q", r.Pattern)
			}
		default:
			return nil, fmt.Errorf("classify: rule %q has class %q", r.Pattern, r.Class)
		}
		ns, p, ok := strings.Cut(r.Pattern, ":")
		if !ok || !namespaces[ns] || p == "" || r.Why == "" {
			return nil, fmt.Errorf("classify: malformed rule %q", r.Pattern)
		}
		if r.Class == Brain {
			if ns != "archive" || strings.ContainsAny(p, "*?[") || !brainMember(p) {
				return nil, fmt.Errorf("classify: a BRAIN rule must name one exact BRAIN-class archive member, not %q", r.Pattern)
			}
			if brainRules[p] {
				return nil, fmt.Errorf("classify: duplicate BRAIN rule %q", r.Pattern)
			}
			brainRules[p] = true
		}
	}
	if !brainRules[BrainMembers[0]] || len(brainRules) > len(BrainMembers) {
		return nil, fmt.Errorf("classify: %d BRAIN rules (archive:%s required; at most %d, each a distinct member of %v)", len(brainRules), BrainMembers[0], len(BrainMembers), BrainMembers)
	}

	return &s, nil
}

// Classify returns the class of a namespaced path ("archive:...", "case:...",
// "record:...", "factory:...", "odys:...", "pack:...") and the matching rule.
func (s *Set) Classify(p string) (Class, Rule, error) {
	ns, rel, ok := strings.Cut(p, ":")
	if !ok || rel == "" || strings.Contains(rel, "..") || strings.HasPrefix(rel, "/") {
		return "", Rule{}, fmt.Errorf("%w: %q", ErrUnclassified, p)
	}
	for _, r := range s.Rules {
		rns, pat, _ := strings.Cut(r.Pattern, ":")
		if rns == ns && match(strings.Split(pat, "/"), strings.Split(rel, "/")) {
			return r.Class, r, nil
		}
	}

	return "", Rule{}, fmt.Errorf("%w: %q", ErrUnclassified, p)
}

func brainMember(p string) bool {
	for _, m := range BrainMembers {
		if p == m {
			return true
		}
	}

	return false
}

// match is segment glob matching where "**" spans zero or more segments.
func match(pat, segs []string) bool {
	if len(pat) == 0 {
		return len(segs) == 0
	}
	if pat[0] == "**" {
		for i := 0; i <= len(segs); i++ {
			if match(pat[1:], segs[i:]) {
				return true
			}
		}

		return false
	}
	if len(segs) == 0 {
		return false
	}
	ok, err := path.Match(pat[0], segs[0])
	if err != nil || !ok {
		return false
	}

	return match(pat[1:], segs[1:])
}
