package release_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoRuntimeBypass inspects the source of the release packages (test
// files excluded): Production is the only exported function returning a
// Policy, nothing exported signs, and no non-test file names the TEST
// policy's constructor. A server therefore has no way, at run time, to
// verify under anything but the production policy, or to mint a release.
func TestNoRuntimeBypass(t *testing.T) {
	for _, dir := range []string{".", "evalbind"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			name := e.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			path := filepath.Join(dir, name)
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			tagged := strings.HasPrefix(string(src), "//go:build odys_testpolicy\n")
			if !tagged && (strings.Contains(string(src), "PolicyForTests") || strings.Contains(string(src), "Policy{environment: EnvTest}")) {
				t.Errorf("%s constructs the TEST policy", path)
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range f.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || !fn.Name.IsExported() {
					continue
				}
				if strings.Contains(fn.Name.Name, "Sign") {
					t.Errorf("%s: exported signing function %s", path, fn.Name.Name)
				}
				if fn.Recv != nil || fn.Type.Results == nil {
					continue
				}
				for _, r := range fn.Type.Results.List {
					if id, ok := r.Type.(*ast.Ident); ok && id.Name == "Policy" && fn.Name.Name != "Production" && !(tagged && fn.Name.Name == "TestOnlyPolicy") {
						t.Errorf("%s: %s returns a Policy", path, fn.Name.Name)
					}
				}
			}
		}
	}
}

// TestTestPolicyConfined: the TEST policy for other packages' tests
// (TestOnlyPolicy) exists only under the odys_testpolicy build tag. No
// non-test source outside testpolicy.go may name the function or the tag,
// and the only script naming the tag is the gate's `go test` step: no
// program is ever built with it. Each server carries a compile guard that
// makes a tagged build fail (TestProductionBinariesExcludeTestPolicy).
func TestTestPolicyConfined(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", "dist", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		scanned := false
		for _, ext := range []string{".go", ".sh", ".ts", ".js", ".mjs", ".cjs", ".json", ".yml", ".yaml", ".proposed", ".service"} {
			scanned = scanned || strings.HasSuffix(name, ext)
		}
		if !scanned {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		s := string(src)
		if !strings.Contains(s, "TestOnlyPolicy") && !strings.Contains(s, "odys_testpolicy") {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		switch {
		case rel == "internal/release/api_test.go", rel == "internal/boundary_test.go": // these tests name them to look for them
		case rel == "internal/release/testpolicy.go":
			if !strings.HasPrefix(s, "//go:build odys_testpolicy\n") {
				t.Errorf("%s lacks its build constraint", rel)
			}
		case rel == "cmd/odys-brain-server/testpolicy_guard.go" || rel == "cmd/odys-eval-server/testpolicy_guard.go" ||
			rel == "cmd/odys-release/testpolicy_guard.go":
			// compile guards: built only with the tag, and then never compile
			if !strings.HasPrefix(s, "//go:build odys_testpolicy\n") || !strings.Contains(s, "var _ = serversAreNeverBuiltWithTheTestPolicyTag") ||
				strings.Contains(s, "TestOnlyPolicy") {
				t.Errorf("%s is not a compile guard", rel)
			}
		case strings.HasSuffix(rel, "_test.go"):
			if strings.Contains(s, "TestOnlyPolicy") && !strings.Contains(strings.SplitN(s, "\n", 2)[0], "odys_testpolicy") {
				t.Errorf("%s uses TestOnlyPolicy without the build tag", rel)
			}
		case rel == "scripts/verify.sh", rel == "scripts/isolation-test.sh":
			// the gate runs tagged tests; the isolation test builds tagged
			// TEST binaries (go test -c) for the real-uid exercise. Neither
			// may name the tag anywhere but on a go test command, so no
			// server binary is ever built with it.
			for _, line := range strings.Split(s, "\n") {
				if strings.Contains(line, "odys_testpolicy") && !strings.Contains(line, "go test") {
					t.Errorf("%s names the tag outside a go test command: %s", rel, line)
				}
			}
		default:
			t.Errorf("%s names the TEST policy or its build tag", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
