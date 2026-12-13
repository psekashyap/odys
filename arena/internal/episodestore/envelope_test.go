package episodestore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fsseam"
)

func snapshotDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = string(b)
	}

	return out
}

func envelopeFor(t *testing.T, in Input) *episode.RunEnvelope {
	t.Helper()
	env, err := episode.NewRunEnvelope(in.Sealed)
	if err != nil {
		t.Fatal(err)
	}

	return env
}

func TestRunEnvelopeStartsOnlyFromArchived(t *testing.T) {
	// The frozen constructor refuses anything but a sealed ARCHIVED episode.
	if _, err := episode.NewRunEnvelope(episode.SealedEpisode{}); err == nil {
		t.Fatal("envelope built from an unsealed episode")
	}

	s, _ := newStore(t, nil)
	in := fixture(t, testEpisodeID)
	env := envelopeFor(t, in)

	// No archive yet: the operational record cannot begin.
	if _, err := s.BeginEnvelope(ctxT(t), env); !errors.Is(err, ErrNotFinalized) {
		t.Fatalf("begin before finalize: %v", err)
	}
	mustFinalize(t, s, in)
	if err := env.Advance(episode.EnvelopeDestroying); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginEnvelope(ctxT(t), env); err == nil {
		t.Fatal("begin from DESTROYING accepted")
	}
	rec, err := s.BeginEnvelope(ctxT(t), envelopeFor(t, in))
	if err != nil || rec.State != episode.EnvelopeArchived || rec.Version != 1 || rec.Cleanup != "" {
		t.Fatalf("begin = %+v, %v", rec, err)
	}
	if _, err := s.BeginEnvelope(ctxT(t), envelopeFor(t, in)); !errors.Is(err, ErrEnvelopeExists) {
		t.Fatalf("second begin: %v", err)
	}
}

func TestRunEnvelopeCompletePath(t *testing.T) {
	s, _ := newStore(t, nil)
	in := fixture(t, testEpisodeID)
	res := mustFinalize(t, s, in)
	rec, err := s.BeginEnvelope(ctxT(t), envelopeFor(t, in))
	if err != nil || rec.ArchiveSHA256 != res.ArchiveSHA256 {
		t.Fatalf("%+v %v", rec, err)
	}
	for _, to := range []episode.EnvelopeState{episode.EnvelopeDestroying, episode.EnvelopeDestroyed, episode.EnvelopeComplete} {
		if rec, err = s.AdvanceEnvelope(ctxT(t), testEpisodeID, rec.Version, to); err != nil {
			t.Fatalf("-> %s: %v", to, err)
		}
	}
	if rec.State != episode.EnvelopeComplete || rec.Cleanup != episode.CleanupClean || rec.Version != 4 {
		t.Fatalf("%+v", rec)
	}
	want := []episode.EnvelopeState{episode.EnvelopeArchived, episode.EnvelopeDestroying, episode.EnvelopeDestroyed, episode.EnvelopeComplete}
	got, err := s.Envelope(testEpisodeID)
	if err != nil || len(got.History) != 4 {
		t.Fatalf("%+v %v", got, err)
	}
	for i := range want {
		if got.History[i] != want[i] {
			t.Fatalf("history %v", got.History)
		}
	}
	if _, err := s.AdvanceEnvelope(ctxT(t), testEpisodeID, got.Version, episode.EnvelopeFailedCleanup); err == nil {
		t.Fatal("COMPLETE is terminal")
	}
}

