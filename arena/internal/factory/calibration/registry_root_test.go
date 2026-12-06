package calibration

// D9-010 (Day 9 A2 Phase 2): the Gate-A attempt registry root is a sealed,
// guarded input, and the registry never treats a deleted entry as fresh
// (H02 / O3D B07). Offline only; every directory is under t.TempDir().

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeHome builds a home directory with the three protected state roots.
func fakeHome(t *testing.T) (RootGuard, string) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "home")
	for _, d := range []string{"arena-day6-state", "arena-day7-state", "arena-day8-state"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	return RootGuard{Home: home}, home
}

func mustRefuse(t *testing.T, root string, g RootGuard) {
	t.Helper()
	if got, err := ResolveRegistryRoot(root, g); !errors.Is(err, ErrRegistryRootRefused) {
		t.Fatalf("root %q accepted (resolved %q, err %v)", root, got, err)
	}
}

func TestD9RegistryRootUnsetFailsClosed(t *testing.T) {
	g, _ := fakeHome(t)
	if _, err := ResolveRegistryRoot("", g); !errors.Is(err, ErrRegistryRootUnset) {
		t.Fatalf("empty root: %v", err)
	}
	p := planFixture(t, "SERVICE_ERROR")
	if _, err := OpenRegistry("", p, build); !errors.Is(err, ErrRegistryRootUnset) {
		t.Fatalf("OpenRegistry(\"\"): %v", err)
	}
	if _, err := OpenRegistryAt(RegistrySpec{AuthoritySHA256: p.AuthoritySHA256}, g, p, build); !errors.Is(err, ErrRegistryRootUnset) {
		t.Fatalf("OpenRegistryAt without root: %v", err)
	}
	// The historical entry point no longer defaults to Day 7 state: it fails
	// closed before probing or qualifying anything.
	probe := func(context.Context, Plan, int) (Baseline, error) { t.Fatal("probe reached"); return Baseline{}, nil }
	qualify := func(context.Context, Plan, int) ([]byte, error) { t.Fatal("qualifier reached"); return nil, nil }
	if _, err := RunLadderOnce(context.Background(), p, build, probe, qualify, testCleaner); !errors.Is(err, ErrRegistryRootUnset) {
		t.Fatalf("RunLadderOnce: %v", err)
	}
	if _, err := RunLadderOnceAt(context.Background(), RegistrySpec{AuthoritySHA256: p.AuthoritySHA256}, g, p, build, probe, qualify, testCleaner); !errors.Is(err, ErrRegistryRootUnset) {
		t.Fatalf("RunLadderOnceAt without root: %v", err)
	}
	if _, err := ResolveRegistryRoot(filepath.Join(t.TempDir(), "reg"), RootGuard{}); !errors.Is(err, ErrRegistryRootRefused) {
		t.Fatalf("guard without home accepted: %v", err)
	}
}

func TestD9RegistryRootRefusesEveryProtectedRoot(t *testing.T) {
	g, home := fakeHome(t)
	for _, d := range []string{"arena-day6-state", "arena-day7-state", "arena-day8-state"} {
		mustRefuse(t, filepath.Join(home, d), g)
		mustRefuse(t, filepath.Join(home, d, "factory-v4-gate-a-attempt-registry-v1"), g)
		mustRefuse(t, filepath.Join(home, d, "new", "deeper"), g)
		// The component is protected wherever it occurs, home or not.
		mustRefuse(t, filepath.Join(t.TempDir(), d, "reg"), g)
	}
	// An ancestor of protected state is never a registry root.
	mustRefuse(t, home, g)
	// Every factory-v4-production-v1* path and the historical registry name.
	for _, c := range []string{"factory-v4-production-v1", "factory-v4-production-v1-authority", "factory-v4-production-v1x", "factory-v4-gate-a-attempt-registry-v1"} {
		mustRefuse(t, filepath.Join(t.TempDir(), c), g)
		mustRefuse(t, filepath.Join(t.TempDir(), c, "reg"), g)
	}
	// Malformed roots.
	for _, r := range []string{"relative/reg", "/", t.TempDir() + "/a/../b", t.TempDir() + "/", t.TempDir() + "//x"} {
		mustRefuse(t, r, g)
	}
	// Additional protected roots.
	extra := t.TempDir()
	g2 := g
	g2.Protected = []string{extra}
	mustRefuse(t, filepath.Join(extra, "reg"), g2)
	mustRefuse(t, extra, g2)
	if _, err := ResolveRegistryRoot(filepath.Join(t.TempDir(), "reg"), RootGuard{Home: home, Protected: []string{"relative"}}); !errors.Is(err, ErrRegistryRootRefused) {
		t.Fatal("relative protected root not refused")
	}
}

