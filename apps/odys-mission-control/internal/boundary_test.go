package internal_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

const module = "github.com/psekashyap/odys/apps/odys-mission-control"

func deps(t *testing.T, pkg string) []string {
	t.Helper()
	out, err := exec.Command("go", "list", "-deps", pkg).Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v", pkg, err)
	}

	return strings.Fields(string(out))
}

// TestBrainServerImportBoundary: the Brain server binary cannot contain
// evaluator code, session keys or synthetic generators, and only its main
// package may start a process: the approvals CLI of approve/deny
// (cmd/odys-brain-server/approvalwriter.go).
func TestBrainServerImportBoundary(t *testing.T) {
	for _, d := range deps(t, module+"/cmd/odys-brain-server") {
		for _, banned := range []string{"/internal/evalplane", "/internal/evalserve", "/internal/authz", "/internal/synth", "/internal/families", "/internal/testkit",
			"/internal/arenafmt", "/internal/archive", "/internal/oracle", "/internal/science", "/internal/export", "/internal/approval",
			"/internal/release/evalbind", "/internal/factoryeval", "klauspost/compress"} {
			if strings.HasSuffix(d, banned) || strings.Contains(d, banned+"/") {
				t.Errorf("brain server depends on %s", d)
			}
		}
	}
	out, err := exec.Command("go", "list", "-deps", "-f", `{{.ImportPath}}{{range .Imports}} {{.}}{{end}}`, module+"/cmd/odys-brain-server").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(line)
		for _, imp := range f[1:] {
			if imp == "os/exec" && f[0] != module+"/cmd/odys-brain-server" {
				t.Errorf("%s can execute processes in the brain server", f[0])
			}
		}
	}
	// sentinel (Phase H): the FACTORY_V2_EPISODE evaluator reader exists and
	// is linked by the evaluator server, so its absence above is meaningful
	found := false
	for _, d := range deps(t, module+"/cmd/odys-eval-server") {
		found = found || strings.HasSuffix(d, "/internal/factoryeval")
	}
	if !found {
		t.Error("sentinel: the evaluator server does not link internal/factoryeval")
	}
}

// TestProvidersIsolatedFromEvaluator: the future-Brain provider seam never
// depends on evaluator code, truth parsers, sessions or approvals, so
// evaluator-scored results cannot flow into Brain inference.
func TestProvidersIsolatedFromEvaluator(t *testing.T) {
	for _, d := range deps(t, module+"/internal/providers") {
		for _, banned := range []string{"/internal/evalplane", "/internal/evalserve", "/internal/authz", "/internal/approval", "/internal/science", "/internal/archive",
			"/internal/arenafmt", "/internal/export", "/internal/oracle", "/internal/synth"} {
			if strings.HasSuffix(d, banned) {
				t.Errorf("providers depends on %s", d)
			}
		}
	}
}

// TestODYSRecordReaderIsolated: the ODYS record reader, which the Brain
// server links, depends on no evaluator code, truth parser, session,
// approval or process execution (it reaches net/http only through the
// Brain plane's own package), so evaluator records can never be parsed
// into the Brain plane.
func TestODYSRecordReaderIsolated(t *testing.T) {
	for _, d := range deps(t, module+"/internal/odysrec") {
		for _, banned := range []string{"/internal/evalplane", "/internal/evalserve", "/internal/authz", "/internal/approval", "/internal/science", "/internal/archive",
			"/internal/arenafmt", "/internal/export", "/internal/oracle", "/internal/synth", "/internal/families", "/internal/testkit",
			"/internal/release/evalbind", "/internal/factoryeval", "klauspost/compress"} {
			if strings.HasSuffix(d, banned) || strings.Contains(d, banned+"/") {
				t.Errorf("odysrec depends on %s", d)
			}
		}
		if d == "os/exec" {
			t.Errorf("odysrec depends on %s", d)
		}
	}
}

