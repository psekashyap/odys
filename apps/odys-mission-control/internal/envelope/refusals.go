package envelope

// Security refusal counts: every refusal of the existing authentication,
// authorization, origin and rate-limit paths goes through WriteError, which
// counts it here by its fixed reason code when the server installed a
// counter. Only the code and the window are kept: never a token, a path, an
// address, a header or a body. The counter holds a bounded number of windows.
// What a count means (thresholds, warnings, escalation) is judged outside the
// server (ops/factory/v2/refusal_watch.py); nothing here blocks or changes
// anything.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// RefusalSchema is the schema of a refusal-count file.
const RefusalSchema = "odys.refusal-counts.v1"

// RefusalCodes are the counted reason codes; any other code is ignored.
var RefusalCodes = []string{"unauthorized", "forbidden", "forbidden_origin", "rate_limited"}

var refusalCode = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range RefusalCodes {
		m[c] = true
	}

	return m
}()

// RefusalWindow is one window's counts by code.
type RefusalWindow struct {
	Start  string         `json:"start"`
	Counts map[string]int `json:"counts"`
}

// RefusalSnapshot is what a refusal-count file holds.
type RefusalSnapshot struct {
	Schema  string          `json:"schema"`
	Server  string          `json:"server"`
	WindowS int             `json:"window_s"`
	Keep    int             `json:"keep"`
	Codes   []string        `json:"codes"`
	Windows []RefusalWindow `json:"windows"`
}

type refusalWin struct {
	start  time.Time
	counts map[string]int
}

// RefusalCounter counts refusals in windows of a fixed length, keeping the
// newest keep windows.
type RefusalCounter struct {
	mu     sync.Mutex
	window time.Duration
	keep   int
	now    func() time.Time
	wins   []refusalWin
}

// NewRefusalCounter counts in windows of window, keeping keep of them.
func NewRefusalCounter(window time.Duration, keep int, now func() time.Time) *RefusalCounter {
	if window < time.Second {
		window = time.Second
	}
	if keep < 1 {
		keep = 1
	}

	return &RefusalCounter{window: window, keep: keep, now: now}
}

// Note counts one refusal of a fixed reason code; other codes are ignored.
func (c *RefusalCounter) Note(code string) {
	if !refusalCode[code] {
		return
	}
	start := c.now().UTC().Truncate(c.window)
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := len(c.wins); n == 0 || !c.wins[n-1].start.Equal(start) {
		c.wins = append(c.wins, refusalWin{start: start, counts: map[string]int{}})
		if len(c.wins) > c.keep {
			c.wins = append([]refusalWin(nil), c.wins[len(c.wins)-c.keep:]...)
		}
	}
	c.wins[len(c.wins)-1].counts[code]++
}

// Snapshot is the counts of the kept windows, oldest first.
func (c *RefusalCounter) Snapshot(server string) RefusalSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := RefusalSnapshot{Schema: RefusalSchema, Server: server, WindowS: int(c.window / time.Second), Keep: c.keep,
		Codes: RefusalCodes, Windows: []RefusalWindow{}}
	for _, w := range c.wins {
		counts := map[string]int{}
		for k, v := range w.counts {
			counts[k] = v
		}
		s.Windows = append(s.Windows, RefusalWindow{Start: w.start.Format(time.RFC3339), Counts: counts})
	}

	return s
}

// WriteFile replaces path (0600) with the snapshot, through a temporary file
// in the same directory.
func (c *RefusalCounter) WriteFile(path, server string) error {
	b, err := json.Marshal(c.Snapshot(server))
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".refusals-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(append(b, '\n'))
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp)
		if werr != nil {
			return werr
		}

		return cerr
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}

	return os.Rename(tmp, path)
}

var refusals atomic.Pointer[RefusalCounter]

// CountRefusals makes WriteError count refusals in c (nil: count nothing).
func CountRefusals(c *RefusalCounter) { refusals.Store(c) }
