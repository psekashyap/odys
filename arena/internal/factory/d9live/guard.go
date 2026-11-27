package d9live

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/guardbridge"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// guardRun is one launched guard step, registered by the Launcher before
// the runner starts.
type guardRun struct {
	stateDir, configSHA256, guardSHA256, step, namespace string
	at                                                   time.Time
}

// Guards is the live GuardSource (productionrun.GuardSource): it maps a
// slot and step to the stage the Launcher started, reads the guard v4
// evidence through guardbridge (B03/B04), and checks the guard heartbeat
// while the step runs. An unregistered step has no verdict (B04): a guard
// that never started is never a pass.
type Guards struct {
	Layout production.Layout
	// HeartbeatStale is the runner's monitor-lost bound; StartGrace is how
	// long a step may run before its guard heartbeat exists; MaxAge bounds
	// the verdict's staleness (guardbridge.Expect.MaxAge).
	HeartbeatStale, StartGrace, MaxAge time.Duration
	Now                                func() time.Time

	mu    sync.Mutex
	runs  map[string]guardRun
	first map[string]time.Time
}

func (g *Guards) now() time.Time {
	if g.Now != nil {
		return g.Now().UTC()
	}

	return time.Now().UTC()
}

func (g *Guards) register(dir string, r guardRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.runs == nil {
		g.runs = map[string]guardRun{}
	}
	g.runs[dir] = r
}

// StageDir is the stage directory of a slot's step: the Gate-A evidence
// directory, or the episode stage (the slot's episode directory, LW-2).
func (g *Guards) StageDir(seq int64, step string) (string, error) {
	run := filepath.Join(g.Layout.EpisodeDir(seq), "run")
	switch step {
	case productionrun.GuardStepGateA:
		return productionrun.GateAEvidenceDir(run), nil
	case productionrun.GuardStepGateAB:
		// C14-COMPOUND: member B's Gate-A stage of a compound slot.
		return productionrun.GateABEvidenceDir(run), nil
	case productionrun.GuardStepEpisode:
		return productionrun.EpisodeStageDir(run), nil
	}

	return "", fmt.Errorf("unknown guard step %q", step)
}

func (g *Guards) lookup(seq int64, step string) (string, guardRun, bool) {
	dir, err := g.StageDir(seq, step)
	if err != nil {
		return "", guardRun{}, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	r, ok := g.runs[dir]

	return dir, r, ok
}

// Live is the heartbeat check during a step: nil while the guard beats
// (or within StartGrace of the step's first check); an error once the
// heartbeat is older than HeartbeatStale.
func (g *Guards) Live(seq int64, step string) error {
	dir, r, ok := g.lookup(seq, step)
	now := g.now()
	if !ok {
		g.mu.Lock()
		if g.first == nil {
			g.first = map[string]time.Time{}
		}
		if _, seen := g.first[dir]; !seen {
			g.first[dir] = now
		}
		since := now.Sub(g.first[dir])
		g.mu.Unlock()
		if since > g.StartGrace {
			return fmt.Errorf("no guard was started for %s %s within %s", production.ProductionID(seq), step, g.StartGrace)
		}

		return nil
	}
	st, err := os.Lstat(filepath.Join(r.stateDir, "GUARD-HEARTBEAT"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if age := now.Sub(r.at); age > g.StartGrace {
			return fmt.Errorf("guard heartbeat absent %s after the step started", age.Round(time.Second))
		}

		return nil
	case err != nil || !st.Mode().IsRegular():
		return fmt.Errorf("guard heartbeat unreadable: %v", err)
	}
	if age := now.Sub(st.ModTime()); age > g.HeartbeatStale {
		return fmt.Errorf("guard heartbeat stale %s (bound %s)", age.Round(time.Second), g.HeartbeatStale)
	}

	return nil
}

// Verdict reads the guard's evidence for the step (guardbridge.Read),
// bound to the guard sha and runner configuration the Launcher measured.
func (g *Guards) Verdict(seq int64, step string, notBefore, now time.Time) guardbridge.Verdict {
	_, r, ok := g.lookup(seq, step)
	if !ok {
		return guardbridge.Verdict{RuleID: guardbridge.RuleVerdictMissing, Reasons: []string{
			fmt.Sprintf("no guard was started for %s %s (no stage launch registered)", production.ProductionID(seq), step)}}
	}

	return guardbridge.Read(r.stateDir, guardbridge.Expect{GuardSHA256: r.guardSHA256, ConfigSHA256: r.configSHA256, Step: r.step,
		Namespace: r.namespace, NotBefore: notBefore, Now: now, MaxAge: g.MaxAge})
}

// EmptyDirsFile records the empty directories a stage left, which the
// seal cannot represent (custody refuses them) and which are then removed.
const EmptyDirsFile = "EMPTY-DIRECTORIES.json"

// normalizeEmptyDirs records every empty directory under dir (deepest
// first, repeatedly, so a parent emptied by the removal is recorded too)
// in dir/EmptyDirsFile and removes them. Real arena-gate runs leave
// run/archive/staging/<episode> and, for HEALTHY, run/journal empty (Day 8
// S1-H0, K-E1); without this every real stage seal is refused (C01).
func normalizeEmptyDirs(dir string) ([]string, error) {
	var removed []string
	for round := 0; round < 64; round++ {
		var empty []string
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() || p == dir {
				return nil
			}
			ents, err := os.ReadDir(p)
			if err != nil {
				return err
			}
			if len(ents) == 0 {
				empty = append(empty, p)
			}

			return nil
		})
		if err != nil {
			return removed, err
		}
		if len(empty) == 0 {
			break
		}
		for _, p := range empty {
			if err := os.Remove(p); err != nil {
				return removed, err
			}
			rel, _ := filepath.Rel(dir, p)
			removed = append(removed, filepath.ToSlash(rel))
		}
	}
	if len(removed) == 0 {
		return nil, nil
	}
	sort.Strings(removed)
	raw, err := json.MarshalIndent(map[string]any{"schema": "arena.day9.empty-directories.v1", "removed_before_seal": removed,
		"note": "custody.SealSlot cannot represent an empty directory; each was empty when the stage ended and was removed only so the stage could be sealed"}, "", "  ")
	if err != nil {
		return removed, err
	}

	return removed, writeOnce(filepath.Join(dir, EmptyDirsFile), append(raw, '\n'), 0o444)
}

// stepName is the guard/runner step of a slot stage.
func stepName(productionID, kind string) string {
	return "D9-" + productionID + "-" + strings.ToUpper(kind)
}
