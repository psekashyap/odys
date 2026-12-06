package liveworld

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// moduleRoot walks up to the directory holding go.mod.
func moduleRoot(t *testing.T) string {
	t.Helper()

	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("cwd: %v", err)
	}
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("go.mod not found")

	return ""
}

// packageImports maps each non-test package directory (relative to the
// module root) to the set of paths it imports.
func packageImports(t *testing.T) map[string]map[string]bool {
	t.Helper()

	root := moduleRoot(t)
	out := map[string]map[string]bool{}
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.Walk(filepath.Join(root, top), func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, perr := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if perr != nil {
				return perr
			}
			rel, _ := filepath.Rel(root, filepath.Dir(path))
			if out[rel] == nil {
				out[rel] = map[string]bool{}
			}
			for _, spec := range file.Imports {
				value, uerr := strconv.Unquote(spec.Path.Value)
				if uerr != nil {
					return uerr
				}
				out[rel][value] = true
			}

			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", top, err)
		}
	}

	return out
}

// TestThereIsExactlyOneProcessExecutionStack pins that nothing outside the
// shared kubectl adapter and this package runs an external process. A second
// kubectl or docker invocation path anywhere else would be a second client
// stack with its own context and auth handling.
func TestThereIsExactlyOneProcessExecutionStack(t *testing.T) {
	t.Parallel()

	allowed := map[string]bool{
		// The shared kubectl exec adapter.
		"internal/kubectl": true,
		// The live-world control plane: the kubectl runners that delegate to
		// internal/kubectl, the docker CLI image inspector and the Kind
		// image-preparation runner.
		"internal/liveworld": true,
	}

	var offenders []string
	for pkg, imports := range packageImports(t) {
		if imports["os/exec"] && !allowed[pkg] {
			offenders = append(offenders, pkg)
		}
	}
	sort.Strings(offenders)
	if len(offenders) != 0 {
		t.Fatalf("packages outside the shared execution stack run processes: %v", offenders)
	}
}

// TestTheLiveEnvironmentOpensNoClientOfItsOwn. The Gate-B Environment must
// reach the cluster only through the live-world control plane and the live
// provider seam: no Kubernetes client, kubectl wrapper, HTTP client, world
// generator, materializer or process execution of its own.
func TestTheLiveEnvironmentOpensNoClientOfItsOwn(t *testing.T) {
	t.Parallel()

	imports := packageImports(t)["internal/liveenv"]
	if len(imports) == 0 {
		t.Fatal("internal/liveenv has no imports; the pin would be vacuous")
	}

	const module = "github.com/psekashyap/odys/arena/"
	banned := []string{
		"os/exec",
		"net/http",
		"net",
		module + "internal/kubectl",
		module + "internal/worldgen",
		module + "internal/materialize",
		module + "internal/destroy",
		module + "internal/readiness",
	}
	for _, path := range banned {
		if imports[path] {
			t.Errorf("internal/liveenv imports %q; it must drive liveworld instead", path)
		}
	}
	if !imports[module+"internal/liveworld"] {
		t.Error("internal/liveenv does not import the live-world control plane")
	}
}

// TestArenaCtlHoldsNoOrchestration. After the extraction the command must be
// process plumbing only: if it regrows deploy, readiness, kubectl or
// collection logic, arena-ctl and the Environment can drift again.
func TestArenaCtlHoldsNoOrchestration(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(moduleRoot(t), "cmd", "arena-ctl")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read arena-ctl: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if len(names) != 1 || names[0] != "main.go" {
		t.Fatalf("cmd/arena-ctl holds %v; it must be main.go only", names)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", raw, 0)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}

	var funcs []string
	ast.Inspect(file, func(n ast.Node) bool {
		if fn, ok := n.(*ast.FuncDecl); ok {
			funcs = append(funcs, fn.Name.Name)
		}

		return true
	})
	if len(funcs) != 1 || funcs[0] != "main" {
		t.Fatalf("cmd/arena-ctl declares %v; it must declare main only", funcs)
	}

	for _, banned := range []string{"kubectl", "readiness", "worldgen", "materialize", "http", "Prometheus"} {
		if strings.Contains(string(raw), banned) {
			t.Errorf("cmd/arena-ctl/main.go mentions %q; orchestration belongs in liveworld", banned)
		}
	}
}

// TestThereIsExactlyOneOfEachCapability pins that the extracted package did
// not gain a parallel implementation of a capability that already had one.
func TestThereIsExactlyOneOfEachCapability(t *testing.T) {
	t.Parallel()

	root := moduleRoot(t)
	counts := map[string]int{}
	wanted := map[string]string{
		"prometheusRangeClient":               "Prometheus range client",
		"deployExecutor":                      "deploy executor",
		"kindRuntimeImagePreparer":            "Kind immutable runtime image preparer",
		"kubectlAsyncQualificationVerifier":   "async qualification verifier",
		"kubectlTrafficQualificationVerifier": "traffic qualification verifier",
		"kubectlEpisodeLogCollector":          "episode log collector",
		"kubectlNamespaceClient":              "namespace destroy client",
		"kubectlPortForwardStarter":           "port-forward starter",
		"execKubectlRunner":                   "kubectl runner",
	}

	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, perr := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if perr != nil {
			return nil
		}
		ast.Inspect(file, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			if _, tracked := wanted[ts.Name.Name]; tracked {
				counts[ts.Name.Name]++
			}

			return true
		})

		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}

	for name, description := range wanted {
		switch counts[name] {
		case 1:
		case 0:
			t.Errorf("the %s (%s) no longer exists", description, name)
		default:
			t.Errorf("there are %d declarations of the %s (%s); there must be exactly one", counts[name], description, name)
		}
	}
}
