package productionrun

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// Day 9 A1, R01 (audit C.3: replay cleared an unresolved stop on any
// hash-chained RESUME without reloading its external resolution document).

// pausedHarness runs to a D01 PAUSE at a slot boundary (unresolved stop,
// slot not consumed) and performs the human latch review, leaving the
// production ready for a RESUME.
func pausedHarness(t *testing.T) *harness {
	t.Helper()
	h := fullHarness(t)
	if _, err := h.run(2, nil); err != nil {
		t.Fatal(err)
	}
	h.sim.DiskFreeGiB = 20
	if _, err := h.run(1, nil); !errors.Is(err, ErrStopped) {
		t.Fatalf("no pause: %v", err)
	}
	h.sim.DiskFreeGiB = 111
	st := h.state()
	if st.Unresolved == nil || st.Unresolved.Rule != "D01" || st.UnresolvedLedgerSeq <= 0 {
		t.Fatalf("not paused on D01: %+v", st.Unresolved)
	}
	h.humanResolve("") // rename the latch only
	return h
}

// resolutionDoc writes a resolution document and returns its path and sha.
func resolutionDoc(t *testing.T, r Resolution) (string, string) {
	t.Helper()
	raw, _ := json.Marshal(r)
	path := filepath.Join(t.TempDir(), "resolution.json")
	if err := os.WriteFile(path, raw, 0o400); err != nil {
		t.Fatal(err)
	}
	return path, hx2(raw)
}

func genuineResolution(st *State) Resolution {
	seq, ledgerSeq := st.Unresolved.Sequence, st.UnresolvedLedgerSeq
	return Resolution{Schema: ResolutionSchema, CampaignID: production.CampaignID, ResolvedRule: st.Unresolved.Rule, ResolvedSequence: &seq,
		ResolvedStopLedgerSeq: &ledgerSeq, ResolvedBy: "test-human", ResolvedAt: time.Date(2026, 10, 7, 2, 0, 0, 0, time.UTC), Note: "inspected"}
}

// forgeResume appends a hash-chained RESUME directly, as any same-UID
// writer can, bypassing Controller.Resume.
func forgeResume(t *testing.T, h *harness, rec ResumeRecord) {
	t.Helper()
	l, err := OpenLedger(filepath.Join(h.root, "ledger"), ModeDryRun)
	if err != nil {
		t.Fatal(err)
	}
	st := h.state()
	if _, err := l.Append(KindResume, st.NextSequence(), rec, h.sim.Clock.Now()); err != nil {
		t.Fatal(err)
	}
}

// assertR01 checks that replay (read-only Status) reports an R01 ABORT,
// that Status wrote nothing, that a run refuses and records the R01 STOP
// durably, and that no further slot is selected.
func assertR01(t *testing.T, h *harness, wantDetail string) {
	t.Helper()
	before := h.state().NextSequence()
	_, l0, err := Status(h.root, ModeDryRun)
	if err != nil {
		t.Fatalf("replay must not fail the ledger (chain is intact): %v", err)
	}
	st := h.state()
	if !st.Aborted || st.AbortStop == nil || st.AbortStop.Rule != "R01" || st.AbortStop.Class != ClassAbort || st.ReplayStop == nil {
		t.Fatalf("replay did not raise R01 ABORT: aborted=%t stop=%+v", st.Aborted, st.AbortStop)
	}
	if !strings.Contains(st.AbortStop.Detail, wantDetail) {
		t.Fatalf("R01 detail %q does not mention %q", st.AbortStop.Detail, wantDetail)
	}
	if _, l1, _ := Status(h.root, ModeDryRun); l1.Len() != l0.Len() {
		t.Fatal("read-only replay wrote the ledger")
	}
	_, err = h.run(1, nil)
	if !errors.Is(err, ErrStopped) || !strings.Contains(err.Error(), "R01") {
		t.Fatalf("run after a forged RESUME: %v", err)
	}
	st = h.state()
	if st.ReplayStop != nil || !st.Aborted || st.AbortStop.Rule != "R01" || lastStop(st).Rule != "R01" {
		t.Fatalf("R01 not recorded durably: replay=%+v abort=%+v last=%+v", st.ReplayStop, st.AbortStop, lastStop(st))
	}
	if st.NextSequence() != before || st.Gen(before) != nil && st.Gen(before).Phase != PhaseNone {
		t.Fatalf("a slot advanced after R01: next=%d gen=%+v", st.NextSequence(), st.Gen(before))
	}
	if _, err := os.Stat(filepath.Join(h.root, "control", "STOP")); err != nil {
		t.Fatal("R01 did not latch")
	}
	// ABORT: never resumes, even with a genuine-looking document.
	h.humanResolve("")
	if _, err := h.run(1, nil); !errors.Is(err, ErrStopped) || !strings.Contains(err.Error(), "ABORTED") {
		t.Fatalf("aborted production ran: %v", err)
	}
}

