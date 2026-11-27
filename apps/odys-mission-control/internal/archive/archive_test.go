package archive_test

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive/archivetest"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/arenafmt"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
)

const fid = archivetest.FID

func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })

	return r
}

// store installs archive bytes for fid under a fresh store and opens it.
func store(t *testing.T, a []byte) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	if err := archive.Install(dir, fid, a); err != nil {
		t.Fatal(err)
	}

	return openRoot(t, dir), dir
}

func valid(t *testing.T) (map[string][]byte, string, []byte, []byte) {
	t.Helper()
	e, s, a, m, err := archivetest.Valid()
	if err != nil {
		t.Fatal(err)
	}

	return e, s, a, m
}

func TestRoundTrip(t *testing.T) {
	entries, seal, a, manifest := valid(t)
	r, _ := store(t, a)
	var obs bytes.Buffer
	v, err := archive.Open(r, fid, archive.Options{Observation: func(string) io.Writer { return &obs }})
	if err != nil {
		t.Fatal(err)
	}
	if v.ArchiveSHA256 != arenafmt.SumHex(a) || v.TruthSeal != seal || !bytes.Equal(v.ManifestBytes, manifest) {
		t.Fatal("identity")
	}
	if v.BrainViewSHA256 != arenafmt.SumHex(entries[arenafmt.EntryBrainView]) || v.BrainViewSize != int64(len(entries[arenafmt.EntryBrainView])) || v.Truth.Arm != "FAULTED" || !v.OutcomeFull || v.Outcome.Validity != "VALID" {
		t.Fatal("content")
	}
	if obs.String() != `{"lines":[]}` || v.Digests[arenafmt.EntryObsLogs].SHA256 != arenafmt.SumHex(obs.Bytes()) {
		t.Fatal("observation stream")
	}
	if v.Stats.DecompressedBytes <= 0 || v.Stats.CompressedBytes != int64(len(a)) {
		t.Fatalf("stats %+v", v.Stats)
	}
	ep, err := brainplane.ProjectArenaView(v.BrainView, v.BrainViewSHA256, "SYNTHETIC_FIXTURE")
	if err != nil {
		t.Fatal(err)
	}
	if ep.Window.DurationS != 60 || len(ep.Metrics[0].Samples) != 5 || ep.Spans[0].StartS != 1 {
		t.Fatalf("projection %+v", ep.Window)
	}
}

func TestDeterministic(t *testing.T) {
	_, _, a, _ := valid(t)
	_, _, b, _ := valid(t)
	if !bytes.Equal(a, b) {
		t.Fatal("same content, different archive bytes")
	}
}

func TestRefusals(t *testing.T) {
	cases, err := archivetest.Cases()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			dir := t.TempDir()
			if err := c.Install(dir); err != nil {
				t.Fatal(err)
			}
			v, err := archive.Open(openRoot(t, dir), c.ReadID(), archive.Options{Limits: c.Limits})
			var e *archive.Error
			if v != nil || !errors.As(err, &e) {
				t.Fatalf("accepted or untyped: %v", err)
			}
			if e.Category != c.Category || e.Code != c.Code {
				t.Fatalf("got %s/%s (%s), want %s/%s", e.Category, e.Code, e.Detail, c.Category, c.Code)
			}
			if c.Category == archive.CatResourceLimit && (e.Limit == "" || e.LimitBytes <= 0) {
				t.Fatalf("resource refusal does not name its limit: %+v", e)
			}
			// the same bytes under default budgets: a RESOURCE_LIMIT case
			// configured by Limits is CP6-valid and accepted; every other
			// case is refused the same way
			_, err = archive.Open(openRoot(t, dir), c.ReadID(), archive.Options{})
			if c.Category == archive.CatResourceLimit && c.Limits != (archive.Limits{}) {
				if err != nil {
					t.Fatalf("CP6-valid archive refused under default budgets: %v", err)
				}
			} else if archive.CategoryOf(err) != c.Category {
				t.Fatalf("default budgets: %v", err)
			}
		})
	}
}

