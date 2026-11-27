package productionrun

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
)

// A7-F12 (C7f): Resume takes the single-writer run lock; it is refused
// while another live holder has RUN.lock and writes nothing.
func TestDay9A1ResumeTakesTheRunLock(t *testing.T) {
	h := pausedHarness(t)
	path, sha := resolutionDoc(t, genuineResolution(h.state()))
	held, err := AcquireLock(filepath.Join(h.root, "control", "RUN.lock"), campaignrun.LockInfo{PID: 99, BootID: BootID(), Host: "other", Mode: ModeDryRun},
		func(campaignrun.LockInfo) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	before := len(h.state().Stops)
	c := h.controller(func(cfg *Config) { cfg.Alive = func(campaignrun.LockInfo) bool { return true } })
	if err := c.Resume(path, sha, "test-human"); !errors.Is(err, ErrStopped) || !strings.Contains(err.Error(), "run lock") {
		t.Fatalf("Resume raced a live lock holder: %v", err)
	}
	if st := h.state(); st.Unresolved == nil || len(st.Stops) != before {
		t.Fatal("refused Resume wrote the ledger")
	}
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	if err := h.controller(nil).Resume(path, sha, "test-human"); err != nil {
		t.Fatalf("Resume after the holder released: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.root, "control", "RUN.lock")); !os.IsNotExist(err) {
		t.Fatal("Resume left its run lock behind")
	}
}

// A7-F13 (C4k): the canary authority must name the authorized binaries.
func TestDay9A1CanaryAuthorityMustNameTheAuthorizedBinaries(t *testing.T) {
	for name, mutate := range map[string]func(*Config){
		"gate": func(c *Config) { c.Canary.ArenaGateSHA256 = strings.Repeat("9", 64) },
		"ctl":  func(c *Config) { c.Canary.ArenaCtlSHA256 = strings.Repeat("9", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			h := fullHarness(t)
			_, err := h.run(2, mutate)
			s := lastStop(h.state())
			if !errors.Is(err, ErrStopped) || s.Rule != "H22" || s.Phase != "RUN_PREFLIGHT" || totalRuns(h) != 0 {
				t.Fatalf("canary %s drift accepted: %v %+v runs=%d", name, err, s, totalRuns(h))
			}
		})
	}
}
