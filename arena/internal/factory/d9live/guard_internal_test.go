package d9live

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// R3-F4: a registered step whose heartbeat is stale, or never appears after
// the start grace, is a lost monitor (the controller fires B04).
func TestLW1GuardHeartbeatOfARegisteredStep(t *testing.T) {
	root := t.TempDir()
	now := time.Now().UTC()
	g := &Guards{Layout: production.Layout{Root: root}, HeartbeatStale: 45 * time.Second, StartGrace: 300 * time.Second, MaxAge: time.Minute,
		Now: func() time.Time { return now }}
	dir, _ := g.StageDir(4, productionrun.GuardStepEpisode)
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	g.register(dir, guardRun{stateDir: state, configSHA256: strings.Repeat("a", 64), guardSHA256: strings.Repeat("b", 64), step: "D9-P000004-EPISODE",
		namespace: "arena-ep-x", at: now})
	if err := g.Live(4, productionrun.GuardStepEpisode); err != nil {
		t.Fatalf("absent heartbeat within the start grace: %v", err)
	}
	now = now.Add(301 * time.Second)
	if err := g.Live(4, productionrun.GuardStepEpisode); err == nil || !strings.Contains(err.Error(), "absent") {
		t.Fatalf("absent heartbeat after the start grace: %v", err)
	}
	hb := filepath.Join(state, "GUARD-HEARTBEAT")
	if err := os.WriteFile(hb, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := now.Add(-10 * time.Second)
	_ = os.Chtimes(hb, fresh, fresh)
	if err := g.Live(4, productionrun.GuardStepEpisode); err != nil {
		t.Fatalf("fresh heartbeat: %v", err)
	}
	stale := now.Add(-46 * time.Second)
	_ = os.Chtimes(hb, stale, stale)
	if err := g.Live(4, productionrun.GuardStepEpisode); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("stale heartbeat: %v", err)
	}
	_ = os.Remove(hb)
	if err := os.Symlink("/etc/hostname", hb); err == nil {
		if err := g.Live(4, productionrun.GuardStepEpisode); err == nil {
			t.Fatal("a symlinked heartbeat was accepted")
		}
	}
}

// R3-F2: the stage is never sealed while its guard process is alive.
func TestLW1WaitGuardExit(t *testing.T) {
	state := t.TempDir()
	if waitGuardExit(context.Background(), state, time.Second) {
		t.Fatal("no PIDS.json is a live guard")
	}
	write := func(pid int) {
		_ = os.WriteFile(filepath.Join(state, "PIDS.json"), []byte(`{"guard":`+itoa(pid)+`}`), 0o600)
	}
	write(2147483647)
	if waitGuardExit(context.Background(), state, time.Second) {
		t.Fatal("an exited guard is alive")
	}
	write(os.Getpid())
	start := time.Now()
	if !waitGuardExit(context.Background(), state, 1500*time.Millisecond) || time.Since(start) < time.Second {
		t.Fatal("a live guard was not waited for, or not reported alive")
	}
}

func itoa(n int) string {
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}

	return string(b)
}

// R3-F1: another arena process refuses a stage launch; a read-only
// subcommand does not.
func TestLW1OtherArenaProcessesRefuseTheStage(t *testing.T) {
	for name, tc := range map[string]struct {
		procs  []productionrun.Proc
		refuse bool
	}{
		"arena-ctl":                {[]productionrun.Proc{{PID: 10, Exe: "arena-ctl", Argv: []string{"arena-ctl", "deploy"}}}, true},
		"arena-gate qualify":       {[]productionrun.Proc{{PID: 11, Exe: "arena-gate", Argv: []string{"arena-gate", "qualify"}}}, true},
		"another controller":       {[]productionrun.Proc{{PID: 12, Exe: "arena-factory-production", Argv: []string{"arena-factory-production", "gatea-run"}}}, true},
		"by argv0 only":            {[]productionrun.Proc{{PID: 13, Exe: "", Argv: []string{"/x/bin/arena-ctl", "destroy"}}}, true},
		"the watchdog (read-only)": {[]productionrun.Proc{{PID: 14, Exe: "arena-factory-production", Argv: []string{"arena-factory-production", "watch"}}}, false},
		"this controller":          {[]productionrun.Proc{{PID: os.Getpid(), Exe: "arena-factory-production", Argv: []string{"arena-factory-production", "d9-gatea"}}}, false},
		"unrelated":                {[]productionrun.Proc{{PID: 15, Exe: "bash", Argv: []string{"bash", "arena-ctl-notes.sh"}}}, false},
		// The qualification supervisor that started this controller (its
		// parent) is tolerated; nothing else that looks like it is.
		"the supervising parent (qual-run)":     {[]productionrun.Proc{{PID: 500, Exe: "arena-factory-production", Argv: []string{"arena-factory-production", "qual-run"}}}, false},
		"a qual-run that is not the parent":     {[]productionrun.Proc{{PID: 501, Exe: "arena-factory-production", Argv: []string{"arena-factory-production", "qual-run"}}}, true},
		"the parent running another subcommand": {[]productionrun.Proc{{PID: 500, Exe: "arena-factory-production", Argv: []string{"arena-factory-production", "d9-run"}}}, true},
		"the parent qual-run beside a stray arena-ctl": {[]productionrun.Proc{{PID: 500, Exe: "arena-factory-production", Argv: []string{"arena-factory-production", "qual-run"}},
			{PID: 16, Exe: "arena-ctl", Argv: []string{"arena-ctl", "deploy"}}}, true},
	} {
		l := &Launcher{Procs: func() ([]productionrun.Proc, error) { return tc.procs, nil }, Parent: func() int { return 500 }}
		got, err := l.otherArenaProcesses()
		if err != nil || (len(got) > 0) != tc.refuse {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}

// R3b-N2: a cancelled wait reports the guard alive (never seals).
func TestLW1WaitGuardExitCancelled(t *testing.T) {
	state := t.TempDir()
	_ = os.WriteFile(filepath.Join(state, "PIDS.json"), []byte(`{"guard":`+itoa(os.Getpid())+`}`), 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if !waitGuardExit(ctx, state, time.Hour) || time.Since(start) > 5*time.Second {
		t.Fatal("a cancelled wait did not return promptly as alive")
	}
}
