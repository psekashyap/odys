package episodestore

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// D6-AR-01: one archive size contract for writer and reader.

// d6AR01Text is n bytes of log/trace-like text: JSON lines with random
// identifiers, so it compresses like the real planes (~10x), not like zeros.
func d6AR01Text(n int, seed int64) []byte {
	rng := rand.New(rand.NewSource(seed))
	var b bytes.Buffer
	b.Grow(n + 256)
	for b.Len() < n {
		fmt.Fprintf(&b, `{"ts":"2026-09-30T13:%02d:%02d.%06dZ","service":"svc-%03d","trace_id":"%016x%016x","event":"http_request","status":200,"duration_ms":%d}`+"\n",
			rng.Intn(60), rng.Intn(60), rng.Intn(1e6), rng.Intn(200), rng.Uint64(), rng.Uint64(), rng.Intn(400))
	}

	return b.Bytes()[:n]
}

// d6AR01BrainView is a complete BrainView carrying n spans in the window.
func d6AR01BrainView(t *testing.T, n int) brainview.BrainView {
	t.Helper()
	rng := rand.New(rand.NewSource(7))
	spans := make([]brainview.RawSpan, n)
	for i := range spans {
		start := t0.Add(time.Duration(rng.Int63n(int64(10 * time.Minute))))
		spans[i] = brainview.RawSpan{
			TraceID: fmt.Sprintf("%016x%016x", rng.Uint64(), rng.Uint64()), SpanID: fmt.Sprintf("%016x", rng.Uint64()),
			Name: "http POST /work", Kind: "SPAN_KIND_SERVER", Start: start, End: start.Add(3 * time.Millisecond),
			StatusCode: "STATUS_CODE_UNSET", Resource: map[string]string{"service.name": fmt.Sprintf("svc-%03d", rng.Intn(200))},
			Attributes: map[string]any{"http.request.method": "POST", "http.route": "/work", "http.response.status_code": int64(200)},
		}
	}
	v, err := brainview.Build(brainview.Input{
		Window: brainview.Window{Start: t0, End: t0.Add(10 * time.Minute)},
		Traces: brainview.TraceInput{Capture: brainview.Capture{Status: brainview.CaptureComplete}, Spans: spans},
	})
	if err != nil {
		t.Fatal(err)
	}

	return v
}

// Tests 1, 2 and 8: an episode above the old 256 MiB aggregate bound, with
// a member above the old 128 MiB member bound, is written, read through
// both readers, verified for cleanup, and every large plane survives
// byte-for-byte; the small fixture remains readable.
func TestD6AR01LargeEpisodeWritesReadsAndVerifies(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a ~330 MB episode")
	}
	s, root := newStore(t, nil)
	in := fixture(t, testEpisodeID)
	in.Observations.Logs = d6AR01Text(150<<20, 1)  // > old 128 MiB member bound
	in.Observations.Traces = d6AR01Text(80<<20, 2) // raw trace plane
	in.BrainView = d6AR01BrainView(t, 300_000)     // large Brain-visible trace plane
	wantBrain, err := brainview.Marshal(in.BrainView)
	if err != nil {
		t.Fatal(err)
	}
	total := len(in.Observations.Logs) + len(in.Observations.Traces) + len(wantBrain)
	if total <= 256<<20 || len(wantBrain) < 64<<20 {
		t.Fatalf("fixture too small: total %d, brainview %d", total, len(wantBrain))
	}

	res := mustFinalize(t, s, in)
	t.Logf("uncompressed members %d MiB, archive %d MiB", total>>20, res.ArchiveSize>>20)

	brain, err := s.OpenBrain(testEpisodeID)
	if err != nil {
		t.Fatalf("brain reader refuses the finalized archive: %v", err)
	}
	if !bytes.Equal(brain.BrainViewJSON(), wantBrain) {
		t.Fatal("BrainView did not survive intact")
	}
	ev, err := s.OpenEvaluator(testEpisodeID)
	if err != nil {
		t.Fatalf("evaluator reader refuses the finalized archive: %v", err)
	}
	for plane, want := range map[Plane][]byte{PlaneLogs: in.Observations.Logs, PlaneTraces: in.Observations.Traces, PlaneMetrics: in.Observations.Metrics} {
		got, ok := ev.Observation(plane)
		if !ok || !bytes.Equal(got, want) {
			t.Fatalf("plane %s did not survive intact (present=%v, %d vs %d bytes)", plane, ok, len(got), len(want))
		}
	}
	if _, err := s.BeginEnvelope(ctxT(t), envelopeFor(t, in)); err != nil {
		t.Fatalf("cleanup cannot verify the evidence: %v", err)
	}
	if _, err := os.Stat(filepath.Join(epDir(root, testEpisodeID), markerFile)); err != nil {
		t.Fatal(err)
	}

	small, _ := newStore(t, nil)
	mustFinalize(t, small, fixture(t, testEpisodeID))
	if _, err := small.OpenEvaluator(testEpisodeID); err != nil {
		t.Fatalf("a small archive is no longer readable: %v", err)
	}
}

