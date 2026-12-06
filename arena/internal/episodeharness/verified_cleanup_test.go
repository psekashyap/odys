package episodeharness_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

// D6-AR-01 tests 5 and 6: cleanup destroys the world only after the
// archived evidence is verified, and does destroy it once it is.
func TestD6AR01CleanupDestroysOnlyAfterEvidenceIsVerified(t *testing.T) {
	for _, corruptArchive := range []bool{true, false} {
		r := newRig(t, f5)
		sc := e2(t, f5)
		res, err := r.run(sc, "ep-ar01")
		archived(t, r, sc, res, err)

		if corruptArchive {
			path := filepath.Join(r.storeRoot, "episodes", res.EpisodeID, "archive.tar.zst")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			raw[len(raw)/2] ^= 0xff
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}

		destroys := 0
		destroy := func(context.Context) error { destroys++; return nil }
		rec, err := episodeharness.Cleanup(context.Background(), r.store, res.Sealed, destroy)
		if corruptArchive {
			if err == nil || destroys != 0 {
				t.Fatalf("unverifiable evidence: err=%v destroys=%d; the world must be preserved", err, destroys)
			}
			continue
		}
		if err != nil || destroys != 1 || rec.State != episode.EnvelopeComplete {
			t.Fatalf("verified evidence: err=%v destroys=%d state=%s; the world must be destroyed once", err, destroys, rec.State)
		}
	}
}