// TestReleaseLibraryIsolated: the release verifier, which the Brain server
// will use, depends on no evaluator code, evidence parser, session,
// approval or process execution, and never on the evaluator-only binding
// package (which may depend on it, not the reverse).
func TestReleaseLibraryIsolated(t *testing.T) {
	for _, d := range deps(t, module+"/internal/release") {
		for _, banned := range []string{"/internal/evalplane", "/internal/evalserve", "/internal/authz", "/internal/approval", "/internal/science", "/internal/archive",
			"/internal/arenafmt", "/internal/export", "/internal/oracle", "/internal/synth", "/internal/families", "/internal/testkit",
			"/internal/release/evalbind", "/internal/factoryeval", "klauspost/compress"} {
			if strings.HasSuffix(d, banned) {
				t.Errorf("release depends on %s", d)
			}
		}
		if d == "os/exec" || d == "net/http" {
			t.Errorf("release depends on %s", d)
		}
	}
}

// TestTrustConfigIsolated: the deployment-configuration verifier, which
// the Brain server will use, depends on no evaluator code or data, never
// on the evaluator-only binding package, and cannot execute processes.
func TestTrustConfigIsolated(t *testing.T) {
	for _, d := range deps(t, module+"/internal/trustconfig") {
		for _, banned := range []string{"/internal/evalplane", "/internal/evalserve", "/internal/authz", "/internal/approval", "/internal/science", "/internal/archive",
			"/internal/arenafmt", "/internal/export", "/internal/oracle", "/internal/synth", "/internal/families", "/internal/testkit",
			"/internal/release/evalbind", "/internal/factoryeval", "klauspost/compress"} {
			if strings.HasSuffix(d, banned) {
				t.Errorf("trustconfig depends on %s", d)
			}
		}
		if d == "os/exec" || d == "net/http" {
			t.Errorf("trustconfig depends on %s", d)
		}
	}
}

// TestBrainServeIsolated: the Brain server's release enforcement and its
// web snapshot depend on no evaluator code or data, never on the
// evaluator-only binding package, and cannot execute processes.
func TestBrainServeIsolated(t *testing.T) {
	for _, pkg := range []string{"/internal/brainserve", "/internal/safefs", "/internal/releasegate"} {
		for _, d := range deps(t, module+pkg) {
			for _, banned := range []string{"/internal/evalplane", "/internal/evalserve", "/internal/authz", "/internal/approval", "/internal/science", "/internal/archive",
				"/internal/arenafmt", "/internal/export", "/internal/oracle", "/internal/synth", "/internal/families", "/internal/testkit",
				"/internal/release/evalbind", "/internal/factoryeval", "klauspost/compress"} {
				if strings.HasSuffix(d, banned) || strings.Contains(d, banned+"/") {
					t.Errorf("%s depends on %s", pkg, d)
				}
			}
			if d == "os/exec" {
				t.Errorf("%s can execute processes", pkg)
			}
		}
	}
}

// TestBrainServeNamesNoEvaluatorData: brainserve opens only the brain
// partition and loads the deployment for the Brain role; it never names
// the evaluator partition, the evaluator role or the evaluator-only
// trust files.
func TestBrainServeNamesNoEvaluatorData(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("brainserve", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no brainserve sources: %v", err)
	}
	gate, err := filepath.Glob(filepath.Join("releasegate", "*.go"))
	if err != nil || len(gate) == 0 {
		t.Fatalf("no releasegate sources: %v", err)
	}
	files = append(files, gate...)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, banned := range []string{`"evaluator"`, "RoleEvaluator", "ReadPinned", "PinnedApprovalAnchor", "PinnedEvaluatorBinding", "evalbind"} {
			if strings.Contains(string(b), banned) {
				t.Errorf("%s names %s", f, banned)
			}
		}
		if !strings.Contains(string(b), "trustconfig.RoleBrain") && strings.Contains(string(b), "trustconfig.Load(") {
			t.Errorf("%s loads the deployment for a role other than the Brain", f)
		}
	}
}

// TestEvalServeIsolated: the evaluator server's release enforcement may use
// evaluator code, but never the synthetic generators or test kit, and
// cannot execute processes.
func TestEvalServeIsolated(t *testing.T) {
	for _, d := range deps(t, module+"/internal/evalserve") {
		for _, banned := range []string{"/internal/synth", "/internal/testkit", "/internal/export", "/internal/oracle", "/internal/archive", "klauspost/compress"} {
			if strings.HasSuffix(d, banned) || strings.Contains(d, banned+"/") {
				t.Errorf("evalserve depends on %s", d)
			}
		}
		if d == "os/exec" {
			t.Error("evalserve can execute processes")
		}
	}
}

