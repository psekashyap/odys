package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
)

// latticeContext returns a scanner holding the bundle views' lattices (used
// only to validate and mask; its counts are the rule's exemptions) and, for
// the proven lattice values of every sealed bundle model record (features
// and scores) that validates under the model-record lattice rule.
func latticeContext(t *testing.T, dir string, tok factoryeval.Tokens, episodeID string) (*factoryeval.Scanner, map[string]bool) {
	t.Helper()
	brain := filepath.Join(dir, "brain")
	var lattices []factoryeval.ViewLattice
	views, _ := filepath.Glob(filepath.Join(brain, "odys", "ep-*.brainview*.json"))
	for _, v := range views {
		b, err := os.ReadFile(v)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		l, err := factoryeval.NewViewLattice(hex.EncodeToString(sum[:]), b)
		if err != nil {
			t.Fatal(err)
		}
		lattices = append(lattices, l)
	}
	m := factoryeval.NewScanner(tok).Context(episodeID, nil).WithModelLattice(lattices...)
	proven := map[string]bool{}
	files, _ := filepath.Glob(filepath.Join(brain, "odys", "records", "models", "*", "*.json"))
	validated := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if v := m.ValidatedLatticeValues(b); v != nil {
			validated++
			for _, x := range v {
				proven[x] = true
			}
		}
	}
	t.Logf("model-lattice context: %d view(s), %d of %d bundle model records validated, %d proven values", len(lattices), validated, len(files), len(proven))

	return m, proven
}

// firstProvenIn returns a proven lattice value that is also a truth token and
// occurs in b (the smallest, for a deterministic control), or "".
func firstProvenIn(b []byte, proven map[string]bool, tok factoryeval.Tokens) string {
	best := ""
	for v := range proven {
		if tokHas(tok, v) && strings.Contains(string(b), v) && (best == "" || v < best) {
			best = v
		}
	}

	return best
}

// tokHas reports whether v is one of the instant tokens (a truth-coincident value).
func tokHas(tok factoryeval.Tokens, v string) bool {
	for _, set := range [][]string{tok.Long, tok.Grid, tok.GridSample} {
		for _, x := range set {
			if x == v {
				return true
			}
		}
	}

	return false
}