func TestRunEnvelopeFailedCleanupDoesNotTouchSealedEpisode(t *testing.T) {
	s, root := newStore(t, nil)
	in := fixture(t, testEpisodeID)
	mustFinalize(t, s, in)
	before := snapshotDir(t, epDir(root, testEpisodeID))
	evBefore, _ := s.OpenEvaluator(testEpisodeID)
	sealBefore, verdictBefore := evBefore.TruthSeal(), in.Sealed.Verdict().Validity

	rec, err := s.BeginEnvelope(ctxT(t), envelopeFor(t, in))
	if err != nil {
		t.Fatal(err)
	}
	if rec, err = s.AdvanceEnvelope(ctxT(t), testEpisodeID, rec.Version, episode.EnvelopeDestroying); err != nil {
		t.Fatal(err)
	}
	if rec, err = s.AdvanceEnvelope(ctxT(t), testEpisodeID, rec.Version, episode.EnvelopeFailedCleanup); err != nil {
		t.Fatal(err)
	}
	if rec.State != episode.EnvelopeFailedCleanup || rec.Cleanup != episode.CleanupFailed {
		t.Fatalf("%+v", rec)
	}
	if _, err := s.AdvanceEnvelope(ctxT(t), testEpisodeID, rec.Version, episode.EnvelopeDestroyed); err == nil {
		t.Fatal("FAILED_CLEANUP is terminal")
	}

	// The sealed archive is byte-identical and still valid; the truth seal is
	// unchanged; the episode's own verdict and state never moved.
	after := snapshotDir(t, epDir(root, testEpisodeID))
	for name, b := range before {
		if after[name] != b {
			t.Fatalf("%s changed during cleanup", name)
		}
	}
	if len(after) != len(before) {
		t.Fatal("cleanup added files to the sealed episode directory")
	}
	evAfter, err := s.OpenEvaluator(testEpisodeID)
	if err != nil || !evAfter.TruthSeal().Equal(sealBefore) {
		t.Fatalf("truth seal after cleanup failure: %v", err)
	}
	if in.Sealed.State() != episode.EpisodeArchived || in.Sealed.Verdict().Validity != verdictBefore || verdictBefore != episode.Valid {
		t.Fatal("episode validity/state changed")
	}
	if _, err := s.OpenBrain(testEpisodeID); err != nil {
		t.Fatal(err)
	}

	// Cleanup state lives only in the envelope record: not in the archive
	// members, and the record carries no truth, seal or verdict.
	archive, _ := os.ReadFile(filepath.Join(epDir(root, testEpisodeID), "archive.tar.zst"))
	members, _ := parseArchive(archive)
	for name, body := range members {
		for _, w := range []string{"FAILED_CLEANUP", "DESTROYING", "DESTROYED"} {
			if bytes.Contains(body, []byte(w)) {
				t.Fatalf("archive member %s carries envelope state %s", name, w)
			}
		}
	}
	raw, _ := os.ReadFile(filepath.Join(root, "envelopes", testEpisodeID+".json"))
	for _, w := range []string{sealBefore.String(), "truth", "validity", "verdict", "arm"} {
		if strings.Contains(strings.ToLower(string(raw)), strings.ToLower(w)) {
			t.Fatalf("envelope record mentions %q: %s", w, raw)
		}
	}
	if !strings.Contains(string(raw), `"cleanup":"FAILED_CLEANUP"`) {
		t.Fatalf("record %s", raw)
	}
}

func TestRunEnvelopeCASAndIllegalEdges(t *testing.T) {
	s, _ := newStore(t, nil)
	in := fixture(t, testEpisodeID)
	mustFinalize(t, s, in)
	rec, _ := s.BeginEnvelope(ctxT(t), envelopeFor(t, in))

	for _, to := range []episode.EnvelopeState{episode.EnvelopeDestroyed, episode.EnvelopeComplete, episode.EnvelopeArchived, "EXECUTING"} {
		if _, err := s.AdvanceEnvelope(ctxT(t), testEpisodeID, rec.Version, to); err == nil {
			t.Errorf("ARCHIVED -> %s accepted", to)
		}
	}
	if _, err := s.AdvanceEnvelope(ctxT(t), testEpisodeID, rec.Version, episode.EnvelopeDestroying); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdvanceEnvelope(ctxT(t), testEpisodeID, rec.Version, episode.EnvelopeFailedCleanup); !errors.Is(err, ErrEnvelopeVersion) {
		t.Fatalf("stale advance: %v", err)
	}
	if _, err := s.AdvanceEnvelope(ctxT(t), "ep-unknown", 1, episode.EnvelopeDestroying); !errors.Is(err, ErrEnvelopeNotFound) {
		t.Fatalf("unknown envelope: %v", err)
	}
	if _, err := s.Envelope("../x"); !errors.Is(err, ErrInvalidEpisode) {
		t.Fatalf("unsafe id: %v", err)
	}
}

