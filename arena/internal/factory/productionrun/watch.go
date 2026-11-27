package productionrun

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
)

// WatchSchema names one watchdog report line.
const WatchSchema = "arena.factory.production-watch.v1"

// ControllerBinary is the production controller's executable name.
const ControllerBinary = "arena-factory-production"

// Proc is one process as the watchdog sees it.
type Proc struct {
	PID  int
	Exe  string // basename of /proc/<pid>/exe
	Argv []string
	SID  int
	TTY  int
	PPID int
}

// WatchDeps are the watchdog's read-only probes.
type WatchDeps struct {
	Processes func() ([]Proc, error)
	Worlds    func(ctx context.Context) ([]string, error)
	Disk      DiskProbe
	Now       func() time.Time
}

// WatchConfig configures the watchdog.
type WatchConfig struct {
	Root string
	Mode string
	// StallAfter is how long a slot may go without a ledger record before
	// the watchdog alerts (max episode duration + cleanup grace + margin).
	StallAfter time.Duration
	Floors     struct {
		Warning, Pause, Hard float64
	}
}

// WatchReport is one observation. The watchdog never restarts, kills,
// deletes or writes anything but its own report lines.
type WatchReport struct {
	Schema             string     `json:"schema"`
	At                 time.Time  `json:"at"`
	ControllerCount    int        `json:"controller_count"`
	ControllerPIDs     []int      `json:"controller_pids"`
	SessionDetached    bool       `json:"session_detached"`
	LockPresent        bool       `json:"lock_present"`
	LockPID            int        `json:"lock_pid,omitempty"`
	LockHolderAlive    bool       `json:"lock_holder_alive"`
	Worlds             []string   `json:"worlds"`
	LedgerEntries      int        `json:"ledger_entries"`
	LedgerHeadAt       *time.Time `json:"ledger_head_at,omitempty"`
	LedgerHeadAgeSecs  float64    `json:"ledger_head_age_seconds"`
	NextSequence       int64      `json:"next_sequence"`
	InFlightPhase      string     `json:"in_flight_phase,omitempty"`
	LatchPresent       bool       `json:"latch_present"`
	StopRequestPresent bool       `json:"stop_request_present"`
	Terminal           bool       `json:"terminal"`
	DiskFreeGiB        float64    `json:"disk_free_gib"`
	DiskVerdict        string     `json:"disk_verdict"`
	Alerts             []string   `json:"alerts"`
	Verdict            string     `json:"verdict"`
}

