package productionrun

import (
	"context"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
)

// LW-1: a Day 9 controller (d9-run, d9-gatea, d9-resume) is a controller to
// the watchdog: a D7 run beside a d9-run is CONTROLLER_COUNT=2, never one.
func TestLW1WatchCountsDay9Controllers(t *testing.T) {
	cfg := WatchConfig{Root: t.TempDir(), Mode: ModeDryRun}
	cfg.Floors.Warning, cfg.Floors.Pause, cfg.Floors.Hard = 40, 25, 12
	for _, sub := range []string{"d9-run", "d9-gatea", "d9-resume"} {
		procs := []Proc{{PID: 100, Exe: ControllerBinary, Argv: []string{"arena-factory-production", "run"}, SID: 100, PPID: 1},
			{PID: 200, Exe: ControllerBinary, Argv: []string{"arena-factory-production", sub}, SID: 200, PPID: 1},
			{PID: 300, Exe: ControllerBinary, Argv: []string{"arena-factory-production", "d9-check"}, SID: 300, PPID: 1}}
		deps := WatchDeps{Processes: func() ([]Proc, error) { return procs, nil }, Worlds: func(context.Context) ([]string, error) { return nil, nil },
			Disk: func() (float64, error) { return 111, nil }}
		r := Watch(context.Background(), cfg, deps, func(campaignrun.LockInfo) bool { return true })
		if r.ControllerCount != 2 || !strings.Contains(strings.Join(r.Alerts, "\n"), "CONTROLLER_COUNT=2") {
			t.Fatalf("%s: count %d alerts %v", sub, r.ControllerCount, r.Alerts)
		}
	}
	for sub, want := range map[string]bool{"run": true, "resume": true, "d9-run": true, "d9-gatea": true, "d9-resume": true,
		"d9-check": false, "d9-status": false, "watch": false, "status": false, "gatea-run": false} {
		if campaignrun.ProductionControllerSubcommand(sub) != want {
			t.Errorf("%s: controller=%t", sub, !want)
		}
	}
}
