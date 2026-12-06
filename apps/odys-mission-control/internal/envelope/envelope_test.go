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

// TestLiveStateOnlyFromLiveProducers pins who may serve LIVE. The state is
// declared once (envelope.StateLive) and served only through envelope.Live,
// which only the verified live producers call: internal/brainplane/approvals.go
// reads the connector's hash-chained journal and the approval records when the
// request arrives and verifies them itself, and internal/brainplane/approvaldecisions.go
// serves a decision it has just recorded only as it reads it back through that
// same verified loader. No other Go source may name a LIVE
// value. One more exemption, input only: providers.DataStatedLive, declared
// once in internal/providers/statedlive.go, is the data state a live record
// states. It may appear only as an operand of == or != in the two live
// loaders, so a record's stated state can be compared with it but never
// served, stored or passed on (those loaders serve LIVE_NOT_VERIFIED at most:
// a record that says it is live is not a verified live producer).
func TestLiveStateOnlyFromLiveProducers(t *testing.T) {
	found := false
	for _, s := range States {
		found = found || s == StateLive
	}
	if !found || StateLive != "LIVE" {
		t.Fatal("LIVE must be in the closed state set")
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

func TestLiveRequiresData(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Live(nil) did not panic")
		}
	}()
	e := Live(Source{Kind: SourceLiveJournal}, map[string]int{"n": 1})
	if e.State != StateLive || e.Data == nil {
		t.Fatalf("Live answer: %+v", e)
	}
	Live(Source{Kind: SourceLiveJournal}, nil)
}

const (
	statedLiveDecl = "internal/providers/statedlive.go"
	statedLiveName = "DataStatedLive"
	envelopeDecl   = "internal/envelope/envelope.go"
)

// statedLiveUsers are the only files that may compare with DataStatedLive.
var statedLiveUsers = map[string]bool{"internal/brainplane/liveobs.go": true, "internal/odysrec/liveops.go": true,
	"internal/evalplane/scorecards.go": true, "internal/odysrec/selftelemetry.go": true}

// liveProducers are the only files that may serve LIVE (envelope.Live,
// envelope.StateLive).
var liveProducers = map[string]bool{
	"internal/brainplane/approvals.go": true,
	// serves only the decision it reads back through the same verified loader (Approvals)
	"internal/brainplane/approvaldecisions.go": true,
}

func liveStateViolations(root string) ([]string, error) {
	live := regexp.MustCompile(`"LIVE"`)
	decl := regexp.MustCompile(`(?m)^const DataStatedLive = "LIVE"$`)
	stateDecl := regexp.MustCompile(`(?m)^\s*StateLive\s+State = "LIVE"$`)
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
		case rel == envelopeDecl:
			if n != 1 || !stateDecl.Match(b) {
				out = append(out, rel+`: its one LIVE literal must be the declaration StateLive State = "LIVE"`)
			}
		case n > 0:
			out = append(out, rel+" names a LIVE state")
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, b, 0)
		if err != nil {
			return err
		}
		out = append(out, statedLiveUses(rel, f)...)
		out = append(out, liveServes(rel, f)...)

		return nil
	})

	return out, err
}

// liveServes names every use of envelope.Live or envelope.StateLive outside
// the live producers (and, inside package envelope, outside envelope.go).
func liveServes(rel string, f *ast.File) []string {
	var out []string
	inEnvelope := strings.HasPrefix(rel, "internal/envelope/")
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && id.Name == "envelope" && (x.Sel.Name == "Live" || x.Sel.Name == "StateLive") && !liveProducers[rel] {
				out = append(out, rel+": serves LIVE (envelope."+x.Sel.Name+") but is not a verified live producer")
			}
			return false
		case *ast.Ident:
			if inEnvelope && rel != envelopeDecl && (x.Name == "Live" || x.Name == "StateLive") {
				out = append(out, rel+": names "+x.Name+" outside its declaration")
			}
		}
		return true
	})

	return out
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

// The guard refuses every LIVE literal outside the two declarations, every
// use of the stated-live constant other than a comparison in a live loader,
// and every LIVE answer outside the verified live producers.
func TestLiveStateGuardRefusesEveryOtherUse(t *testing.T) {
	const (
		declOK     = "package providers\n\nconst DataStatedLive = \"LIVE\"\n"
		userOK     = "package odysrec\n\nfunc ok(s string) bool { return s != providers.DataStatedLive }\n"
		envOK      = "package envelope\n\nconst (\n\tStateLive State = \"LIVE\"\n)\n\nfunc Live() Envelope { return Envelope{State: StateLive} }\n"
		producerOK = "package brainplane\n\nfunc f() { envelope.Write(w, 200, envelope.Live(src, data)) }\n"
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
	if bad := tree(map[string]string{statedLiveDecl: declOK, "internal/odysrec/liveops.go": userOK, envelopeDecl: envOK,
		"internal/brainplane/approvals.go": producerOK}); len(bad) != 0 {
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
		"Live served elsewhere":               {envelopeDecl: envOK, "internal/odysrec/liveops.go": "package odysrec\n\nvar e = envelope.Live(src, 1)\n"},
		"StateLive named elsewhere":           {envelopeDecl: envOK, "internal/server/x.go": "package server\n\nvar s = envelope.StateLive\n"},
		"a second LIVE in envelope.go":        {envelopeDecl: envOK + "\nconst other State = \"LIVE\"\n"},
		"LIVE named in another envelope file": {envelopeDecl: envOK, "internal/envelope/x.go": "package envelope\n\nvar s = StateLive\n"},
		"a stated-live record served LIVE":    {statedLiveDecl: declOK, envelopeDecl: envOK, "internal/brainplane/liveobs.go": "package brainplane\n\nfunc f() { envelope.Live(src, 1) }\n"},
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
