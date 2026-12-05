package d9live_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// The stage tools are our own source (Rule 6): Verify measures each one under
// its file name and records the sha256 it measured. The next Verify (before
// every stage) refuses a tool whose bytes changed since, and a tool given
// under another tool's file name refuses.
func TestToolchainMeasuresAndRecordsItsTools(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}

		return p
	}
	rev := strings.Repeat("c", 40)
	helper := write("gatea-tool", "SYNTHETIC go helper")
	tc := d9live.Toolchain{Python: write("python3", "SYNTHETIC interpreter"), Tools: map[d9live.Tool]d9live.FileRef{},
		GateATool: d9live.FileRef{Path: helper, SHA256: sha([]byte("SYNTHETIC go helper"))},
		D8LV3Tool: d9live.FileRef{Path: helper, SHA256: sha([]byte("SYNTHETIC go helper"))},
		Measure: func(string) (qualification.BuildIdentity, error) {
			return qualification.BuildIdentity{VCSRevision: rev}, nil
		}}
	for tool, name := range d9live.ToolFiles {
		tc.Tools[tool] = d9live.FileRef{Path: write(name, "# SYNTHETIC "+name)}
	}
	if err := tc.Verify(rev); err != nil {
		t.Fatalf("first verify: %v", err)
	}
	for tool, name := range d9live.ToolFiles {
		if got := tc.Tools[tool].SHA256; got != sha([]byte("# SYNTHETIC "+name)) {
			t.Fatalf("%s recorded %q, not the measured sha256", tool, got)
		}
	}
	if err := tc.Verify(rev); err != nil {
		t.Fatalf("unchanged re-verify: %v", err)
	}
	write(d9live.ToolFiles[d9live.ToolGuard], "# SYNTHETIC changed after it was measured")
	if err := tc.Verify(rev); !errors.Is(err, d9live.ErrPin) {
		t.Fatalf("a tool changed since it was measured: %v", err)
	}
	tc.Tools[d9live.ToolGuard] = d9live.FileRef{Path: tc.Tools[d9live.ToolRunner].Path}
	if err := tc.Verify(rev); !errors.Is(err, d9live.ErrPin) || !strings.Contains(err.Error(), d9live.ToolFiles[d9live.ToolGuard]) {
		t.Fatalf("the runner given as the guard: %v", err)
	}
}
