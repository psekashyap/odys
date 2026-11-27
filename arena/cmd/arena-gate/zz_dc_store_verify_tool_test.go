package main

// DUAL-CADENCE CANDIDATE, gated scratch tool (skips without DC_ARCHIVE_ROOT):
// the candidate's own end-to-end checks on one sealed-shape episode, read
// only: the strict record decoder, the corpus bundle verifier (archive,
// BrainView, truth and phase-policy pins, brainview_5s_sha256 and the
// brainview_5s_status rule), the Factory archive readers and the
// evaluator-side Brain-plane verification.
//
//	DC_ARCHIVE_ROOT=<run/state/run/archive> DC_RECORD=<run/state/run/dataset/<id>.json> \
//	  go test -run TestDCStoreVerifyTool ./cmd/<gate>/

import (
	"errors"
	"os"
	"testing"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodestore"
)

func TestDCStoreVerifyTool(t *testing.T) {
	root, rec := os.Getenv("DC_ARCHIVE_ROOT"), os.Getenv("DC_RECORD")
	if root == "" {
		t.Skip("scratch tool: set DC_ARCHIVE_ROOT and DC_RECORD")
	}
	store, err := episodestore.NewLocalStore(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	m, err := dataset.Read(rec)
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	// The corpus-plane re-check is the verifier's last step and a
	// TRAINABLE-only gate; every pin it checks comes before it.
	corpus := "met"
	if err := bundleVerifier(store)(m); errors.Is(err, errCorpusPlanes) {
		corpus = "not met (TRAINABLE-only gate): " + err.Error()
	} else if err != nil {
		t.Fatalf("bundle verifier: %v", err)
	}
	if _, err := store.OpenBrain(m.EpisodeID); err != nil {
		t.Fatalf("OpenBrain: %v", err)
	}
	ev, err := store.OpenEvaluator(m.EpisodeID)
	if err != nil {
		t.Fatalf("OpenEvaluator: %v", err)
	}
	present, err := episodeharness.VerifyBrainView5s(ev)
	if err != nil || present != (m.BrainView5sSHA256 != "") {
		t.Fatalf("Brain plane: present %v err %v, record names %q", present, err, m.BrainView5sSHA256)
	}
	t.Logf("STORE_VERIFY_OK %s archive %s brainview_5s %q status %q corpus-planes %s", m.EpisodeID, m.ArchiveSHA256,
		m.BrainView5sSHA256, m.BrainView5sStatus, corpus)
}