// TestEvalServeUsesEvaluatorRole: every deployment load in evalserve is for
// the evaluator role, never the Brain's.
func TestEvalServeUsesEvaluatorRole(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("evalserve", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no evalserve sources: %v", err)
	}
	loads := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		if strings.Contains(src, "RoleBrain") {
			t.Errorf("%s names the Brain role", f)
		}
		n := strings.Count(src, "trustconfig.Load(")
		loads += n
		if n > 0 && strings.Count(src, "trustconfig.RoleEvaluator") < n {
			t.Errorf("%s loads the deployment without naming the evaluator role every time", f)
		}
	}
	if loads == 0 {
		t.Fatal("evalserve never loads a deployment")
	}
}

// TestProductionBinariesExcludeTestPolicy: both servers, built as the
// scripts build them, carry no odys_testpolicy build setting and no
// TestOnlyPolicy symbol; and building either with the tag fails (the
// compile guard), so TEST authority can never be linked into a server.
func TestProductionBinariesExcludeTestPolicy(t *testing.T) {
	out := t.TempDir()
	root := testkit.ModuleRoot()
	for _, cmd := range []string{"odys-brain-server", "odys-eval-server", "odys-release"} {
		bin := filepath.Join(out, cmd)
		build := exec.Command("go", "build", "-trimpath", "-o", bin, "./cmd/"+cmd)
		build.Dir = root
		if b, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", cmd, err, b)
		}
		info, err := exec.Command("go", "version", "-m", bin).Output()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(info), "odys_testpolicy") || !strings.Contains(string(info), "path\t"+module+"/cmd/"+cmd) {
			t.Errorf("%s build settings:\n%s", cmd, info)
		}
		syms, err := exec.Command("go", "tool", "nm", bin).Output()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(syms), "TestOnlyPolicy") || !strings.Contains(string(syms), "release.Production") {
			t.Errorf("%s: TestOnlyPolicy linked, or release.Production missing", cmd)
		}
		tagged := exec.Command("go", "build", "-tags", "odys_testpolicy", "-o", bin+"-tagged", "./cmd/"+cmd)
		tagged.Dir = root
		b, err := tagged.CombinedOutput()
		if err == nil || !strings.Contains(string(b), "serversAreNeverBuiltWithTheTestPolicyTag") {
			t.Errorf("%s builds with -tags odys_testpolicy (err %v):\n%s", cmd, err, b)
		}
	}
}

// TestNoKubernetesClient: no server or tool binary can talk to Kubernetes
// or execute processes, and no production binary (the exporter included)
// links fixture code (synth, testkit).
func TestNoKubernetesClient(t *testing.T) {
	for _, cmd := range []string{"odys-brain-server", "odys-eval-server", "odys-release", "odys-export", "odys-approve", "odys-local-tls-proxy"} {
		for _, d := range deps(t, module+"/cmd/"+cmd) {
			if strings.HasPrefix(d, "k8s.io/") || strings.Contains(d, "client-go") {
				t.Errorf("%s depends on %s", cmd, d)
			}
			// the exporter runs the pinned oracle, from a private copy; the brain server's main package runs the
			// approvals CLI of approve/deny (TestBrainServerImportBoundary keeps it there)
			if d == "os/exec" && cmd != "odys-export" && cmd != "odys-brain-server" {
				t.Errorf("%s depends on %s", cmd, d)
			}
			if strings.HasSuffix(d, "/internal/synth") || strings.HasSuffix(d, "/internal/testkit") {
				t.Errorf("%s links fixture code %s", cmd, d)
			}
		}
	}
}

