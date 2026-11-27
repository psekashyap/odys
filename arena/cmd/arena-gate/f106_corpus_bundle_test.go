package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

// archivedHealthy runs one real healthy episode over the fake world into the
// archive store and records its dataset manifest through the real admission
// path (assemble -> Decide -> Write).
func archivedHealthy(t *testing.T, store *episodestore.LocalStore, datasetDir, id string) dataset.Manifest {
	t.Helper()
	clock := harnesstest.NewScaledClock(250)
	journal, err := controlstate.NewFSStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	r := episodeharness.Runner{Registry: fault.NewRegistry(), Journal: journal, Store: store,
		Env: harnesstest.NewEnvironment(clock), Clock: clock}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := r.Run(ctx, sc, episodeharness.RunInput{EpisodeID: id, EpisodeSeed: 7})
	if err != nil || !res.Finalized() {
		t.Fatalf("run %s: %v", id, err)
	}
	// The fake world reports no traffic realization; a live world does.
	res.Traffic = episodeharness.TrafficRealization{PlannedRPS: 10, EffectiveRPS: 10, ObservedBaselineRPS: 10}
	entry, _ := episodeharness.LookupCatalogue(episodeharness.SHealthy)
	var o, e strings.Builder
	if code := admit(admission{label: entryLabel(entry), scenario: sc, result: res, archive: store,
		cleanupState: string(episode.EnvelopeComplete), seed: 7}, datasetDir, &o, &e); code != exitOK {
		t.Fatalf("admit %s: %d %s", id, code, e.String())
	}
	m, err := dataset.Read(filepath.Join(datasetDir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}

	return m
}

func plant(t *testing.T, dir string, m dataset.Manifest) {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, m.EpisodeID+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// F1-06 (and F1-08 through the real admission path): a real healthy
// episode, archived with its Kubernetes plane as the live collector reports
// it (a snapshot, INCOMPLETE by nature), is TRAINABLE and enters the corpus
// only because its referenced evidence bundle verifies. A structurally
// valid TRAINABLE manifest naming a missing, wrong or another episode's
// archive, BrainView, truth or phase policy is excluded.
func TestF106CorpusVerifiesTheReferencedEvidenceBundle(t *testing.T) {
	archiveDir, datasetDir := t.TempDir(), t.TempDir()
	store, err := episodestore.NewLocalStore(archiveDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := archivedHealthy(t, store, datasetDir, "ep-f106-a")
	b := archivedHealthy(t, store, datasetDir, "ep-f106-b")
	for _, m := range []dataset.Manifest{a, b} {
		if m.Decision.Disposition != dataset.Trainable {
			t.Fatalf("VALID_KUBERNETES_SNAPSHOT_ADMISSIBLE: real healthy episode %s is %+v (%v)", m.EpisodeID, m.Decision, m.Diagnostics)
		}
	}
	var o, e strings.Builder
	if code := corpus(datasetDir, archiveDir, &o, &e); code != exitOK || !strings.Contains(o.String(), "corpus\ttrainable=2\texcluded=0") {
		t.Fatalf("valid bundles: %d %q %q", code, o.String(), e.String())
	}

	forged := map[string]dataset.Manifest{}
	missing := a
	missing.EpisodeID = "ep-f106-missing"
	forged["missing archive"] = missing
	wrongArchive := a
	wrongArchive.ArchiveSHA256 = b.ArchiveSHA256
	forged["wrong archive"] = wrongArchive
	wrongView := a
	wrongView.BrainViewSHA256 = strings.Repeat("0", 64)
	forged["wrong brainview digest"] = wrongView
	wrongSeal := a
	wrongSeal.TruthSeal = b.TruthSeal
	forged["wrong truth seal"] = wrongSeal
	wrongDigest := a
	phases := *a.Phases
	phases.PolicyDigest = strings.Repeat("f", 64)
	wrongDigest.Phases = &phases
	forged["wrong phase-policy digest"] = wrongDigest
	tampered := a
	tp := *a.Phases
	tp.Policy.RecoveryConsecutive = 1
	tampered.Phases = &tp
	forged["phase policy altered under its digest"] = tampered
	cross := a
	cross.EpisodeID = b.EpisodeID
	forged["cross-episode reference"] = cross

	verify := bundleVerifier(store)
	for name, m := range forged {
		dir := t.TempDir()
		plant(t, dir, m)
		trainable, excluded, err := dataset.Corpus(dir, verify)
		if err != nil {
			t.Fatal(err)
		}
		want := dataset.ErrUnverifiedBundle
		if name == "wrong phase-policy digest" || name == "phase policy altered under its digest" {
			want = dataset.ErrInvalidManifest
		}
		if len(trainable) != 0 || len(excluded) != 1 || !errors.Is(excluded[0].Err, want) {
			t.Fatalf("STALE_OR_MISSING_EVIDENCE_BUNDLE_IN_CORPUS: %s: trainable %d excluded %+v", name, len(trainable), excluded)
		}
	}

	// The command refuses to list a corpus it cannot verify.
	o.Reset()
	e.Reset()
	if code := corpus(datasetDir, "", &o, &e); code != exitUsage || o.String() != "" {
		t.Fatalf("unverifiable corpus listed: %d %q", code, o.String())
	}
}