func TestRunEnvelopeRecordSurvivesRestartAndRejectsCorruption(t *testing.T) {
	s, root := newStore(t, nil)
	in := fixture(t, testEpisodeID)
	mustFinalize(t, s, in)
	rec, _ := s.BeginEnvelope(ctxT(t), envelopeFor(t, in))
	rec, _ = s.AdvanceEnvelope(ctxT(t), testEpisodeID, rec.Version, episode.EnvelopeDestroying)

	fresh, err := NewLocalStore(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := fresh.Envelope(testEpisodeID)
	if err != nil || got.State != episode.EnvelopeDestroying || got.Version != rec.Version {
		t.Fatalf("%+v %v", got, err)
	}

	p := filepath.Join(root, "envelopes", testEpisodeID+".json")
	good, _ := os.ReadFile(p)
	for name, body := range map[string]string{
		"unknown state":   strings.Replace(string(good), `"state":"DESTROYING"`, `"state":"EXECUTING"`, 1),
		"skipped edge":    strings.Replace(string(good), `"history":["ARCHIVED","DESTROYING"]`, `"history":["ARCHIVED","COMPLETE","DESTROYING"]`, 1),
		"wrong cleanup":   strings.Replace(string(good), `"version"`, `"cleanup":"CLEAN","version"`, 1),
		"other episode":   strings.Replace(string(good), testEpisodeID, "ep-other", 1),
		"zero version":    strings.Replace(string(good), `"version":2`, `"version":0`, 1),
		"unknown field":   strings.Replace(string(good), `"version"`, `"x":1,"version"`, 1),
		"truncated":       string(good[:len(good)/2]),
		"history not end": strings.Replace(string(good), `"state":"DESTROYING"`, `"state":"DESTROYED"`, 1),
	} {
		_ = os.WriteFile(p, []byte(body), 0o600)
		if _, err := fresh.Envelope(testEpisodeID); err == nil {
			t.Errorf("%s: corrupt envelope record accepted", name)
		}
	}
}

func TestRunEnvelopeWriteFailurePreservesPreviousRecord(t *testing.T) {
	for _, kind := range []fsseam.Kind{fsseam.OpCreateTemp, fsseam.OpWrite, fsseam.OpSync, fsseam.OpRename} {
		t.Run(string(kind), func(t *testing.T) {
			armed := false
			s, root := newStore(t, func(op fsseam.Op) error {
				if armed && op.Kind == kind && strings.Contains(op.Path, "envelopes") {
					return fsseam.ErrInjected
				}

				return nil
			})
			in := fixture(t, testEpisodeID)
			mustFinalize(t, s, in)
			rec, err := s.BeginEnvelope(ctxT(t), envelopeFor(t, in))
			if err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(filepath.Join(root, "envelopes", testEpisodeID+".json"))

			armed = true
			if _, err := s.AdvanceEnvelope(ctxT(t), testEpisodeID, rec.Version, episode.EnvelopeDestroying); !errors.Is(err, fsseam.ErrInjected) {
				t.Fatalf("err = %v", err)
			}
			armed = false
			after, _ := os.ReadFile(filepath.Join(root, "envelopes", testEpisodeID+".json"))
			if !bytes.Equal(before, after) {
				t.Fatal("record changed by failed write")
			}
			if got, err := s.Envelope(testEpisodeID); err != nil || got.Version != 1 {
				t.Fatalf("%+v %v", got, err)
			}
			if _, err := s.AdvanceEnvelope(ctxT(t), testEpisodeID, rec.Version, episode.EnvelopeDestroying); err != nil {
				t.Fatalf("retry: %v", err)
			}
		})
	}
}

func TestNoEpisodeStateWasAdded(t *testing.T) {
	want := []string{"CREATED", "MATERIALIZED", "DEPLOYING", "READY", "WARMING", "BASELINE_CAPTURED",
		"TRUTH_SEALED", "OBSERVING", "RECOVERY_OBSERVING", "VALIDATING", "ARCHIVING", "ARCHIVED"}
	path := episode.EpisodePath()
	if len(path) != len(want) {
		t.Fatalf("path %v", path)
	}
	for i, s := range path {
		if string(s) != want[i] {
			t.Fatalf("path[%d] = %s", i, s)
		}
	}
	for _, s := range []episode.EnvelopeState{episode.EnvelopeArchived, episode.EnvelopeDestroying, episode.EnvelopeDestroyed, episode.EnvelopeComplete, episode.EnvelopeFailedCleanup} {
		if !s.Valid() {
			t.Fatalf("%s invalid", s)
		}
	}
	if episode.EnvelopeState("EXECUTING").Valid() || episode.EnvelopeTransitionAllowed(episode.EnvelopeArchived, episode.EnvelopeComplete) {
		t.Fatal("envelope table widened")
	}
}
