package internal_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestProposedCIMatchesGate keeps the inert proposed workflow honest: it
// must run the real gate (scripts/verify.sh) as root so the uid-separation
// test executes, must not accept a skipped isolation test, must use the
// toolchains the app pins, and must not be installed under .github/.
func TestProposedCIMatchesGate(t *testing.T) {
	root := testkit.ModuleRoot()
	ci, err := os.ReadFile(filepath.Join(root, "ci-proposed", "odys-ci.yml.proposed"))
	if err != nil {
		t.Fatal(err)
	}
	y := string(ci)
	runs := regexp.MustCompile(`(?m)^\s*- run: (.*)$`).FindAllStringSubmatch(y, -1)
	var gate []string
	for _, r := range runs {
		if strings.Contains(r[1], "verify.sh") {
			gate = append(gate, r[1])
		}
	}
	if len(gate) != 1 || !strings.HasPrefix(gate[0], "sudo ") || !strings.HasSuffix(strings.TrimSpace(gate[0]), "scripts/verify.sh") {
		t.Fatalf("the proposed workflow must run scripts/verify.sh once, as root, with no flags: %v", gate)
	}
	for _, banned := range []string{"ODYS_ALLOW_ISOLATION_SKIP", "--no-e2e", "continue-on-error", "|| true"} {
		if strings.Contains(y, banned) {
			t.Errorf("the proposed workflow may not weaken the gate (%s)", banned)
		}
	}
	if !strings.Contains(y, "paths: ['apps/odys-mission-control/**']") {
		t.Error("the proposed workflow must be path-filtered to the app")
	}
	gomod, _ := os.ReadFile(filepath.Join(root, "go.mod"))
	goVer := regexp.MustCompile(`(?m)^go ([0-9]+\.[0-9]+)`).FindStringSubmatch(string(gomod))
	if goVer == nil || !strings.Contains(y, "go-version: '"+goVer[1]+".x'") {
		t.Errorf("go-version does not match go.mod %v", goVer)
	}
	nvm, _ := os.ReadFile(filepath.Join(root, "web", ".nvmrc"))
	if major := strings.TrimSpace(string(nvm)); !strings.Contains(y, "node-version: '"+major+".x'") {
		t.Errorf("node-version does not match web/.nvmrc %s", major)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "verify.sh")); err != nil {
		t.Fatal(err)
	}
	// the gate still runs every check the workflow relies on
	vs, _ := os.ReadFile(filepath.Join(root, "scripts", "verify.sh"))
	for _, step := range []string{"go test -race", "isolation-test.sh", "isolation-cleanup-test.sh", "dev-state-test.sh", "serve-latency", "build-oracle.sh", "ODYS_REQUIRE_ORACLE=1", "playwright test", "exit 4",
		"-tags odys_testpolicy ./internal/release/... ./internal/trustconfig/... ./internal/brainserve/... ./internal/releasegate/... ./internal/evalserve/... ./internal/evalplane/... ./internal/releasedemo/..."} {
		if !strings.Contains(string(vs), step) {
			t.Errorf("verify.sh no longer runs %q", step)
		}
	}
	// inert: not installed as a workflow (operator decision U-3)
	if _, err := os.Stat(filepath.Join(root, "..", "..", ".github", "workflows", "odys-ci.yml")); err == nil {
		t.Error(".github/workflows/odys-ci.yml exists; the ODYS workflow must stay proposed until the operator decides")
	}
}
