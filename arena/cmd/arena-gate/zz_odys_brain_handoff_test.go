package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/remediation"
)

func handoffEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestBrainHandoffControlsFailClosed(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o750); err != nil {
		t.Fatal(err)
	}
	on, err := remediation.NewController(true, remediation.KubectlExecutor{Namespace: "arena-ep-1"})
	if err != nil {
		t.Fatal(err)
	}
	off, _ := remediation.NewController(false, nil)
	latch := filepath.Join(root, "STOP")
	if h, err := brainHandoff(handoffEnv(nil), "ep-1", on); h != nil || err != nil {
		t.Fatalf("unset: %v %v", h, err)
	}
	for name, tc := range map[string]struct {
		env  map[string]string
		c    *remediation.Controller
		want string
	}{
		"latch alone":   {map[string]string{EnvStopLatch: latch}, on, "without"},
		"relative dir":  {map[string]string{EnvBrainHandoffDir: "x", EnvStopLatch: latch}, on, "clean absolute"},
		"no controller": {map[string]string{EnvBrainHandoffDir: root, EnvStopLatch: latch}, nil, "needs"},
		"mode false":    {map[string]string{EnvBrainHandoffDir: root, EnvStopLatch: latch}, off, "needs"},
		"no latch":      {map[string]string{EnvBrainHandoffDir: root}, on, "STOP latch"},
	} {
		if _, err := brainHandoff(handoffEnv(tc.env), "ep-1", tc.c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	h, err := brainHandoff(handoffEnv(map[string]string{EnvBrainHandoffDir: root, EnvStopLatch: latch}), "ep-1", on)
	if err != nil || h == nil || h.Stopped() {
		t.Fatalf("valid: %v stopped=%v", err, h != nil && h.Stopped())
	}
	if err := os.Symlink("/nonexistent", latch); err != nil {
		t.Fatal(err)
	}
	if !h.Stopped() {
		t.Fatal("a dangling STOP link is a latch")
	}
}

func TestHandoffDirReadsStrictly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ep-1")
	src := handoffDir{dir: dir}
	if r, err := src.Requests(context.Background()); r != nil || err != nil {
		t.Fatalf("absent directory: %v %v", r, err)
	}
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	good := `{"schema":"odys.recovery-request.v1","episode_id":"ep-1","decision_id":"d-1","verdict_sha256":"` + strings.Repeat("a", 64) +
		`","grant_sha256":"` + strings.Repeat("b", 64) + `","action":"restart_workload","target":"svc-a","issued_at":"2026-11-24T12:00:00Z","expires_at":"2026-11-24T12:05:00Z"}`
	write := func(name, body string, mode os.FileMode) {
		t.Helper()
		p := filepath.Join(dir, name)
		_ = os.Remove(p)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	write("request-0001.json", good, 0o444)
	write(".request-0002.json.tmp", "partial", 0o600)
	r, err := src.Requests(context.Background())
	if err != nil || len(r) != 1 || r[0].Target != "svc-a" {
		t.Fatalf("good: %+v %v", r, err)
	}
	for name, body := range map[string]string{
		"unknown field": strings.Replace(good, `"target"`, `"truth":1,"target"`, 1),
		"trailing":      good + "{}",
	} {
		write("request-0002.json", body, 0o444)
		if _, err := src.Requests(context.Background()); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	write("request-0002.json", good, 0o666)
	if _, err := src.Requests(context.Background()); err == nil {
		t.Fatal("a group/world-writable request accepted")
	}
	_ = os.Remove(filepath.Join(dir, "request-0002.json"))
	if err := os.Symlink(filepath.Join(dir, "request-0001.json"), filepath.Join(dir, "request-0002.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Requests(context.Background()); err == nil {
		t.Fatal("a symlinked request accepted")
	}
	_ = os.Remove(filepath.Join(dir, "request-0002.json"))
	write("notes.txt", "x", 0o444)
	if _, err := src.Requests(context.Background()); err == nil {
		t.Fatal("an unexpected entry accepted")
	}
}

// The live index is in UTC whatever the host zone: the observer accepts only
// whole-second ...Z instants, so a local-zone line would refuse every view.
func TestLiveIndexWindowsAreUTC(t *testing.T) {
	root := t.TempDir()
	lane, err := newLiveDirSink(root, "ep-1", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	zone := time.FixedZone("UTC+2", 2*3600)
	start := time.Date(2026, 11, 24, 14, 0, 0, 0, zone)
	if err := lane.Sink.WriteLiveView(1, brainview.Window{Start: start, End: start.Add(30 * time.Second)}, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(root, "ep-1", liveIndexFile))
	if !strings.Contains(string(b), `"start":"2026-11-24T12:00:00Z","end":"2026-11-24T12:00:30Z"`) {
		t.Fatalf("index line %s", b)
	}
}