func TestD9RegistryRootRefusesProtectedRootsViaSymlinks(t *testing.T) {
	g, home := fakeHome(t)
	base := t.TempDir()

	// 1. A symlink whose target is a protected root.
	link := filepath.Join(base, "innocent")
	if err := os.Symlink(filepath.Join(home, "arena-day7-state"), link); err != nil {
		t.Fatal(err)
	}
	mustRefuse(t, filepath.Join(link, "reg"), g)
	mustRefuse(t, filepath.Join(link, "new", "deeper"), g)

	// 2. The protected root is itself a symlink to an innocently named
	// directory; a registry root inside that directory is refused.
	vault := filepath.Join(base, "vault")
	if err := os.MkdirAll(vault, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(home, "arena-day8-state")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(vault, filepath.Join(home, "arena-day8-state")); err != nil {
		t.Fatal(err)
	}
	mustRefuse(t, filepath.Join(vault, "reg"), g)
	l2 := filepath.Join(base, "l2")
	if err := os.Symlink(vault, l2); err != nil {
		t.Fatal(err)
	}
	mustRefuse(t, filepath.Join(l2, "new", "deeper"), g)

	// 3. A symlinked factory-v4-production-v1 directory.
	prod := filepath.Join(base, "factory-v4-production-v1")
	if err := os.MkdirAll(prod, 0o700); err != nil {
		t.Fatal(err)
	}
	l3 := filepath.Join(base, "l3")
	if err := os.Symlink(prod, l3); err != nil {
		t.Fatal(err)
	}
	mustRefuse(t, filepath.Join(l3, "reg"), g)

	// A refused root creates nothing.
	p := planFixture(t, "SERVICE_ERROR")
	if _, err := OpenRegistryAt(RegistrySpec{Root: filepath.Join(link, "reg"), AuthoritySHA256: p.AuthoritySHA256}, g, p, build); !errors.Is(err, ErrRegistryRootRefused) {
		t.Fatalf("OpenRegistryAt into protected state: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(home, "arena-day7-state", "reg")); !os.IsNotExist(err) {
		t.Fatalf("refused open wrote into protected state: %v", err)
	}
}

func TestD9RegistryRootWithinAndHappyPath(t *testing.T) {
	g, _ := fakeHome(t)
	state := t.TempDir()
	g.Within = state
	mustRefuse(t, filepath.Join(t.TempDir(), "reg"), g)
	mustRefuse(t, state, g)
	root := filepath.Join(state, "gate-a-registry")
	resolved, err := ResolveRegistryRoot(root, g)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := resolveExisting(root); resolved != want {
		t.Fatalf("resolved %q want %q", resolved, want)
	}

	p := planFixture(t, "SERVICE_ERROR")
	if _, err := OpenRegistryAt(RegistrySpec{Root: root, AuthoritySHA256: strings.Repeat("0", 64)}, g, p, build); !errors.Is(err, ErrRegistryRootRefused) {
		t.Fatalf("spec of another authority accepted: %v", err)
	}
	r, err := OpenRegistryAt(RegistrySpec{Root: root, AuthoritySHA256: p.AuthoritySHA256, ExpectHead: &Head{}}, g, p, build)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Append("PLANNED", 0, nil); err != nil {
		t.Fatal(err)
	}
	h := r.Head()
	if h.Sequence != 1 || len(h.SHA256) != 64 {
		t.Fatalf("head %+v", h)
	}
	r.Close()
	// Witnessed reopen.
	r, err = OpenRegistryAt(RegistrySpec{Root: root, AuthoritySHA256: p.AuthoritySHA256, ExpectHead: &h}, g, p, build)
	if err != nil {
		t.Fatal(err)
	}
	if idx, err := r.Next(); err != nil || idx != 0 {
		t.Fatalf("PLANNED-only attempt should resume rung 0: %d %v", idx, err)
	}
	r.Close()
	if _, err := os.Stat(filepath.Join(resolved, p.AuthoritySHA256, p.Family, headFile)); err != nil {
		t.Fatalf("no HEAD file: %v", err)
	}
}

// startedRegistry records PLANNED and STARTED for rung 0 (a consumed attempt)
// and returns the registry root, its family dir and the head.
func startedRegistry(t *testing.T) (string, string, Head, Plan) {
	t.Helper()
	p := planFixture(t, "SERVICE_ERROR")
	root := t.TempDir()
	r, err := OpenRegistry(root, p, build)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"PLANNED", "STARTED"} {
		if err := r.Append(s, 0, nil); err != nil {
			t.Fatal(err)
		}
	}
	dir, h := r.dir, r.Head()
	r.Close()

	return root, dir, h, p
}

func TestD9RegistryDeletedEntryIsNeverFresh(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string){
		// The O3D B07 shape: deleting the trailing STARTED record would
		// otherwise replay as a resumable PLANNED attempt (a retry).
		"last_event_deleted": func(t *testing.T, dir string) { rm(t, filepath.Join(dir, "00000002.event")) },
		"all_events_deleted": func(t *testing.T, dir string) {
			rm(t, filepath.Join(dir, "00000001.event"))
			rm(t, filepath.Join(dir, "00000002.event"))
		},
		"head_deleted":   func(t *testing.T, dir string) { rm(t, filepath.Join(dir, headFile)) },
		"target_deleted": func(t *testing.T, dir string) { rm(t, filepath.Join(dir, "TARGET.json")) },
		"target_and_events_deleted": func(t *testing.T, dir string) {
			rm(t, filepath.Join(dir, "TARGET.json"))
			rm(t, filepath.Join(dir, "00000001.event"))
			rm(t, filepath.Join(dir, "00000002.event"))
		},
		"head_inflated": func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, headFile), []byte(`{"sequence":5,"sha256":"`+strings.Repeat("a", 64)+`"}`), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"head_malformed": func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, headFile), []byte(`{"sequence":2}`), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			root, dir, _, p := startedRegistry(t)
			mut(t, dir)
			if r, err := OpenRegistry(root, p, build); err == nil {
				idx, nerr := r.Next()
				r.Close()
				t.Fatalf("damaged registry opened (next=%d err=%v)", idx, nerr)
			}
		})
	}
}

