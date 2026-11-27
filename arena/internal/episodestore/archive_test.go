package episodestore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fsseam"
)

func epDir(root, id string) string { return filepath.Join(root, "episodes", id) }

func TestFinalizeProducesOneArchiveSidecarAndMarker(t *testing.T) {
	s, root := newStore(t, nil)
	res := mustFinalize(t, s, fixture(t, testEpisodeID))

	entries, err := os.ReadDir(epDir(root, testEpisodeID))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if !reflect.DeepEqual(names, []string{"COMPLETE", "archive.sha256", "archive.tar.zst"}) {
		t.Fatalf("final dir = %v", names)
	}
	if staged, _ := os.ReadDir(filepath.Join(root, "staging", testEpisodeID)); len(staged) != 0 {
		t.Fatalf("staging not clean: %v", staged)
	}

	archive, _ := os.ReadFile(filepath.Join(epDir(root, testEpisodeID), "archive.tar.zst"))
	if res.ArchiveSHA256 != sumHex(archive) || res.ArchiveSize != int64(len(archive)) || res.AlreadyFinalized {
		t.Fatalf("result %+v", res)
	}
	sidecar, _ := os.ReadFile(filepath.Join(epDir(root, testEpisodeID), "archive.sha256"))
	if string(sidecar) != sumHex(archive)+"  archive.tar.zst\n" {
		t.Fatalf("sidecar %q", sidecar)
	}
}

// The order of durable operations is: archive fsync -> rename -> dir fsync,
// sidecar the same, and the completion marker's rename is the last rename.
func TestFinalizeOperationOrderMarkerLast(t *testing.T) {
	var mu sync.Mutex
	var ops []fsseam.Op
	s, _ := newStore(t, func(op fsseam.Op) error {
		mu.Lock()
		defer mu.Unlock()
		ops = append(ops, op)

		return nil
	})
	mu.Lock()
	ops = nil
	mu.Unlock()
	mustFinalize(t, s, fixture(t, testEpisodeID))

	idx := func(kind fsseam.Kind, sub string) int {
		for i, op := range ops {
			if op.Kind == kind && strings.Contains(op.Path, sub) {
				return i
			}
		}

		return -1
	}
	lastRename := -1
	for i, op := range ops {
		if op.Kind == fsseam.OpRename {
			lastRename = i
		}
	}
	after := func(kind fsseam.Kind, sub string, from int) int {
		for i := from + 1; i < len(ops); i++ {
			if ops[i].Kind == kind && strings.Contains(ops[i].Path, sub) {
				return i
			}
		}

		return -1
	}
	guardRename := idx(fsseam.OpRename, "FINALIZING")
	archRename := idx(fsseam.OpRename, "archive.tar.zst")
	sideRename := idx(fsseam.OpRename, "archive.sha256")
	markRename := idx(fsseam.OpRename, "COMPLETE")
	steps := []int{
		guardRename, after(fsseam.OpSyncDir, "episodes", guardRename),
		idx(fsseam.OpSync, "archive.tar.zst."), archRename, after(fsseam.OpSyncDir, "episodes", archRename),
		idx(fsseam.OpSync, "archive.sha256."), sideRename, after(fsseam.OpSyncDir, "episodes", sideRename),
		idx(fsseam.OpSync, "COMPLETE."), markRename, after(fsseam.OpSyncDir, "episodes", markRename),
		idx(fsseam.OpRemove, "FINALIZING"),
	}
	steps = append(steps, after(fsseam.OpSyncDir, "episodes", steps[len(steps)-1]))
	if !sort.IntsAreSorted(steps) {
		t.Fatalf("steps out of order: %v\n%v", steps, ops)
	}
	for _, i := range steps {
		if i < 0 {
			t.Fatalf("missing step: %v", steps)
		}
	}
	if lastRename != markRename || ops[lastRename].Path != filepath.Join(epDir(mustAbs(t, ops), testEpisodeID), "COMPLETE") {
		t.Fatalf("last rename is %s", ops[lastRename].Path)
	}
	// Every rename is followed by a directory fsync before the next rename.
	pending := false
	for _, op := range ops {
		switch op.Kind {
		case fsseam.OpRename:
			if pending {
				t.Fatalf("rename before the previous rename's directory fsync: %v", ops)
			}
			pending = true
		case fsseam.OpSyncDir:
			pending = false
		}
	}
}