func TestDay9A1R01ForgedResumeWithoutDocument(t *testing.T) {
	h := pausedHarness(t)
	forgeResume(t, h, ResumeRecord{ResolvedRule: "D01", ResolutionPath: filepath.Join(t.TempDir(), "never-written.json"),
		ResolutionSHA256: strings.Repeat("a", 64), ResolvedBy: "test-human"})
	assertR01(t, h, "no such file")
}

func TestDay9A1R01DocumentWithWrongSHA(t *testing.T) {
	h := pausedHarness(t)
	path, _ := resolutionDoc(t, genuineResolution(h.state()))
	forgeResume(t, h, ResumeRecord{ResolvedRule: "D01", ResolutionPath: path, ResolutionSHA256: strings.Repeat("b", 64), ResolvedBy: "test-human"})
	assertR01(t, h, "sha256 does not match")
}

func TestDay9A1R01DocumentForAnotherStop(t *testing.T) {
	for name, mutate := range map[string]func(*Resolution){
		"other-rule":       func(r *Resolution) { r.ResolvedRule = "H27" },
		"other-sequence":   func(r *Resolution) { s := *r.ResolvedSequence + 1; r.ResolvedSequence = &s },
		"other-stop-entry": func(r *Resolution) { s := *r.ResolvedStopLedgerSeq - 1; r.ResolvedStopLedgerSeq = &s },
		"other-campaign":   func(r *Resolution) { r.CampaignID = "D7F4_SOME_OTHER_CAMPAIGN" },
		"other-human":      func(r *Resolution) { r.ResolvedBy = "someone-else" },
	} {
		t.Run(name, func(t *testing.T) {
			h := pausedHarness(t)
			r := genuineResolution(h.state())
			mutate(&r)
			path, sha := resolutionDoc(t, r)
			forgeResume(t, h, ResumeRecord{ResolvedRule: "D01", ResolutionPath: path, ResolutionSHA256: sha, ResolvedBy: "test-human"})
			assertR01(t, h, "does not resolve")
			// Controller.Resume refuses the same document before writing.
			h2 := pausedHarness(t)
			r2 := genuineResolution(h2.state())
			mutate(&r2)
			p2, s2 := resolutionDoc(t, r2)
			n := h2.state().Stops
			if err := h2.controller(nil).Resume(p2, s2, "test-human"); err == nil {
				t.Fatal("Resume accepted a document for another stop")
			}
			if st := h2.state(); st.Unresolved == nil || len(st.Stops) != len(n) {
				t.Fatal("refused Resume changed the ledger")
			}
		})
	}
}

