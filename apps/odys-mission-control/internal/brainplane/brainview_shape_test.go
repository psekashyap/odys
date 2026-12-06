package brainplane

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Parity of the release-candidate shape (RC-1..RC-4) with the candidate
// arena code itself: testdata/brainview-shape/MANIFEST.json holds the verdict of
// release-candidate-5s-72427b7 (eb3f29d7) on every view (rc-view-check,
// scripts/build-shape-oracle.sh, gen_brainview_shape.py). Mission Control's streaming
// and whole-view verifiers must reach the same verdict under ShapeRC5S, and
// the 72427b7 rules must keep refusing every candidate-only feature.

type rcCase struct {
	File          string `json:"file"`
	SHA256        string `json:"sha256"`
	OracleVerdict string `json:"oracle_verdict"`
	OracleError   string `json:"oracle_error"`
}

func verdictOf(err error) string {
	switch {
	case err == nil:
		return "VALID"
	case errors.Is(err, ErrArenaViewSchema):
		return "SCHEMA"
	default:
		return "INVALID"
	}
}

func rcCases(t *testing.T) []rcCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "brainview-shape", "MANIFEST.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Cases []rcCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Cases) < 12 {
		t.Fatalf("only %d cases", len(m.Cases))
	}

	return m.Cases
}

func TestRCShapeParityWithCandidate(t *testing.T) {
	valid, invalid := 0, 0
	for _, c := range rcCases(t) {
		t.Run(c.File, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "brainview-shape", c.File))
			if err != nil {
				t.Fatal(err)
			}
			if h := sha256.Sum256(raw); hex.EncodeToString(h[:]) != c.SHA256 {
				t.Fatal("file differs from the manifest: regenerate with gen_brainview_shape.py")
			}
			_, serr := VerifyArenaStreamShape(bytes.NewReader(raw), nil, 0, ShapeRC5S)
			_, werr := DecodeArenaViewShape(raw, ShapeRC5S)
			if verdictOf(serr) != c.OracleVerdict || verdictOf(werr) != c.OracleVerdict {
				t.Fatalf("candidate %s (%s); stream %v; whole %v", c.OracleVerdict, c.OracleError, serr, werr)
			}
			// the frozen rules: only the base view verifies
			_, oerr := VerifyArenaStream(bytes.NewReader(raw), nil, 0)
			_, owerr := DecodeArenaView(raw)
			wantOld := "INVALID"
			if c.File == "base.json" {
				wantOld = "VALID"
			}
			if verdictOf(oerr) != wantOld || verdictOf(owerr) != wantOld {
				t.Fatalf("72427b7 rules: stream %v whole %v, want %s", oerr, owerr, wantOld)
			}
			if c.File != "base.json" && !strings.HasPrefix(c.File, "bad-") && c.OracleVerdict == "VALID" {
				v, err := DecodeArenaViewShape(raw, ShapeRC5S)
				if err != nil || !v.ShapeNeeds() {
					t.Fatalf("a candidate view must need the candidate shape: %v", err)
				}
			}
		})
		if c.OracleVerdict == "VALID" {
			valid++
		} else {
			invalid++
		}
	}
	if valid < 5 || invalid < 8 {
		t.Fatalf("manifest has %d valid and %d invalid views", valid, invalid)
	}
}

// TestRCShapeRealViews compares Mission Control's acceptance rule (72427b7,
// else the candidate shape) with the candidate's verdicts on real views
// outside the repository: set ODYS_RC_PARITY to a file of rc-view-check
// verify lines (the Day 9 candidate fixtures, the old 5 s fixtures, Factory
// views). Skipped without it.
func TestRCShapeRealViews(t *testing.T) {
	p := os.Getenv("ODYS_RC_PARITY")
	if p == "" {
		t.Skip("ODYS_RC_PARITY not set")
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	n := 0
	for sc.Scan() {
		var r struct{ File, SHA256, Verdict, Error string }
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		g, err := os.Open(r.File)
		if err != nil {
			t.Fatal(err)
		}
		sum, oerr := VerifyArenaStream(g, nil, 0)
		g.Close()
		got, shape := verdictOf(oerr), ShapeArena72427b7
		if got != "VALID" {
			g, _ := os.Open(r.File)
			_, rerr := VerifyArenaStreamShape(g, nil, 0, ShapeRC5S)
			g.Close()
			got, shape = verdictOf(rerr), ShapeRC5S
		}
		if sum.SHA256 != r.SHA256 || got != r.Verdict {
			t.Errorf("%s: candidate %s (%s), Mission Control %s under %s", filepath.Base(r.File), r.Verdict, r.Error, got, shape)
		}
		t.Logf("%s: %s %s", filepath.Base(r.File), got, shape)
		n++
	}
	if n == 0 {
		t.Fatal("no views compared")
	}
}
