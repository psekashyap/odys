package envelope

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestNoLiveState pins that no Go source in the module can name a LIVE
// state value: LIVE is reserved until a verified live producer exists.
// One exemption, input only: providers.DataStatedLive, declared once in
// internal/providers/statedlive.go, is the data state a live record states.
// It may appear only as an operand of == or != in the two live loaders, so a
// record's stated state can be compared with it but never served, stored or
// passed on (those loaders serve LIVE_NOT_VERIFIED at most).
func TestNoLiveState(t *testing.T) {
	for _, s := range States {
		if s == "LIVE" {
			t.Fatal("LIVE must not be a v1 state")
		}
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	bad, err := liveStateViolations(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bad {
		t.Error(b)
	}
}

const (
	statedLiveDecl = "internal/providers/statedlive.go"
	statedLiveName = "DataStatedLive"
)

// statedLiveUsers are the only files that may compare with DataStatedLive.
var statedLiveUsers = map[string]bool{"internal/brainplane/liveobs.go": true, "internal/odysrec/liveops.go": true,
	"internal/evalplane/scorecards.go": true}

func liveStateViolations(root string) ([]string, error) {
	live := regexp.MustCompile(`"LIVE"`)
	decl := regexp.MustCompile(`(?m)^const DataStatedLive = "LIVE"$`)
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "web" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		n := len(live.FindAllIndex(b, -1))
		switch {
		case rel == statedLiveDecl:
			if n != 1 || !decl.Match(b) {
				out = append(out, rel+`: its one LIVE literal must be the input-only declaration const DataStatedLive = "LIVE"`)
			}
		case n > 0:
			out = append(out, rel+" names a LIVE state")
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, b, 0)
		if err != nil {
			return err
		}
		out = append(out, statedLiveUses(rel, f)...)

		return nil
	})

	return out, err
}

// statedLiveUses names every use of DataStatedLive in f other than its
// declaration and an == or != operand in a live loader.
func statedLiveUses(rel string, f *ast.File) []string {
	compared := map[ast.Node]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if b, ok := n.(*ast.BinaryExpr); ok && (b.Op == token.EQL || b.Op == token.NEQ) {
			compared[b.X], compared[b.Y] = true, true
		}
		return true
	})
	var out []string
	bad := func(n ast.Node) {
		out = append(out, rel+": "+statedLiveName+" used other than compared (== or !=) in a live loader")
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ValueSpec:
			if rel == statedLiveDecl && len(x.Names) == 1 && x.Names[0].Name == statedLiveName {
				return false
			}
		case *ast.SelectorExpr:
			if x.Sel.Name == statedLiveName {
				if !statedLiveUsers[rel] || !compared[x] {
					bad(x)
				}
				return false
			}
		case *ast.Ident:
			if x.Name == statedLiveName {
				bad(x)
			}
		}
		return true
	})

	return out
}

// The guard still refuses every LIVE literal outside the one declaration and
// every use of the constant other than a comparison in a live loader.
func TestNoLiveStateGuardRefusesEveryOtherUse(t *testing.T) {
	const (
		declOK = "package providers\n\nconst DataStatedLive = \"LIVE\"\n"
		userOK = "package odysrec\n\nfunc ok(s string) bool { return s != providers.DataStatedLive }\n"
	)
	tree := func(files map[string]string) []string {
		root := t.TempDir()
		for rel, src := range files {
			p := filepath.Join(root, filepath.FromSlash(rel))
			_ = os.MkdirAll(filepath.Dir(p), 0o700)
			if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		bad, err := liveStateViolations(root)
		if err != nil {
			t.Fatal(err)
		}
		return bad
	}
	if bad := tree(map[string]string{statedLiveDecl: declOK, "internal/odysrec/liveops.go": userOK}); len(bad) != 0 {
		t.Fatalf("the allowed shape was refused: %v", bad)
	}
	for name, files := range map[string]map[string]string{
		"a literal elsewhere":                 {statedLiveDecl: declOK, "internal/envelope/x.go": "package envelope\n\nconst s = \"LIVE\"\n"},
		"a second literal in the declaration": {statedLiveDecl: declOK + "\nconst other = \"LIVE\"\n"},
		"another declaration":                 {statedLiveDecl: "package providers\n\nconst DataStatedLive = State(\"LIVE\")\n"},
		"served as a state":                   {statedLiveDecl: declOK, "internal/odysrec/liveops.go": "package odysrec\n\nvar s = envelope.State(providers.DataStatedLive)\n"},
		"stored":                              {statedLiveDecl: declOK, "internal/brainplane/liveobs.go": "package brainplane\n\nfunc f() { x := providers.DataStatedLive; _ = x }\n"},
		"compared outside a live loader":      {statedLiveDecl: declOK, "internal/server/x.go": "package server\n\nfunc f(s string) bool { return s == providers.DataStatedLive }\n"},
		"used inside providers":               {statedLiveDecl: declOK + "\nvar copied = DataStatedLive\n"},
	} {
		if bad := tree(files); len(bad) == 0 {
			t.Errorf("%s: not refused", name)
		}
	}
}

func TestOKRejectsValueFreeStates(t *testing.T) {
	for _, s := range []State{StateUnavailable, StateNotImplemented, StateLiveNotVerified} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("OK(%s) did not panic", s)
				}
			}()
			OK(s, Source{}, 1)
		}()
	}
}

func TestValueFreeEnvelopesCarryNoData(t *testing.T) {
	for _, e := range []Envelope{Unavailable("X"), NotImplemented("odys.x.v1"), LiveNotVerified("Y")} {
		if e.Data != nil {
			t.Errorf("%s envelope carries data", e.State)
		}
		if e.Source.Kind != SourceNone {
			t.Errorf("%s envelope claims a source", e.State)
		}
	}
}

func TestOversizedAnswerIsResourceLimit(t *testing.T) {
	old := MaxResponseBytes
	MaxResponseBytes = 1 << 10
	defer func() { MaxResponseBytes = old }()
	rec := httptest.NewRecorder()
	Write(rec, http.StatusOK, OK(StateSynthetic, Source{Kind: "SYNTHETIC_FIXTURE"}, strings.Repeat("x", 4<<10)))
	var e Envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	if e.State != StateUnavailable || e.ReasonCode != ReasonResourceLimit || e.Data != nil || rec.Body.Len() > 1<<10 {
		t.Fatalf("oversized answer: %s", rec.Body)
	}
}
