package episodestore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/psekashyap/odys/arena/internal/fsseam"
)

// nth fails the n-th (1-based) operation of kind whose path contains sub,
// exactly once.
func nth(kind fsseam.Kind, sub string, n int) func(fsseam.Op) error {
	var seen atomic.Int32

	return func(op fsseam.Op) error {
		if op.Kind != kind || !strings.Contains(op.Path, sub) {
			return nil
		}
		if int(seen.Add(1)) == n {
			return fsseam.ErrInjected
		}

		return nil
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

type failCase struct {
	name string
	kind fsseam.Kind
	sub  string
	n    int
}

// Directory fsyncs under episodes/, in order: the episodes/<id> entry in
// episodes/ (CP7), then episodes/<id> after guard, archive, sidecar, marker,
// commit (guard removal). staging/ gets its staging/<id> entry synced first.
var failMatrix = []failCase{
	{"episode directory entry fsync", fsseam.OpSyncDir, "episodes", 1},
	{"stage-area directory entry fsync", fsseam.OpSyncDir, "staging", 1},
	{"guard create", fsseam.OpCreateTemp, "FINALIZING.", 1},
	{"guard write", fsseam.OpWrite, "FINALIZING.", 1},
	{"guard fsync", fsseam.OpSync, "FINALIZING.", 1},
	{"guard rename", fsseam.OpRename, "FINALIZING", 1},
	{"guard dir fsync", fsseam.OpSyncDir, "episodes", 2},
	{"archive temp create", fsseam.OpCreateTemp, "archive.tar.zst.", 1},
	{"archive write", fsseam.OpWrite, "archive.tar.zst.", 1},
	{"archive fsync", fsseam.OpSync, "archive.tar.zst.", 1},
	{"archive close", fsseam.OpClose, "archive.tar.zst.", 1},
	{"archive rename", fsseam.OpRename, "archive.tar.zst", 1},
	{"archive dir fsync", fsseam.OpSyncDir, "episodes", 3},
	{"sidecar create", fsseam.OpCreateTemp, "archive.sha256.", 1},
	{"sidecar write", fsseam.OpWrite, "archive.sha256.", 1},
	{"sidecar fsync", fsseam.OpSync, "archive.sha256.", 1},
	{"sidecar rename", fsseam.OpRename, "archive.sha256", 1},
	{"sidecar dir fsync", fsseam.OpSyncDir, "episodes", 4},
	{"completion create", fsseam.OpCreateTemp, "COMPLETE.", 1},
	{"completion write", fsseam.OpWrite, "COMPLETE.", 1},
	{"completion fsync", fsseam.OpSync, "COMPLETE.", 1},
	{"completion rename", fsseam.OpRename, "COMPLETE", 1},
	{"completion dir fsync", fsseam.OpSyncDir, "episodes", 5},
	{"commit guard removal", fsseam.OpRemove, "FINALIZING", 1},
	{"commit dir fsync", fsseam.OpSyncDir, "episodes", 6},
}

func requireNotFinalized(t *testing.T, dir, id string) {
	t.Helper()
	fresh, err := NewLocalStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.OpenBrain(id); !errors.Is(err, ErrNotFinalized) {
		t.Fatalf("fresh OpenBrain = %v, want ErrNotFinalized", err)
	}
	if _, err := fresh.OpenEvaluator(id); !errors.Is(err, ErrNotFinalized) {
		t.Fatalf("fresh OpenEvaluator = %v, want ErrNotFinalized", err)
	}
	if _, err := fresh.BeginEnvelope(ctxT(t), envelopeFor(t, fixture(t, id))); !errors.Is(err, ErrNotFinalized) {
		t.Fatalf("envelope began on an unfinalized episode: %v", err)
	}
}

func TestArchiveFailureMatrixNeverFalselyComplete(t *testing.T) {
	for _, c := range failMatrix {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			// A previously finalized, unrelated episode must be untouched.
			clean, err := NewLocalStore(dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			mustFinalize(t, clean, fixture(t, "ep-cp6-prior"))
			priorBefore, _ := os.ReadFile(filepath.Join(epDir(dir, "ep-cp6-prior"), "archive.tar.zst"))

			s, err := NewLocalStore(dir, fsseam.Faulty{Inner: fsseam.OS{}, Hook: nth(c.kind, c.sub, c.n)})
			if err != nil {
				t.Fatal(err)
			}
			in := fixture(t, testEpisodeID)
			res, err := s.Finalize(ctxT(t), in)
			if !errors.Is(err, fsseam.ErrInjected) {
				t.Fatalf("err = %v, want the injected failure", err)
			}
			if res != (Result{}) {
				t.Fatalf("failed finalize returned a result: %+v", res)
			}

			// Persistent state, observed by a brand-new store: not finalized.
			requireNotFinalized(t, dir, testEpisodeID)
			if _, err := s.OpenEvaluator(testEpisodeID); !errors.Is(err, ErrNotFinalized) {
				t.Fatalf("same-store OpenEvaluator = %v", err)
			}

			priorAfter, _ := os.ReadFile(filepath.Join(epDir(dir, "ep-cp6-prior"), "archive.tar.zst"))
			if string(priorBefore) != string(priorAfter) {
				t.Fatal("previously finalized archive changed")
			}
			if _, err := s.OpenEvaluator("ep-cp6-prior"); err != nil {
				t.Fatalf("prior archive unreadable: %v", err)
			}

			// Retry (the fault fires once) completes; a fresh store agrees.
			res, err = s.Finalize(ctxT(t), in)
			if err != nil || res.AlreadyFinalized {
				t.Fatalf("retry: %+v, %v", res, err)
			}
			fresh, _ := NewLocalStore(dir, nil)
			ev, err := fresh.OpenEvaluator(testEpisodeID)
			if err != nil || ev.ArchiveSHA256() != res.ArchiveSHA256 || !ev.TruthSeal().Equal(in.Truth.Seal()) {
				t.Fatalf("after retry: %v", err)
			}
			if _, err := fresh.OpenBrain(testEpisodeID); err != nil {
				t.Fatal(err)
			}
			if exists(filepath.Join(epDir(dir, testEpisodeID), "FINALIZING")) {
				t.Fatal("commit guard left behind after successful retry")
			}
			if staged, _ := os.ReadDir(filepath.Join(dir, "staging", testEpisodeID)); len(staged) != 0 {
				t.Fatalf("temp files left in staging: %v", staged)
			}
		})
	}
}

// Archive and sidecar durable, COMPLETE written, failure at the completion
// publication / directory durability boundary: not finalized for any store,
// in memory or not; an identical retry commits.
func TestCompletionDirFsyncFailureIsNotFinalizedForFreshStores(t *testing.T) {
	dir := t.TempDir()
	faulty, err := NewLocalStore(dir, fsseam.Faulty{Inner: fsseam.OS{}, Hook: nth(fsseam.OpSyncDir, "episodes", 5)})
	if err != nil {
		t.Fatal(err)
	}
	in := fixture(t, testEpisodeID)
	res, err := faulty.Finalize(ctxT(t), in)
	if !errors.Is(err, fsseam.ErrInjected) || res != (Result{}) {
		t.Fatalf("Finalize = %+v, %v", res, err)
	}
	d := epDir(dir, testEpisodeID)
	if !exists(filepath.Join(d, "archive.tar.zst")) || !exists(filepath.Join(d, "archive.sha256")) || !exists(filepath.Join(d, "COMPLETE")) {
		t.Fatal("precondition: archive, sidecar and a visible COMPLETE file")
	}

	requireNotFinalized(t, dir, testEpisodeID)

	retry, err := NewLocalStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A different archive for the same episode is fine while nothing is
	// authoritative only if it is the same input; a conflicting one must
	// still not survive once committed (checked below).
	got, err := retry.Finalize(ctxT(t), in)
	if err != nil || got.AlreadyFinalized {
		t.Fatalf("retry = %+v, %v", got, err)
	}

	another, _ := NewLocalStore(dir, nil)
	br, err := another.OpenBrain(testEpisodeID)
	if err != nil || len(br.BrainViewJSON()) == 0 {
		t.Fatalf("OpenBrain after retry: %v", err)
	}
	ev, err := another.OpenEvaluator(testEpisodeID)
	if err != nil {
		t.Fatalf("OpenEvaluator after retry: %v", err)
	}
	archive, _ := os.ReadFile(filepath.Join(d, "archive.tar.zst"))
	if ev.ArchiveSHA256() != sumHex(archive) || ev.ArchiveSHA256() != got.ArchiveSHA256 {
		t.Fatal("archive SHA mismatch")
	}
	if !ev.TruthSeal().Equal(in.Truth.Seal()) || !bytes.Equal(ev.Truth().Canonical(), in.Truth.Canonical()) {
		t.Fatal("truth seal no longer verifies")
	}

	// Committed: different content is now rejected and nothing is overwritten.
	other := in
	other.Observations.Logs = []byte(`{"raw":"different"}`)
	if _, err := another.Finalize(ctxT(t), other); !errors.Is(err, ErrConflictingArchive) {
		t.Fatalf("conflicting finalize after commit: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(d, "archive.tar.zst"))
	if !bytes.Equal(archive, after) {
		t.Fatal("committed archive overwritten")
	}
}

// The two dangerous states called out in the contract.
func TestArchiveRenamedButSidecarFailsIsNotComplete(t *testing.T) {
	s, dir := newStore(t, nth(fsseam.OpSync, "archive.sha256.", 1))
	if _, err := s.Finalize(ctxT(t), fixture(t, testEpisodeID)); err == nil {
		t.Fatal("expected failure")
	}
	d := epDir(dir, testEpisodeID)
	if !exists(filepath.Join(d, "archive.tar.zst")) || exists(filepath.Join(d, "COMPLETE")) || exists(filepath.Join(d, "archive.sha256")) {
		t.Fatal("expected archive present, no sidecar, no marker")
	}
	if _, err := s.OpenEvaluator(testEpisodeID); !errors.Is(err, ErrNotFinalized) {
		t.Fatalf("err = %v", err)
	}
}

func TestArchiveAndSidecarDurableButMarkerFailsIsNotComplete(t *testing.T) {
	s, dir := newStore(t, nth(fsseam.OpWrite, "COMPLETE.", 1))
	if _, err := s.Finalize(ctxT(t), fixture(t, testEpisodeID)); err == nil {
		t.Fatal("expected failure")
	}
	d := epDir(dir, testEpisodeID)
	if !exists(filepath.Join(d, "archive.tar.zst")) || !exists(filepath.Join(d, "archive.sha256")) || exists(filepath.Join(d, "COMPLETE")) {
		t.Fatal("expected archive + sidecar, no marker")
	}
	if _, err := s.OpenBrain(testEpisodeID); !errors.Is(err, ErrNotFinalized) {
		t.Fatalf("err = %v", err)
	}
}

// A retry of a failed finalize with different content is fine while nothing
// is complete, and the resulting archive is exactly the new content.
func TestIncompleteArchiveMayBeReplacedButCompleteMayNot(t *testing.T) {
	s, dir := newStore(t, nth(fsseam.OpWrite, "COMPLETE.", 1))
	if _, err := s.Finalize(ctxT(t), fixture(t, testEpisodeID)); err == nil {
		t.Fatal("expected failure")
	}
	other := fixture(t, testEpisodeID)
	other.Observations.Logs = []byte(`{"raw":"second attempt"}`)
	if _, err := s.Finalize(ctxT(t), other); err != nil {
		t.Fatalf("replace incomplete: %v", err)
	}
	ev, err := s.OpenEvaluator(testEpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	if logs, _ := ev.Observation(PlaneLogs); string(logs) != `{"raw":"second attempt"}` {
		t.Fatalf("logs %q", logs)
	}
	_ = dir
}

func TestStaleTempFilesFromInterruptedAttemptAreCleared(t *testing.T) {
	s, dir := newStore(t, nil)
	stage := filepath.Join(dir, "staging", testEpisodeID)
	_ = os.MkdirAll(stage, 0o700)
	_ = os.WriteFile(filepath.Join(stage, "archive.tar.zst.999.tmp"), []byte("half"), 0o600)
	mustFinalize(t, s, fixture(t, testEpisodeID))
	if staged, _ := os.ReadDir(stage); len(staged) != 0 {
		t.Fatalf("stale temps remain: %v", staged)
	}
}