// Test 3: corruption of a large archive still fails every reader and the
// cleanup verification: a flipped byte, and a rebuilt archive whose plane
// no longer matches its manifest digest (sidecar and marker made to agree).
func TestD6AR01CorruptLargeArchiveStillFails(t *testing.T) {
	s, root := newStore(t, nil)
	in := fixture(t, testEpisodeID)
	in.Observations.Logs = d6AR01Text(8<<20, 3)
	mustFinalize(t, s, in)
	dir := epDir(root, testEpisodeID)
	path := filepath.Join(dir, archiveFile)
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	flipped := append([]byte(nil), good...)
	flipped[len(flipped)/2] ^= 0xff
	if err := os.WriteFile(path, flipped, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenEvaluator(testEpisodeID); !errors.Is(err, ErrCorruptArchive) {
		t.Fatalf("flipped byte: %v", err)
	}
	if _, err := s.BeginEnvelope(ctxT(t), envelopeFor(t, in)); err == nil {
		t.Fatal("cleanup verified a corrupt archive")
	}

	members, err := parseArchive(good)
	if err != nil {
		t.Fatal(err)
	}
	members[EntryObsLogs] = append([]byte(nil), members[EntryObsLogs]...)
	members[EntryObsLogs][0] ^= 1
	forged := d6AR01Rebuild(t, members)
	d6AR01Install(t, dir, forged)
	if _, err := s.OpenEvaluator(testEpisodeID); !errors.Is(err, ErrCorruptArchive) {
		t.Fatalf("plane not matching its manifest digest: %v", err)
	}
}

// Test 4: bomb and unreasonable-size protection remains, under the same
// contract the writer uses.
func TestD6AR01BombAndSizeProtectionRemains(t *testing.T) {
	tiny := ArchiveContract{MaxEntryBytes: 1 << 20, MaxTotalBytes: 2 << 20, MaxArchiveBytes: 1 << 20, MaxWindowBytes: 1 << 20}

	// A highly compressible member beyond the member bound.
	bomb := d6AR01Tar(t, map[string][]byte{EntryObsLogs: make([]byte, 3<<20)}, 0)
	if len(bomb) > 64<<10 {
		t.Fatalf("bomb is not small on the wire: %d", len(bomb))
	}
	if _, _, err := scanArchive(bomb, tiny, retainNothing); !errors.Is(err, ErrCorruptArchive) {
		t.Fatalf("member over the bound: %v", err)
	}
	// Members each within the bound but together beyond the total.
	many := d6AR01Tar(t, map[string][]byte{EntryObsLogs: make([]byte, 900<<10), EntryObsMetrics: make([]byte, 900<<10), EntryObsTraces: make([]byte, 900<<10)}, 0)
	if _, _, err := scanArchive(many, tiny, retainNothing); !errors.Is(err, ErrCorruptArchive) {
		t.Fatalf("content over the total: %v", err)
	}
	// A frame whose window is over the decoder bound.
	wide := d6AR01Tar(t, map[string][]byte{EntryObsLogs: d6AR01Text(900<<10, 4)}, 64<<20)
	if _, _, err := scanArchive(wide, ArchiveContract{MaxEntryBytes: 1 << 30, MaxTotalBytes: 1 << 30, MaxArchiveBytes: 1 << 30, MaxWindowBytes: 1 << 20}, retainNothing); !errors.Is(err, ErrCorruptArchive) {
		t.Fatalf("window over the bound: %v", err)
	}
	// A compressed file over the archive bound.
	if _, err := verifyArchiveBytes(testEpisodeID, make([]byte, 2<<20), sumHex(make([]byte, 2<<20)), tiny, retainNothing); !errors.Is(err, ErrCorruptArchive) {
		t.Fatalf("file over the archive bound: %v", err)
	}
	// The default contract keeps finite bounds.
	c := EpisodeArchiveContract
	if c.MaxEntryBytes <= 0 || c.MaxTotalBytes < c.MaxEntryBytes || c.MaxArchiveBytes <= 0 || c.MaxWindowBytes < writerWindowBytes || c.MaxTotalBytes > 8<<30 {
		t.Fatalf("contract %+v", c)
	}
}

// Test 7: nothing is marked complete that the reader could not consume
// under the same contract -- whether the content is refused up front or the
// built archive fails the read-back.
func TestD6AR01WriterNeverCompletesWhatTheReaderRefuses(t *testing.T) {
	for name, c := range map[string]ArchiveContract{
		"member over the bound":   {MaxEntryBytes: 1 << 20, MaxTotalBytes: 64 << 20, MaxArchiveBytes: 64 << 20, MaxWindowBytes: 64 << 20},
		"content over the total":  {MaxEntryBytes: 4 << 20, MaxTotalBytes: 4 << 20, MaxArchiveBytes: 64 << 20, MaxWindowBytes: 64 << 20},
		"archive over the bound":  {MaxEntryBytes: 64 << 20, MaxTotalBytes: 64 << 20, MaxArchiveBytes: 64 << 10, MaxWindowBytes: 64 << 20},
		"reader window too small": {MaxEntryBytes: 64 << 20, MaxTotalBytes: 64 << 20, MaxArchiveBytes: 64 << 20, MaxWindowBytes: 1 << 20},
	} {
		s, root := newStore(t, nil)
		s.contract = c
		in := fixture(t, testEpisodeID)
		in.Observations.Logs = d6AR01Text(3<<20, 5)
		in.Observations.Traces = d6AR01Text(2<<20, 6)
		if _, err := s.Finalize(ctxT(t), in); !errors.Is(err, ErrArchiveContract) {
			t.Fatalf("%s: Finalize err=%v want ErrArchiveContract", name, err)
		}
		if _, err := os.Stat(filepath.Join(epDir(root, testEpisodeID), markerFile)); !os.IsNotExist(err) {
			t.Fatalf("%s: a COMPLETE marker exists", name)
		}
		if _, err := s.OpenBrain(testEpisodeID); !errors.Is(err, ErrNotFinalized) {
			t.Fatalf("%s: OpenBrain err=%v want ErrNotFinalized", name, err)
		}
	}
}

// d6AR01Tar builds a canonical-order tar.zst of members (no manifest),
// optionally with an explicit zstd window.
func d6AR01Tar(t *testing.T, members map[string][]byte, window int) []byte {
	t.Helper()
	names := make([]string, 0, len(members))
	for n := range members {
		names = append(names, n)
	}
	sortStrings(names)
	var out bytes.Buffer
	opts := []zstd.EOption{zstd.WithEncoderConcurrency(1)}
	if window > 0 {
		opts = append(opts, zstd.WithWindowSize(window))
	}
	zw, err := zstd.NewWriter(&out, opts...)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for _, n := range names {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: n, Size: int64(len(members[n])), Mode: 0o444, Format: tar.FormatUSTAR}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(members[n]); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	return out.Bytes()
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// d6AR01Rebuild re-tars members as-is (manifest included, unchanged).
func d6AR01Rebuild(t *testing.T, members map[string][]byte) []byte {
	t.Helper()

	return d6AR01Tar(t, members, 0)
}

// d6AR01Install replaces the archive and makes sidecar and marker agree
// with it, so only content checks can catch the forgery.
func d6AR01Install(t *testing.T, dir string, archive []byte) {
	t.Helper()
	sha := sumHex(archive)
	marker, err := marshalJSON(completionMarker{SchemaVersion: markerSchema, EpisodeID: testEpisodeID, ArchiveSchema: ArchiveSchema, ArchiveSHA256: sha, ArchiveSize: int64(len(archive))})
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{archiveFile: archive, sidecarFile: sidecarBytes(sha), markerFile: marker} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