func mustAbs(t *testing.T, ops []fsseam.Op) string {
	t.Helper()
	for _, op := range ops {
		if op.Kind == fsseam.OpRename && strings.HasSuffix(op.Path, "archive.tar.zst") {
			return filepath.Dir(filepath.Dir(filepath.Dir(op.Path)))
		}
	}
	t.Fatal("no archive rename")

	return ""
}

func TestArchiveSHAAndTruthSealAreDistinctAndIndependent(t *testing.T) {
	s, root := newStore(t, nil)
	in := fixture(t, testEpisodeID)
	res := mustFinalize(t, s, in)
	ev, err := s.OpenEvaluator(testEpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	if ev.TruthSeal().String() == "sha256:"+res.ArchiveSHA256 || strings.Contains(res.ArchiveSHA256, ev.TruthSeal().String()) {
		t.Fatal("truth seal and archive SHA are the same value")
	}
	if !ev.TruthSeal().Equal(in.Truth.Seal()) || !bytes.Equal(ev.Truth().Canonical(), in.Truth.Canonical()) {
		t.Fatal("archived truth is not exactly the CP5 canonical bytes and seal")
	}
	if ev.ArchiveSHA256() != res.ArchiveSHA256 {
		t.Fatal("reader archive SHA differs")
	}

	// The archive does not contain its own digest.
	archive, _ := os.ReadFile(filepath.Join(epDir(root, testEpisodeID), "archive.tar.zst"))
	members, err := parseArchive(archive)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range members {
		if bytes.Contains(body, []byte(res.ArchiveSHA256)) {
			t.Fatalf("archive member %s embeds the archive SHA", name)
		}
	}

	// A different BrainView changes the archive SHA but never the truth seal.
	other := fixture(t, "ep-cp6-0002")
	other.BrainView = brainView(t, 11*time.Minute)
	s2, _ := newStore(t, nil)
	r2 := mustFinalize(t, s2, other)
	other2 := fixture(t, "ep-cp6-0002")
	s3, _ := newStore(t, nil)
	r3 := mustFinalize(t, s3, other2)
	if r2.ArchiveSHA256 == r3.ArchiveSHA256 || !r2.TruthSeal.Equal(r3.TruthSeal) {
		t.Fatalf("BrainView change must move the archive SHA only (%s/%s, %s/%s)", r2.ArchiveSHA256, r3.ArchiveSHA256, r2.TruthSeal, r3.TruthSeal)
	}
}

func TestBrainReaderReadsBrainViewOnly(t *testing.T) {
	s, _ := newStore(t, nil)
	in := fixture(t, testEpisodeID)
	mustFinalize(t, s, in)

	br, err := s.OpenBrain(testEpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := brainview.Marshal(in.BrainView)
	if !bytes.Equal(br.BrainViewJSON(), want) {
		t.Fatal("brain view bytes differ")
	}
	if got, err := brainview.Marshal(br.BrainView()); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("decoded view does not round trip: %v", err)
	}

	// Type-level separation: the only exported surface is the BrainView.
	typ := reflect.TypeOf(br)
	var methods []string
	for i := 0; i < typ.NumMethod(); i++ {
		methods = append(methods, typ.Method(i).Name)
	}
	if !reflect.DeepEqual(methods, []string{"BrainView", "BrainViewJSON"}) {
		t.Fatalf("BrainArchive methods = %v", methods)
	}
	st := typ.Elem()
	for i := 0; i < st.NumField(); i++ {
		if ft := st.Field(i).Type; ft != reflect.TypeOf(brainview.BrainView{}) && ft != reflect.TypeOf([]byte(nil)) {
			t.Fatalf("BrainArchive holds %s", ft)
		}
	}
	for _, secret := range []string{
		in.Truth.Seal().String(), sentinelProviderRef, sentinelFault, testEpisodeID, "FAULTED", "424242", "737373",
		"orders-db", "recovery", "idempot", "truth", "outcome", "validity",
	} {
		if bytes.Contains(bytes.ToLower(br.BrainViewJSON()), bytes.ToLower([]byte(secret))) {
			t.Errorf("BrainView bytes contain %q", secret)
		}
	}
}

func TestEvaluatorReaderReadsTruthOutcomeAndObservations(t *testing.T) {
	s, _ := newStore(t, nil)
	in := fixture(t, testEpisodeID)
	mustFinalize(t, s, in)
	ev, err := s.OpenEvaluator(testEpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Truth().Truth().EpisodeID != testEpisodeID || len(ev.Truth().Truth().Faults) != 2 {
		t.Fatalf("truth %+v", ev.Truth().Truth())
	}
	wantOutcome, _ := evaluator.MarshalOutcome(in.Outcome)
	if !bytes.Equal(ev.OutcomeJSON(), wantOutcome) {
		t.Fatal("outcome differs")
	}
	if logs, ok := ev.Observation(PlaneLogs); !ok || string(logs) != `{"raw":"logs"}` {
		t.Fatalf("logs %q %v", logs, ok)
	}
	if _, ok := ev.Observation(PlaneKubernetes); ok {
		t.Fatal("absent plane reported present")
	}
	m := ev.Meta()
	if m.EpisodeID != testEpisodeID || m.State != "ARCHIVED" || m.RunEnvelopeStart != "ARCHIVED" {
		t.Fatalf("meta %+v", m)
	}
	valid := map[string]bool{}
	for _, st := range episode.EpisodePath() {
		valid[string(st)] = true
	}
	for _, h := range m.History {
		if !valid[h] || h == "EXECUTING" {
			t.Fatalf("history holds unknown state %q", h)
		}
	}
}

func TestManifestMatchesActualMembersAndIsDeterministic(t *testing.T) {
	s, root := newStore(t, nil)
	mustFinalize(t, s, fixture(t, testEpisodeID))
	archive, _ := os.ReadFile(filepath.Join(epDir(root, testEpisodeID), "archive.tar.zst"))
	members, err := parseArchive(archive)
	if err != nil {
		t.Fatal(err)
	}
	ev, _ := s.OpenEvaluator(testEpisodeID)
	man := ev.Manifest()
	if man.SchemaVersion != ArchiveSchema || man.EpisodeID != testEpisodeID || man.TruthSeal != ev.TruthSeal().String() {
		t.Fatalf("manifest %+v", man)
	}
	if len(man.Entries) != len(members)-1 {
		t.Fatalf("manifest lists %d, archive has %d members", len(man.Entries), len(members))
	}
	var paths []string
	classes := map[string]Class{}
	for _, e := range man.Entries {
		paths = append(paths, e.Path)
		classes[e.Path] = e.Class
		if body := members[e.Path]; e.Size != int64(len(body)) || e.SHA256 != sumHex(body) {
			t.Fatalf("entry %s mismatch", e.Path)
		}
	}
	if !sort.StringsAreSorted(paths) {
		t.Fatalf("manifest unordered: %v", paths)
	}
	if classes[EntryBrainView] != ClassBrain || classes[EntryTruth] != ClassEvaluator ||
		classes[EntryTruthSeal] != ClassEvaluator || classes[EntryOutcome] != ClassEvaluator {
		t.Fatalf("classes %v", classes)
	}
	for p, c := range classes {
		if c == ClassBrain && p != EntryBrainView {
			t.Fatalf("unexpected brain-class entry %s", p)
		}
	}
}

func TestEquivalentInputProducesIdenticalArchiveBytes(t *testing.T) {
	var shas []string
	var files [][]byte
	for i := 0; i < 3; i++ {
		s, root := newStore(t, nil)
		in := fixture(t, testEpisodeID)
		if i == 2 { // observation entries supplied in a different literal order
			in.Observations = Observations{Metrics: in.Observations.Metrics, Traces: in.Observations.Traces, Logs: in.Observations.Logs}
		}
		res := mustFinalize(t, s, in)
		shas = append(shas, res.ArchiveSHA256)
		b, _ := os.ReadFile(filepath.Join(epDir(root, testEpisodeID), "archive.tar.zst"))
		files = append(files, b)
	}
	if shas[0] != shas[1] || shas[1] != shas[2] || !bytes.Equal(files[0], files[2]) {
		t.Fatalf("archives differ: %v", shas)
	}
	members, _ := parseArchive(files[0])
	for name := range members {
		if _, ok := entryTable[name]; !ok && name != EntryManifest {
			t.Fatalf("unexpected member %s", name)
		}
	}
}

func TestRetryAfterSuccessIsSafeAndConflictIsRejected(t *testing.T) {
	s, root := newStore(t, nil)
	in := fixture(t, testEpisodeID)
	first := mustFinalize(t, s, in)
	before, _ := os.ReadFile(filepath.Join(epDir(root, testEpisodeID), "archive.tar.zst"))

	again, err := s.Finalize(ctxT(t), in)
	if err != nil || !again.AlreadyFinalized || again.ArchiveSHA256 != first.ArchiveSHA256 {
		t.Fatalf("retry = %+v, %v", again, err)
	}

	conflict := in
	conflict.BrainView = brainView(t, 12*time.Minute)
	if _, err := s.Finalize(ctxT(t), conflict); !errors.Is(err, ErrConflictingArchive) {
		t.Fatalf("conflicting finalize: %v", err)
	}
	conflict = in
	conflict.Observations.Logs = []byte(`{"raw":"different"}`)
	if _, err := s.Finalize(ctxT(t), conflict); !errors.Is(err, ErrConflictingArchive) {
		t.Fatalf("conflicting observation: %v", err)
	}

	after, _ := os.ReadFile(filepath.Join(epDir(root, testEpisodeID), "archive.tar.zst"))
	if !bytes.Equal(before, after) {
		t.Fatal("completed archive was overwritten")
	}
	if _, err := s.OpenEvaluator(testEpisodeID); err != nil {
		t.Fatalf("archive no longer readable: %v", err)
	}
}

func TestFinalizeRefusesToOverwriteCorruptCompletedArchive(t *testing.T) {
	s, root := newStore(t, nil)
	in := fixture(t, testEpisodeID)
	mustFinalize(t, s, in)
	path := filepath.Join(epDir(root, testEpisodeID), "archive.tar.zst")
	b, _ := os.ReadFile(path)
	b[len(b)/2] ^= 0xff
	_ = os.WriteFile(path, b, 0o600)

	if _, err := s.Finalize(ctxT(t), in); err == nil {
		t.Fatal("finalize overwrote/accepted a corrupt completed archive")
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(after, b) {
		t.Fatal("corrupt archive was rewritten")
	}
}

func TestFinalizeRejectsBadInput(t *testing.T) {
	s, _ := newStore(t, nil)
	in := fixture(t, testEpisodeID)

	other := in
	other.Truth = sealedTruth(t, "ep-cp6-0009")
	if _, err := s.Finalize(ctxT(t), other); !errors.Is(err, ErrInvalidEpisode) {
		t.Fatalf("truth of another episode: %v", err)
	}
	other = in
	other.Outcome.TruthSeal = evaluator.TruthSeal{}
	if _, err := s.Finalize(ctxT(t), other); err == nil {
		t.Fatal("outcome without seal accepted")
	}
	if _, err := s.Finalize(ctxT(t), Input{}); err == nil {
		t.Fatal("empty input accepted (not ARCHIVED)")
	}
	other = in
	other.BrainView = brainview.BrainView{}
	if _, err := s.Finalize(ctxT(t), other); err == nil {
		t.Fatal("invalid BrainView accepted")
	}
}

func TestUnsafeEpisodeIDsAndSymlinkedDirectories(t *testing.T) {
	s, root := newStore(t, nil)
	for _, id := range []string{"../x", "a/b", "", ".hid", "/abs", "a b"} {
		if _, err := s.OpenBrain(id); !errors.Is(err, ErrInvalidEpisode) {
			t.Errorf("OpenBrain(%q) = %v", id, err)
		}
		if _, err := s.OpenEvaluator(id); !errors.Is(err, ErrInvalidEpisode) {
			t.Errorf("OpenEvaluator(%q) = %v", id, err)
		}
	}

	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "episodes", testEpisodeID)); err != nil {
		t.Skip("no symlinks")
	}
	if _, err := s.Finalize(ctxT(t), fixture(t, testEpisodeID)); err == nil {
		t.Fatal("finalize followed a symlinked episode directory")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("wrote through the symlink: %v", entries)
	}
	if _, err := s.OpenBrain(testEpisodeID); err == nil {
		t.Fatal("opened through a symlinked directory")
	}
}

func TestSymlinkedRootIsRejected(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "root")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symlinks")
	}
	// A symlinked store root is allowed only if it is the root itself being
	// resolved; a symlinked subdirectory is not.
	root := t.TempDir()
	if err := os.Symlink(real, filepath.Join(root, "episodes")); err != nil {
		t.Skip("no symlinks")
	}
	if _, err := NewLocalStore(root, nil); err == nil {
		t.Fatal("symlinked episodes directory accepted")
	}
}