// Deleting the whole authority/family directory cannot be detected from
// inside it; the external witness (the caller's ledger head) detects it.
func TestD9RegistryWholeDirectoryDeletionNeedsTheWitness(t *testing.T) {
	g, _ := fakeHome(t)
	root, dir, h, p := startedRegistry(t)
	spec := RegistrySpec{Root: root, AuthoritySHA256: p.AuthoritySHA256, ExpectHead: &h}
	r, err := OpenRegistryAt(spec, g, p, build)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if r, err := OpenRegistryAt(spec, g, p, build); err == nil {
		r.Close()
		t.Fatal("deleted registry reopened as fresh despite the witnessed head")
	}
	// Recorded residual: without a witness the deleted directory is fresh.
	r, err = OpenRegistryAt(RegistrySpec{Root: root, AuthoritySHA256: p.AuthoritySHA256}, g, p, build)
	if err != nil {
		t.Fatal(err)
	}
	if r.Head() != (Head{}) {
		t.Fatalf("head %+v", r.Head())
	}
	r.Close()
	// A witness of a non-empty history also refuses a fresh registry that
	// was never recreated with that history.
	if r, err := OpenRegistryAt(spec, g, p, build); err == nil {
		r.Close()
		t.Fatal("fresh registry accepted under a non-empty witness")
	}
}

// A crash between the event write and the head update leaves one durable,
// chained event ahead of HEAD: it is rolled forward and stays consumed.
func TestD9RegistryCrashBeforeHeadUpdateRollsForwardAndStaysConsumed(t *testing.T) {
	root, dir, _, p := startedRegistry(t)
	r, err := OpenRegistry(root, p, build)
	if err != nil {
		t.Fatal(err)
	}
	prev := Head{Sequence: 1, SHA256: r.Events[1].Previous}
	r.Close()
	raw := []byte(`{"sequence":1,"sha256":"` + prev.SHA256 + `"}`)
	if err := os.WriteFile(filepath.Join(dir, headFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err = OpenRegistry(root, p, build)
	if err != nil {
		t.Fatalf("crash window refused: %v", err)
	}
	defer r.Close()
	if got, _ := r.readHead(); got != r.Head() || got.Sequence != 2 {
		t.Fatalf("head not rolled forward: %+v vs %+v", got, r.Head())
	}
	if _, err := r.Next(); err == nil {
		t.Fatal("interrupted STARTED attempt became rerunnable")
	}
}

func rm(t *testing.T, p string) {
	t.Helper()
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
}

// No non-test gatea source names a user home or a historical state root as
// a path.
func TestD9NoCompiledInHistoricalRoot(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				v := lit.Value
				if strings.Contains(v, "/home/") || strings.Contains(v, "arena-day7-state/") || strings.Contains(v, "arena-day8-state/") || strings.Contains(v, "arena-day6-state/") {
					t.Errorf("%s: %s names a historical/home path", fset.Position(lit.Pos()), v)
				}
			}
			return true
		})
	}
}