func TestDay9A1R01InvalidSchemaOrPath(t *testing.T) {
	t.Run("v1-document-without-sequence", func(t *testing.T) {
		h := pausedHarness(t)
		raw, _ := json.Marshal(map[string]any{"schema": "arena.factory.production-resolution.v1", "campaign_id": production.CampaignID,
			"resolved_rule": "D01", "resolved_by": "test-human", "resolved_at": "2026-10-07T02:00:00Z", "note": "inspected"})
		path := filepath.Join(t.TempDir(), "v1.json")
		if err := os.WriteFile(path, raw, 0o400); err != nil {
			t.Fatal(err)
		}
		forgeResume(t, h, ResumeRecord{ResolvedRule: "D01", ResolutionPath: path, ResolutionSHA256: hx2(raw), ResolvedBy: "test-human"})
		assertR01(t, h, "resolution names its rule, slot sequence")
	})
	t.Run("relative-path", func(t *testing.T) {
		h := pausedHarness(t)
		path, sha := resolutionDoc(t, genuineResolution(h.state()))
		rel, err := filepath.Rel("/", path)
		if err != nil {
			t.Fatal(err)
		}
		forgeResume(t, h, ResumeRecord{ResolvedRule: "D01", ResolutionPath: rel, ResolutionSHA256: sha, ResolvedBy: "test-human"})
		assertR01(t, h, "absolute and clean")
		h2 := pausedHarness(t)
		p2, s2 := resolutionDoc(t, genuineResolution(h2.state()))
		r2, _ := filepath.Rel("/", p2)
		if err := h2.controller(nil).Resume(r2, s2, "test-human"); err == nil {
			t.Fatal("Resume accepted a relative resolution path")
		}
	})
}

// A genuine resolution recorded through Controller.Resume still works, is
// re-verified on every replay, and becomes R01 if the document later
// disappears or changes.
func TestDay9A1R01GenuineResolutionStillWorksAndIsReverified(t *testing.T) {
	h := pausedHarness(t)
	path, sha := resolutionDoc(t, genuineResolution(h.state()))
	if err := h.controller(nil).Resume(path, sha, "test-human"); err != nil {
		t.Fatal(err)
	}
	st := h.state()
	if st.Unresolved != nil || st.Aborted || st.ReplayStop != nil {
		t.Fatalf("genuine resolution not applied: %+v %+v", st.Unresolved, st.AbortStop)
	}
	if _, err := h.run(2, nil); err != nil {
		t.Fatalf("production did not continue after a genuine resolution: %v", err)
	}
	// The same document cannot resolve a later stop (another STOP entry).
	h.sim.DiskFreeGiB = 20
	if _, err := h.run(1, nil); !errors.Is(err, ErrStopped) {
		t.Fatal(err)
	}
	h.sim.DiskFreeGiB = 111
	h.humanResolve("")
	if err := h.controller(nil).Resume(path, sha, "test-human"); err == nil {
		t.Fatal("an old resolution document resolved a later stop")
	}
	h.humanResolve("D01")
	if _, err := h.run(1, nil); err != nil {
		t.Fatal(err)
	}
	// Changing the first document afterwards turns its RESUME into R01.
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"tampered":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	assertR01(t, h, "sha256 does not match")
}

// An unverified RESUME still consumes the open stop structurally: a second
// RESUME of the same stop is a replay violation (ErrLedger, H29), as it was
// before R01 (A7 C2k).
func TestDay9A1R01DuplicateResumeIsAReplayViolation(t *testing.T) {
	h := pausedHarness(t)
	rec := ResumeRecord{ResolvedRule: "D01", ResolutionPath: filepath.Join(t.TempDir(), "never-written.json"), ResolutionSHA256: strings.Repeat("a", 64), ResolvedBy: "test-human"}
	forgeResume(t, h, rec)
	if st := h.state(); !st.Aborted || st.AbortStop.Rule != "R01" {
		t.Fatalf("first unverified RESUME: %+v", st.AbortStop)
	}
	forgeResume(t, h, rec)
	if _, _, err := Status(h.root, ModeDryRun); !errors.Is(err, ErrLedger) {
		t.Fatalf("duplicate RESUME accepted by replay: %v", err)
	}
}
