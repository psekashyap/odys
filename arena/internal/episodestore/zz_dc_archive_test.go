package episodestore

// DUAL-CADENCE CANDIDATE: the optional Brain plane of an archive. Its two
// entries never change a Factory entry, the Brain-safe reader still returns
// only brain/brainview.json, and a Brain plane the contract cannot hold is
// dropped rather than costing the Factory archive.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainexport"
	"github.com/psekashyap/odys/arena/internal/brainview"
)

const dcEpisodeID = "ep-0123456789abcdef0123"

func dcBrainView5s(t *testing.T) *brainview.BrainView5s {
	t.Helper()
	from := t0.Add(-15 * time.Second)
	v, err := brainview.BuildBrain5s(brainview.Input{
		Window: brainview.Window{Start: t0, End: t0.Add(10 * time.Minute)},
		Metrics: brainview.MetricInput{Capture: brainview.Capture{Status: brainview.CaptureComplete}, Series: []brainview.RawSeries{{
			Labels:  map[string]string{"__name__": "downstream_attempts_total", "service": "svc-001", "call_slot": "r0", "attempt": "retry"},
			Samples: []brainview.RawSample{{At: t0.Add(-10 * time.Second), Value: "1"}, {At: t0.Add(5 * time.Second), Value: "2"}},
		}}},
	}, &from)
	if err != nil {
		t.Fatal(err)
	}

	return &v
}

func dcDualFixture(t *testing.T) Input {
	in := fixture(t, dcEpisodeID)
	in.BrainView5s = dcBrainView5s(t)
	in.Observations.BrainMetrics5s = []byte(`{"raw":"brain-metrics-5s"}`)

	return in
}