// TestLocalTLSIsolated: the loopback TLS front (the local replay's only
// TLS terminator) and its binary are standard library plus the front
// itself: no server, evaluator, release or fixture code, no process
// execution, so it can neither read nor vouch for anything the servers
// decide.
func TestLocalTLSIsolated(t *testing.T) {
	for _, pkg := range []string{module + "/internal/localtls", module + "/cmd/odys-local-tls-proxy"} {
		for _, d := range deps(t, pkg) {
			if d == "os/exec" {
				t.Errorf("%s can execute processes", pkg)
			}
			if strings.Contains(d, ".") && !strings.HasPrefix(d, "vendor/") && // the standard library's own vendored x/ packages
				!strings.HasPrefix(d, module+"/internal/localtls") && !strings.HasPrefix(d, module+"/cmd/odys-local-tls-proxy") {
				t.Errorf("%s depends on %s (standard library and localtls only)", pkg, d)
			}
		}
	}
}

// TestEvidenceBridgeIsolated: the Brain-safe evidence adapter is standard
// library only. It imports nothing of this module (no exporter, verifier,
// evaluator, release or fixture code) and cannot execute processes, so it
// can read the released Brain API and nothing else.
func TestEvidenceBridgeIsolated(t *testing.T) {
	pkg := module + "/internal/evidencebridge"
	for _, d := range deps(t, pkg) {
		if d == "os/exec" {
			t.Errorf("%s can execute processes", pkg)
		}
		if strings.Contains(d, ".") && !strings.HasPrefix(d, "vendor/") && d != pkg {
			t.Errorf("%s depends on %s (standard library only)", pkg, d)
		}
	}
}

// TestSandboxGateIsolated: the sandbox policy is pure: standard library
// only, no network, no process execution, no module import, so a permit can
// never reach anything.
func TestSandboxGateIsolated(t *testing.T) {
	pkg := module + "/internal/sandboxgate"
	for _, d := range deps(t, pkg) {
		switch {
		case d == "os/exec" || d == "net/http" || d == "net" || d == "os" || strings.HasPrefix(d, "k8s.io/"):
			t.Errorf("%s depends on %s", pkg, d)
		case strings.Contains(d, ".") && !strings.HasPrefix(d, "vendor/") && d != pkg:
			t.Errorf("%s depends on %s (standard library only)", pkg, d)
		}
	}
	// and no binary links either package: nothing serves or acts on them (v1 wires no producer)
	for _, cmd := range []string{"odys-brain-server", "odys-eval-server", "odys-release", "odys-export", "odys-approve", "odys-local-tls-proxy"} {
		for _, d := range deps(t, module+"/cmd/"+cmd) {
			if d == module+"/internal/evidencebridge" || d == module+"/internal/sandboxgate" {
				t.Errorf("%s links %s", cmd, d)
			}
		}
	}
}

// TestBrainDTOsAreClosed: Brain response types carry no any, map or raw
// JSON, so no unnamed field can ever be serialized to the Brain plane.
func TestBrainDTOsAreClosed(t *testing.T) {
	roots := []any{brainplane.Episode{}, brainplane.Topology{}, brainplane.Health{}, brainplane.Quality{}, brainplane.Summary{},
		brainplane.EpisodeList{}, brainplane.SeriesPage{}, brainplane.LogPage{}, brainplane.SpanPage{}}
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type, string)
	walk = func(tp reflect.Type, path string) {
		if seen[tp] {
			return
		}
		seen[tp] = true
		switch tp.Kind() {
		case reflect.Interface, reflect.Map, reflect.Func, reflect.Chan, reflect.UnsafePointer:
			t.Errorf("%s has open type %s", path, tp)
		case reflect.Pointer, reflect.Slice, reflect.Array:
			if tp.Elem().Kind() == reflect.Uint8 {
				t.Errorf("%s holds raw bytes", path)
			}
			walk(tp.Elem(), path+"[]")
		case reflect.Struct:
			for i := 0; i < tp.NumField(); i++ {
				f := tp.Field(i)
				if !f.IsExported() || f.Anonymous {
					t.Errorf("%s.%s is unexported or embedded", path, f.Name)
				}
				if f.Tag.Get("json") == "" {
					t.Errorf("%s.%s has no json tag", path, f.Name)
				}
				walk(f.Type, path+"."+f.Name)
			}
		}
	}
	for _, r := range roots {
		walk(reflect.TypeOf(r), reflect.TypeOf(r).Name())
	}
}
