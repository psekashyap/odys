package episodestore

// DUAL-CADENCE CANDIDATE: the store result says whether the input's Brain
// plane is in the archive (ARCHIVED) or why it was dropped, and says nothing
// for an input without one.

import (
	"bytes"
	"crypto/sha256"
	"testing"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// dcIncompressible is n deterministic bytes zstd cannot shrink.
func dcIncompressible(n int) []byte {
	var out bytes.Buffer
	sum := sha256.Sum256([]byte("dc"))
	for out.Len() < n {
		out.Write(sum[:])
		sum = sha256.Sum256(sum[:])
	}

	return out.Bytes()[:n]
}

func TestDCStoreBrainPlaneStatus(t *testing.T) {
	s, _ := newStore(t, nil)
	if res := mustFinalize(t, s, fixture(t, dcEpisodeID)); res.BrainPlane5s != "" {
		t.Fatalf("an input without a Brain plane: status %q", res.BrainPlane5s)
	}
	s, _ = newStore(t, nil)
	if res := mustFinalize(t, s, dcDualFixture(t)); res.BrainPlane5s != brainview.Plane5sArchived {
		t.Fatalf("an archived Brain plane: status %q", res.BrainPlane5s)
	}

	// Over an entry bound (admit).
	s, _ = newStore(t, nil)
	in := dcDualFixture(t)
	in.Observations.BrainMetrics5s = bytes.Repeat([]byte("x"), 1<<20)
	s.contract.MaxEntryBytes = 1 << 19
	if res := mustFinalize(t, s, in); res.BrainPlane5s != brainview.Plane5sDroppedArchiveContract {
		t.Fatalf("entry over the contract: status %q", res.BrainPlane5s)
	}

	// Over the compressed-archive bound only.
	legacyStore, _ := newStore(t, nil)
	legacy := mustFinalize(t, legacyStore, fixture(t, dcEpisodeID))
	s, _ = newStore(t, nil)
	in = dcDualFixture(t)
	in.Observations.BrainMetrics5s = dcIncompressible(1 << 18)
	s.contract.MaxArchiveBytes = legacy.ArchiveSize + 4096
	res := mustFinalize(t, s, in)
	if res.BrainPlane5s != brainview.Plane5sDroppedArchiveContract || res.ArchiveSHA256 != legacy.ArchiveSHA256 {
		t.Fatalf("compressed archive over the contract: status %q, 72427b7 archive %v", res.BrainPlane5s,
			res.ArchiveSHA256 == legacy.ArchiveSHA256)
	}
	// An identical archive already complete keeps its status.
	again := mustFinalize(t, s, in)
	if !again.AlreadyFinalized || again.BrainPlane5s != brainview.Plane5sDroppedArchiveContract {
		t.Fatalf("re-finalize: already %v status %q", again.AlreadyFinalized, again.BrainPlane5s)
	}
}