func TestDCBrainPlaneEntriesNeverChangeAFactoryEntry(t *testing.T) {
	legacyStore, legacyRoot := newStore(t, nil)
	mustFinalize(t, legacyStore, fixture(t, dcEpisodeID))
	dualStore, dualRoot := newStore(t, nil)
	in := dcDualFixture(t)
	mustFinalize(t, dualStore, in)

	lev, err := legacyStore.OpenEvaluator(dcEpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	dev, err := dualStore.OpenEvaluator(dcEpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	legacy := map[string]ManifestEntry{}
	for _, e := range lev.Manifest().Entries {
		legacy[e.Path] = e
	}
	extra := map[string]Class{}
	for _, e := range dev.Manifest().Entries {
		if l, ok := legacy[e.Path]; ok {
			if l != e {
				t.Fatalf("Factory entry %s changed: %+v vs %+v", e.Path, l, e)
			}
			delete(legacy, e.Path)

			continue
		}
		extra[e.Path] = e.Class
	}
	if len(legacy) != 0 || len(extra) != 2 || extra[EntryBrainView5s] != ClassBrain || extra[EntryObsBrainMetrics5s] != ClassEvaluator {
		t.Fatalf("missing Factory entries %v; added %v", legacy, extra)
	}

	// The Brain-safe reader returns only the Factory view.
	lb, _ := legacyStore.OpenBrain(dcEpisodeID)
	db, err := dualStore.OpenBrain(dcEpisodeID)
	if err != nil || !bytes.Equal(lb.BrainViewJSON(), db.BrainViewJSON()) {
		t.Fatalf("OpenBrain on a dual-cadence archive: %v", err)
	}
	want5s, _ := brainview.MarshalBrain5s(*in.BrainView5s)
	if got, ok := dev.BrainView5sJSON(); !ok || !bytes.Equal(got, want5s) {
		t.Fatal("the archived BRAIN_5S view is not the input's canonical bytes")
	}
	if got, ok := dev.Observation(PlaneBrainMetrics5s); !ok || !bytes.Equal(got, in.Observations.BrainMetrics5s) {
		t.Fatal("the Brain-plane raw record is not archived")
	}
	if _, ok := lev.BrainView5sJSON(); ok {
		t.Fatal("a 72427b7 archive has a BRAIN_5S view")
	}

	// brainexport: the Factory view unchanged on both archives; the 5 s
	// view only from the dual-cadence one.
	le, err := brainexport.ReadBrainView(legacyRoot, dcEpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	de, err := brainexport.ReadBrainView(dualRoot, dcEpisodeID)
	if err != nil || !bytes.Equal(le.Raw, de.Raw) || le.BrainViewSHA256 != de.BrainViewSHA256 {
		t.Fatalf("brainexport Factory view on a dual-cadence archive: %v", err)
	}
	// R2 M2: the 5 s reader needs the dataset record's authorization.
	auth := brainexport.Plane5sAuthorization{EpisodeID: dcEpisodeID, ArchiveSHA256: dev.ArchiveSHA256(),
		Status: string(brainview.Plane5sArchived), BrainView5sSHA256: sumHex(want5s)}
	d5, err := brainexport.ReadBrainView5s(dualRoot, auth)
	if err != nil || !bytes.Equal(d5.Raw, want5s) {
		t.Fatalf("brainexport BRAIN_5S view: %v", err)
	}
	auth.ArchiveSHA256 = lev.ArchiveSHA256()
	if _, err := brainexport.ReadBrainView5s(legacyRoot, auth); !errors.Is(err, brainexport.ErrArchive) {
		t.Fatalf("a 72427b7 archive yielded a 5 s view: %v", err)
	}
	if err := brainexport.CheckAllowlisted(want5s); !errors.Is(err, brainexport.ErrNotAllowlisted) {
		t.Fatal("a BRAIN_5S view passed the FACTORY allowlist")
	}
}

func TestDCBrainPlaneIsBothEntriesOrNeither(t *testing.T) {
	s, _ := newStore(t, nil)
	in := fixture(t, dcEpisodeID)
	in.BrainView5s = dcBrainView5s(t)
	if _, err := s.Finalize(ctxT(t), in); err == nil {
		t.Fatal("a 5 s view without its raw record was archived")
	}
	in = fixture(t, dcEpisodeID)
	in.Observations.BrainMetrics5s = []byte(`{}`)
	if _, err := s.Finalize(ctxT(t), in); err == nil {
		t.Fatal("a raw Brain record without its view was archived")
	}
}

// A Brain plane the archive contract cannot hold is dropped: the archive
// is then the 72427b7 archive byte for byte.
func TestDCBrainPlaneOverTheContractIsDroppedNotTheEpisode(t *testing.T) {
	legacyStore, _ := newStore(t, nil)
	legacy := mustFinalize(t, legacyStore, fixture(t, dcEpisodeID))

	s, _ := newStore(t, nil)
	in := dcDualFixture(t)
	in.Observations.BrainMetrics5s = bytes.Repeat([]byte("x"), 1<<20)
	s.contract.MaxEntryBytes = 1 << 19
	res := mustFinalize(t, s, in)
	if res.ArchiveSHA256 != legacy.ArchiveSHA256 {
		t.Fatal("the archive without its dropped Brain plane is not the 72427b7 archive")
	}
	ev, err := s.OpenEvaluator(dcEpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ev.BrainView5sJSON(); ok {
		t.Fatal("the Brain plane over the contract was archived")
	}
}

// The Factory readers never depend on the 5 s view's content: an archive
// whose 5 s view is digest-consistent but not a valid BRAIN_5S view still
// opens for every Factory reader, and only the 5 s readers refuse it.
func TestDCFactoryReadersDoNotDependOnTheBrainView(t *testing.T) {
	s, _ := newStore(t, nil)
	in := fixture(t, dcEpisodeID)
	_, entries, err := s.collect(in)
	if err != nil {
		t.Fatal(err)
	}
	entries[EntryBrainView5s] = []byte(`{"not":"a brainview"}`)
	entries[EntryObsBrainMetrics5s] = []byte(`{}`)
	archive, _, err := buildArchive(dcEpisodeID, in.Truth.Seal().String(), entries)
	if err != nil {
		t.Fatal(err)
	}
	sha := sumHex(archive)
	dir := s.episodeDir(dcEpisodeID)
	marker, _ := marshalJSON(completionMarker{SchemaVersion: markerSchema, EpisodeID: dcEpisodeID, ArchiveSchema: ArchiveSchema,
		ArchiveSHA256: sha, ArchiveSize: int64(len(archive))})
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{archiveFile: archive, sidecarFile: sidecarBytes(sha), markerFile: marker} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.OpenBrain(dcEpisodeID); err != nil {
		t.Fatalf("OpenBrain: %v", err)
	}
	ev, err := s.OpenEvaluator(dcEpisodeID)
	if err != nil {
		t.Fatalf("OpenEvaluator: %v", err)
	}
	if _, ok := ev.BrainView5sJSON(); ok {
		t.Fatal("an invalid 5 s view was returned")
	}
}
