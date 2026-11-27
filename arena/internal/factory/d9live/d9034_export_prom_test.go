package d9live_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
)

// D9-034: the exporter is no longer bound to kind-arena-day6. A
// configuration exporting on any named environment builds, and the argv
// carries that environment's kube context and cluster UID.
func TestD9034ExportPromBindsTheNamedEnvironment(t *testing.T) {
	f := d9livetest.New(t)
	f.Cfg.Stage.ExportProm = true
	f.Save()
	b, err := build(t, f, d9live.ScopeCheck)
	if err != nil {
		t.Fatalf("build: %v\n%+v", err, b.Report.Checks)
	}
	checkStatus(t, b, "run_config", "PASS")
	if got := filepath.Base(f.Cfg.Stage.Tools[d9live.ToolExportProm]); got != "export_prom_v3.py" {
		t.Fatalf("exporter %s", got)
	}
	env := d9live.Environment{KubeContext: "kind-arena-day9", ClusterUID: "5e5e0004-0000-4000-8000-5e5e00000004"}
	want := []string{"-I", "-B", "/x/export_prom_v3.py", "arena-ep", "S", "E", "/o/prometheus-export", "kind-arena-day9", "5e5e0004-0000-4000-8000-5e5e00000004"}
	if got := d9live.ExportPromArgv("/x/export_prom_v3.py", "arena-ep", "S", "E", "/o/prometheus-export", env); !reflect.DeepEqual(got, want) {
		t.Fatalf("argv %v", got)
	}
}

// The real exporter refuses a context whose observed kube-system UID is not
// the bound one (or that kubectl cannot reach) and creates nothing.
func TestD9034ExportPromRefusesAnUnboundContext(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	f := d9livetest.New(t)
	script := filepath.Join(f.Repo, "day8eng", "regress", "cp-prep", "tools", "export_prom_v3.py")
	bin := t.TempDir()
	fake := "#!/bin/sh\n[ \"$2\" = kind-good ] && { printf 11111111-2222-3333-4444-555555555555; exit 0; }\necho 'no such context' >&2; exit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, ctx, uid string }{
		{"wrong UID", "kind-good", "5e5e0004-0000-4000-8000-5e5e00000004"},
		{"unknown context", "kind-arena-day6", "11111111-2222-3333-4444-555555555555"},
		{"malformed UID", "kind-good", "not-a-uid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "prometheus-export")
			cmd := exec.Command(py, "-I", "-B", script, "arena-ep", "2026-10-22T00:00:00Z", "2026-10-22T00:01:00Z", out, tc.ctx, tc.uid)
			cmd.Env = []string{"PATH=" + bin}
			if b, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("not refused: %s", b)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("a refused export created %s", out)
			}
		})
	}
}