// TestSourceUntouched: reading never writes, creates, chmods or touches
// anything in the evidence copy.
func TestSourceUntouched(t *testing.T) {
	_, _, a, _ := valid(t)
	r, dir := store(t, a)
	before, err := archivetest.TreeState(dir)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	for i := 0; i < 2; i++ {
		if _, err := archive.Open(r, fid, archive.Options{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := archive.Open(r, "missing-episode", archive.Options{}); archive.CategoryOf(err) != archive.CatNotFinalized {
		t.Fatal(err)
	}
	if after, _ := archivetest.TreeState(dir); after != before {
		t.Fatalf("source tree changed:\n%s\n---\n%s", before, after)
	}
}

// TestSymlinkEscapeRefused: an episode directory or archive file that is a
// symlink out of the authorized root is refused (os.Root confinement plus
// Lstat).
func TestSymlinkEscapeRefused(t *testing.T) {
	_, _, a, _ := valid(t)
	outside := t.TempDir()
	if err := archive.Install(outside, fid, a); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "episodes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "episodes", fid), filepath.Join(dir, "episodes", fid)); err != nil {
		t.Fatal(err)
	}
	if v, err := archive.Open(openRoot(t, dir), fid, archive.Options{}); v != nil || archive.CategoryOf(err) != archive.CatCorrupt {
		t.Fatalf("symlinked episode accepted: %v", err)
	}
	dir2 := t.TempDir()
	if err := archive.Install(dir2, fid, a); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir2, "episodes", fid, "archive.tar.zst")
	_ = os.Remove(p)
	if err := os.Symlink(filepath.Join(outside, "episodes", fid, "archive.tar.zst"), p); err != nil {
		t.Fatal(err)
	}
	if v, err := archive.Open(openRoot(t, dir2), fid, archive.Options{}); v != nil || err == nil {
		t.Fatal("archive symlink escaping the root accepted")
	}
}

// TestDecompressionBomb: a CP6-valid-by-digest archive whose zstd stream
// expands to 1 GiB of zero padding after the tar end marker is refused as
// RESOURCE_LIMIT under a 64 MiB stream budget, with bounded heap. The bomb
// is generated by streaming zeros through the encoder (never held whole).
func TestDecompressionBomb(t *testing.T) {
	if testing.Short() {
		t.Skip("SKIPPED: -short; the bomb test streams 1 GiB")
	}
	entries, _, _, manifest := valid(t)
	var out bytes.Buffer
	zw, err := zstd.NewWriter(&out, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithWindowSize(8<<20))
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for _, m := range archivetest.Members(entries, manifest) {
		_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: m.Name, Size: int64(len(m.Body)), Mode: 0o444, ModTime: time.Unix(0, 0).UTC(), Format: tar.FormatUSTAR})
		_, _ = tw.Write(m.Body)
	}
	_ = tw.Close()
	zero := make([]byte, 1<<20)
	for i := 0; i < 1024; i++ {
		if _, err := zw.Write(zero); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	bomb := out.Bytes()
	t.Logf("bomb: %d compressed bytes -> >1 GiB decompressed", len(bomb))
	r, _ := store(t, bomb)

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	done := make(chan struct{})
	peakc := make(chan uint64)
	go func() {
		var m runtime.MemStats
		peak := uint64(0)
		for {
			select {
			case <-done:
				peakc <- peak

				return
			default:
				runtime.ReadMemStats(&m)
				peak = max(peak, m.HeapInuse)
				time.Sleep(2 * time.Millisecond)
			}
		}
	}()
	_, err = archive.Open(r, fid, archive.Options{Limits: archive.Limits{MaxStreamBytes: 64 << 20}})
	close(done)
	peak := <-peakc
	var e *archive.Error
	if !errors.As(err, &e) || e.Category != archive.CatResourceLimit || e.Limit != "max_stream_bytes" {
		t.Fatalf("bomb not refused as RESOURCE_LIMIT: %v", err)
	}
	t.Logf("bomb refused: %v; peak heap in use %d MiB (before %d MiB)", e, peak>>20, before.HeapInuse>>20)
	if peak > 256<<20 {
		t.Fatalf("peak heap %d MiB exceeds the 256 MiB bound", peak>>20)
	}
}
