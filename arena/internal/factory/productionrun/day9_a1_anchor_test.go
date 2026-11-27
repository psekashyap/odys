package productionrun

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// abortedHarness drives the production into an H22 ABORT (the observed
// source manifest drifts at preflight) and returns it with the latch
// renamed by a human review.
func abortedHarness(t *testing.T) *harness {
	t.Helper()
	h := fullHarness(t)
	if _, err := h.run(2, nil); err != nil {
		t.Fatal(err)
	}
	good := h.sim.Authority.SourceManifestSHA256
	h.sim.Authority.SourceManifestSHA256 = strings.Repeat("d", 64)
	if _, err := h.run(1, nil); !errors.Is(err, ErrStopped) {
		t.Fatalf("no abort: %v", err)
	}
	h.sim.Authority.SourceManifestSHA256 = good
	st := h.state()
	if !st.Aborted || st.AbortStop.Rule != "H22" {
		t.Fatalf("not aborted by H22: %+v", st.AbortStop)
	}
	h.humanResolve("") // rename the latch (keeps it as STOP.reviewed-)
	return h
}

// dropTrailingStops removes the trailing STOP records of the last segment
// at a line boundary: the chain stays consistent.
func dropTrailingStops(t *testing.T, h *harness) {
	t.Helper()
	_, l, err := Status(h.root, ModeDryRun)
	if err != nil {
		t.Fatal(err)
	}
	p := SegmentPath(filepath.Join(h.root, "ledger"), l.Segment())
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.SplitAfter(raw, []byte("\n"))
	if len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	dropped := 0
	for len(lines) > 0 {
		var e Entry
		if err := json.Unmarshal(lines[len(lines)-1], &e); err != nil || e.Kind != KindStop {
			break
		}
		lines = lines[:len(lines)-1]
		dropped++
	}
	if dropped == 0 {
		t.Fatal("fixture: no trailing STOP")
	}
	if err := os.WriteFile(p, bytes.Join(lines, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLedger(filepath.Join(h.root, "ledger"), ModeDryRun); err != nil {
		t.Fatalf("fixture: truncation must leave a consistent chain: %v", err)
	}
}

func assertAnchorRefusal(t *testing.T, h *harness) {
	t.Helper()
	runs := totalRuns(h)
	if _, _, err := Status(h.root, ModeDryRun); !errors.Is(err, ErrLedger) {
		t.Fatalf("Status accepted a truncated ledger: %v", err)
	}
	_, err := h.run(2, nil)
	if !errors.Is(err, ErrStopped) || !strings.Contains(err.Error(), "H29") || !strings.Contains(err.Error(), "ANCHOR") {
		t.Fatalf("run over a truncated ledger: %v", err)
	}
	if totalRuns(h) != runs {
		t.Fatalf("slots executed after the ABORT was erased: %d -> %d", runs, totalRuns(h))
	}
	raw, err := os.ReadFile(filepath.Join(h.root, "control", "STOP"))
	if err != nil || !strings.Contains(string(raw), `"H29"`) {
		t.Fatalf("no H29 latch: %v %s", err, raw)
	}
}

// A7-F2: erasing an ABORT by dropping the trailing STOP record (line
// boundary, chain stays valid) and renaming the latch is detected through
// the head anchor and the reviewed latch's anchor.
func TestDay9A1AbortErasureByTailTruncationRefused(t *testing.T) {
	t.Run("head-and-latch-anchors", func(t *testing.T) {
		h := abortedHarness(t)
		dropTrailingStops(t, h)
		assertAnchorRefusal(t, h)
	})
	t.Run("latch-anchor-only", func(t *testing.T) {
		h := abortedHarness(t)
		dropTrailingStops(t, h)
		if err := os.Rename(filepath.Join(h.root, "control", LedgerHeadFile), filepath.Join(t.TempDir(), "head")); err != nil {
			t.Fatal(err)
		}
		assertAnchorRefusal(t, h)
	})
	t.Run("head-anchor-only", func(t *testing.T) {
		h := abortedHarness(t)
		dropTrailingStops(t, h)
		matches, _ := filepath.Glob(filepath.Join(h.root, "control", "STOP.reviewed-*"))
		for _, m := range matches {
			if err := os.Rename(m, filepath.Join(t.TempDir(), filepath.Base(m))); err != nil {
				t.Fatal(err)
			}
		}
		assertAnchorRefusal(t, h)
	})
	t.Run("rewritten-head-record", func(t *testing.T) {
		h := fullHarness(t)
		if _, err := h.run(2, nil); err != nil {
			t.Fatal(err)
		}
		_, l, _ := Status(h.root, ModeDryRun)
		p := SegmentPath(filepath.Join(h.root, "ledger"), l.Segment())
		raw, _ := os.ReadFile(p)
		lines := bytes.SplitAfter(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n"))
		var e Entry
		if err := json.Unmarshal(lines[len(lines)-1], &e); err != nil {
			t.Fatal(err)
		}
		e.At = e.At.Add(1) // re-chainable rewrite of the last record
		line, _ := json.Marshal(e)
		lines[len(lines)-1] = line
		if err := os.WriteFile(p, append(bytes.Join(lines, nil), '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenLedger(filepath.Join(h.root, "ledger"), ModeDryRun); err != nil {
			t.Fatalf("fixture: a head rewrite keeps the chain valid: %v", err)
		}
		assertAnchorRefusal(t, h)
	})
}

// The anchors never refuse a ledger the controller wrote itself, across
// stops, human reviews and resumes.
func TestDay9A1AnchorsAcceptAnUntamperedProduction(t *testing.T) {
	h := fullHarness(t)
	if _, err := h.run(2, nil); err != nil {
		t.Fatal(err)
	}
	h.sim.DiskFreeGiB = 20
	if _, err := h.run(1, nil); !errors.Is(err, ErrStopped) {
		t.Fatal(err)
	}
	h.sim.DiskFreeGiB = 111
	h.humanResolve("D01")
	if _, err := h.run(2, nil); err != nil {
		t.Fatalf("an untampered production was refused: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.root, "control", LedgerHeadFile)); err != nil {
		t.Fatal("no head anchor written")
	}
	if matches, _ := filepath.Glob(filepath.Join(h.root, "control", "STOP.reviewed-*")); len(matches) == 0 {
		t.Fatal("fixture: no reviewed latch to check")
	}
}

// A7-F3: replay refuses a GENERATION_CLOSED whose outcome its phases do not
// support (ACCEPTED/INCLUDE for a slot that never ran, STOPPED for a slot
// that never started, EMPTY for a slot that ran).
func TestDay9A1ReplayRefusesIllegalClosures(t *testing.T) {
	for name, rec := range map[string]ClosedRecord{
		"accepted-without-phases":   {Outcome: OutcomeAccepted, OutcomeClass: ClassInclude, Disposition: "TRAINABLE", Fitness: "INCLUDE"},
		"stopped-never-started":     {Outcome: OutcomeStopped, OutcomeClass: ClassStoppedOutcome, StopRule: "H27"},
		"interrupted-never-started": {Outcome: OutcomeInterrupted, OutcomeClass: ClassStoppedOutcome, StopRule: "H30"},
		"empty-but-not-empty":       {Outcome: OutcomeEmpty, OutcomeClass: ClassNotExecuted},
		"unknown-outcome":           {Outcome: "SUCCESS", OutcomeClass: ClassInclude},
	} {
		t.Run(name, func(t *testing.T) {
			h := fullHarness(t)
			if _, err := h.run(2, nil); err != nil {
				t.Fatal(err)
			}
			l, err := OpenLedger(filepath.Join(h.root, "ledger"), ModeDryRun)
			if err != nil {
				t.Fatal(err)
			}
			st := h.state()
			next := st.NextSequence()
			if name == "empty-but-not-empty" {
				// select a non-empty slot, then close it EMPTY
				if _, err := l.Append(KindSlotSelected, next, SelectedRecord{EpisodeID: "x", Runnable: true}, h.sim.Clock.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := l.Append(KindClosed, next, rec, h.sim.Clock.Now()); err != nil {
				t.Fatal(err)
			}
			if _, _, err := Status(h.root, ModeDryRun); !errors.Is(err, ErrLedger) {
				t.Fatalf("replay accepted %s: %v", name, err)
			}
		})
	}
}
