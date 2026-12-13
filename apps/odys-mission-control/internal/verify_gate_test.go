package internal_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestVerifyGateRunsEveryCheck: the gate (scripts/verify.sh) still runs every
// check: the race tests, the uid-separation isolation tests and their cleanup,
// the dev-state and latency checks, the shape oracle and the browser suite.
func TestVerifyGateRunsEveryCheck(t *testing.T) {
	root := testkit.ModuleRoot()
	vs, err := os.ReadFile(filepath.Join(root, "scripts", "verify.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"go test -race", "isolation-test.sh", "isolation-cleanup-test.sh", "dev-state-test.sh", "serve-latency", "build-oracle.sh", "ODYS_REQUIRE_ORACLE=1", "playwright test", "exit 4",
		"-tags odys_testpolicy ./internal/release/... ./internal/trustconfig/... ./internal/brainserve/... ./internal/releasegate/... ./internal/evalserve/... ./internal/evalplane/... ./internal/releasedemo/..."} {
		if !strings.Contains(string(vs), step) {
			t.Errorf("verify.sh no longer runs %q", step)
		}
	}
}