// Watch makes one read-only watchdog observation.
func Watch(ctx context.Context, cfg WatchConfig, d WatchDeps, alive campaignrun.Liveness) WatchReport {
	now := time.Now().UTC()
	if d.Now != nil {
		now = d.Now().UTC()
	}
	r := WatchReport{Schema: WatchSchema, At: now, ControllerPIDs: []int{}, Worlds: []string{}, Alerts: []string{}}
	alert := func(format string, args ...any) { r.Alerts = append(r.Alerts, fmt.Sprintf(format, args...)) }
	procs, err := d.Processes()
	if err != nil {
		alert("PROCESS_SCAN_FAILED: %v", err)
	}
	detached := true
	for _, p := range procs {
		if p.Exe == ControllerBinary && len(p.Argv) > 1 && campaignrun.ProductionControllerSubcommand(p.Argv[1]) {
			r.ControllerPIDs = append(r.ControllerPIDs, p.PID)
			// Session independence: its own session leader, no controlling
			// terminal, re-parented to init.
			detached = detached && p.SID == p.PID && p.TTY == 0 && p.PPID == 1
		}
	}
	sort.Ints(r.ControllerPIDs)
	r.ControllerCount = len(r.ControllerPIDs)
	r.SessionDetached = r.ControllerCount > 0 && detached
	if r.ControllerCount > 1 {
		alert("CONTROLLER_COUNT=%d (max 1): %v", r.ControllerCount, r.ControllerPIDs)
	}
	if r.ControllerCount == 1 && !r.SessionDetached {
		alert("CONTROLLER_NOT_DETACHED: the controller shares a session or terminal (it would not survive SSH/TTY exit)")
	}
	if raw, err := os.ReadFile(filepath.Join(cfg.Root, "control", "RUN.lock")); err == nil {
		r.LockPresent = true
		var li campaignrun.LockInfo
		if json.Unmarshal(raw, &li) == nil {
			r.LockPID = li.PID
			r.LockHolderAlive = alive(li)
		}
	}
	_, latchErr := os.Stat(filepath.Join(cfg.Root, "control", "STOP"))
	r.LatchPresent = latchErr == nil
	_, reqErr := os.Stat(filepath.Join(cfg.Root, "control", "STOP-REQUEST.json"))
	r.StopRequestPresent = reqErr == nil
	if d.Worlds != nil {
		if w, err := d.Worlds(ctx); err != nil {
			alert("WORLD_SCAN_FAILED: %v", err)
		} else {
			r.Worlds = w
		}
	}
	if len(r.Worlds) > 1 {
		alert("CONCURRENT_WORLDS=%d (max 1): %v", len(r.Worlds), r.Worlds)
	}
	st, l, err := Status(cfg.Root, cfg.Mode)
	if err != nil {
		alert("LEDGER_UNREADABLE: %v", err)
	} else {
		r.LedgerEntries = l.Len()
		r.NextSequence = st.NextSequence()
		r.Terminal = st.Terminated || st.Aborted
		if n := len(st.CredentialsRejected); n > 0 {
			fams := make([]string, 0, n)
			for f := range st.CredentialsRejected {
				fams = append(fams, f)
			}
			sort.Strings(fams)
			alert("GATE_A_CREDENTIALS_REJECTED: the run-start audit rejected %v (fault slots will stop F01)", fams)
		}
		if es := l.Entries(); len(es) > 0 {
			at := es[len(es)-1].At
			r.LedgerHeadAt = &at
			r.LedgerHeadAgeSecs = now.Sub(at).Seconds()
		}
		if g := st.InFlight(); g != nil {
			r.InFlightPhase = g.Phase
			if cfg.StallAfter > 0 && r.LedgerHeadAgeSecs > cfg.StallAfter.Seconds() {
				alert("STALL: P%06d in %s with no ledger record for %.0f s", g.Sequence, g.Phase, r.LedgerHeadAgeSecs)
			}
		}
		if len(r.Worlds) > 0 && (st.InFlight() == nil || phaseOrder[st.InFlight().Phase] < phaseOrder[PhaseStarted]) && r.ControllerCount == 0 {
			alert("WORLD_WITHOUT_EPISODE: %v present with no running slot", r.Worlds)
		}
	}
	switch {
	case r.LockPresent && !r.LockHolderAlive && !r.LatchPresent:
		alert("CONTROLLER_DIED: lock of pid %d is stale and no STOP latch was written (a human must inspect; never restarted automatically)", r.LockPID)
	case r.ControllerCount == 0 && !r.LatchPresent && !r.Terminal && r.LedgerEntries > 0:
		alert("CONTROLLER_ABSENT_WITHOUT_STOP")
	}
	if d.Disk != nil {
		if free, err := d.Disk(); err != nil {
			alert("DISK_PROBE_FAILED: %v", err)
		} else {
			r.DiskFreeGiB = free
			switch {
			case free < cfg.Floors.Hard:
				r.DiskVerdict = DiskHardStop
				alert("DISK_BELOW_HARD_STOP: %.1f GiB < %.0f", free, cfg.Floors.Hard)
			case free < cfg.Floors.Pause:
				r.DiskVerdict = DiskPause
				alert("DISK_BELOW_PAUSE: %.1f GiB < %.0f", free, cfg.Floors.Pause)
			case free < cfg.Floors.Warning:
				r.DiskVerdict = DiskWarning
			default:
				r.DiskVerdict = DiskOK
			}
		}
	}
	r.Verdict = "GREEN"
	if len(r.Alerts) > 0 {
		r.Verdict = "ALERT"
	}

	return r
}

// AppendWatchReport appends one report line to the watchdog's own log
// (watchdog/WATCH-<YYYYMMDD>.jsonl); it writes nothing else.
func AppendWatchReport(root string, r WatchReport) (string, error) {
	dir := filepath.Join(root, "watchdog")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "WATCH-"+r.At.Format("20060102")+".jsonl")
	line, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return "", err
	}

	return path, f.Sync()
}

// ProcScan reads /proc: exe basename, argv, session, tty and parent.
func ProcScan() ([]Proc, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var out []Proc
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		exe, err := os.Readlink(filepath.Join("/proc", e.Name(), "exe"))
		if err != nil {
			continue
		}
		raw, _ := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		stat, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		p := Proc{PID: pid, Exe: filepath.Base(strings.TrimSuffix(exe, " (deleted)")), Argv: strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")}
		// stat: pid (comm) state ppid pgrp session tty_nr ...
		if i := strings.LastIndexByte(string(stat), ')'); i > 0 {
			f := strings.Fields(string(stat)[i+1:])
			if len(f) > 4 {
				p.PPID, _ = strconv.Atoi(f[1])
				p.SID, _ = strconv.Atoi(f[3])
				p.TTY, _ = strconv.Atoi(f[4])
			}
		}
		out = append(out, p)
	}

	return out, nil
}
