package main

// The live operations of a persistent governance state, re-read while an
// episode runs. The records are projected by their one producer,
// `<odys> govern operations --state <state> --out <new dir>`
// (factory/governance.py operations: read-only, no lock, the ledger chain and
// every stamp verified), run as the OS user of this server into a new
// directory of its own; each output is then verified by
// odysrec.LoadLiveOperations exactly as a --live-operations directory is.
// A produce runs at most once per interval, only when the route is asked,
// one at a time, and in the background: the route answers the latest
// verified output meanwhile. A failed produce keeps the latest verified
// output (and is logged); a governance state without a ledger yet holds no
// operations. Nothing here writes to the governance state.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// governanceLedger is the ledger of a governance state (factory/governance.py LEDGER).
const governanceLedger = "GOVERNANCE-LEDGER.jsonl"

const (
	opsRefreshEvery = 15 * time.Second
	opsTimeout      = 120 * time.Second
)

// opsOutput names one projection directory in the work directory.
var opsOutput = regexp.MustCompile(`^ops-[0-9]{6}$`)

type opsProducer struct {
	program, state, work string
	every, timeout       time.Duration
	now                  func() time.Time

	mu      sync.Mutex
	running bool
	last    time.Time // when the latest produce started
	n       int
	cur     *providers.LiveOperationSet
	curDir  string
	done    chan struct{} // closed when the running produce ends (tests)
}

func newOpsProducer(program, state, work string) (*opsProducer, error) {
	for _, p := range []string{program, state, work} {
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("--live-operations-state, --live-operations-producer and --live-operations-work must be absolute paths (got %q)", p)
		}
	}
	if st, err := os.Stat(program); err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
		return nil, fmt.Errorf("--live-operations-producer %q is not an executable file", program)
	}
	if st, err := os.Lstat(state); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("--live-operations-state %q is not a directory", state)
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, err
	}
	if st, err := os.Lstat(work); err != nil || !st.IsDir() || st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("--live-operations-work %q must be a directory only this user can read", work)
	}
	// the projections of an earlier server are not this one's: removed, so that the producer writes new directories
	ents, err := os.ReadDir(work)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if opsOutput.MatchString(e.Name()) {
			if err := os.RemoveAll(filepath.Join(work, e.Name())); err != nil {
				return nil, err
			}
		}
	}

	return &opsProducer{program: program, state: state, work: work, every: opsRefreshEvery, timeout: opsTimeout, now: time.Now}, nil
}

// Current answers the latest verified operations and starts a new produce
// in the background when the latest one is at least the interval old.
func (p *opsProducer) Current() (*providers.LiveOperationSet, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.running && (p.last.IsZero() || p.now().Sub(p.last) >= p.every) {
		p.start()
	}
	if p.cur == nil {
		return nil, brainplane.ErrLiveOperationsNotYet
	}

	return p.cur, nil
}

// start runs one produce in the background (p.mu held).
func (p *opsProducer) start() {
	p.running, p.last = true, p.now()
	p.n++
	out := filepath.Join(p.work, fmt.Sprintf("ops-%06d", p.n))
	p.done = make(chan struct{})
	done := p.done
	go func() {
		defer close(done)
		set, err := p.produce(out)
		p.mu.Lock()
		defer p.mu.Unlock()
		p.running = false
		if err != nil {
			log.Printf("odys-brain-server: live operations not refreshed (the latest verified ones are served): %v", err)
			_ = os.RemoveAll(out)
			return
		}
		if p.curDir != "" {
			_ = os.RemoveAll(p.curDir)
		}
		p.cur, p.curDir = set, out
	}()
}

// produce runs the producer into out and verifies its output.
func (p *opsProducer) produce(out string) (*providers.LiveOperationSet, error) {
	if _, err := os.Lstat(filepath.Join(p.state, governanceLedger)); errors.Is(err, os.ErrNotExist) {
		// a governance state that has governed nothing yet
		return &providers.LiveOperationSet{Statement: odysrec.LiveOperationsStatement, Operations: []providers.LiveOperation{},
			Refusals: []providers.LiveOpRefusal{}}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.program, "govern", "operations", "--state", p.state, "--out", out)
	cmd.Stdin = nil
	var stderr bytes.Buffer
	cmd.Stdout = nil
	cmd.Stderr = &limited{b: &stderr, n: 4096}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // on timeout the whole group is stopped
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s govern operations: %w: %s", p.program, err, firstLine(stderr.String()))
	}
	set, err := odysrec.LoadLiveOperations(out)
	if err != nil {
		return nil, err
	}

	return &set, nil
}

// wait blocks until the running produce, if any, has ended (tests).
func (p *opsProducer) wait() {
	p.mu.Lock()
	done := p.done
	p.mu.Unlock()
	if done != nil {
		<-done
	}
}
