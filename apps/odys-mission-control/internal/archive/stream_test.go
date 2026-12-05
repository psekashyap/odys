package archive_test

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"runtime/debug"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive/archivetest"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/arenafmt"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
)

// countSink counts elements and keeps nothing (a bounded consumer).
type countSink struct{ logs, metrics, spans int }

func (c *countSink) Header(string, brainplane.ArenaWindow, brainplane.ArenaCompleteness) error {
	return nil
}
func (c *countSink) Log(brainplane.ArenaLogRecord) error               { c.logs++; return nil }
func (c *countSink) Metric(brainplane.ArenaMetricSeries) error         { c.metrics++; return nil }
func (c *countSink) Span(brainplane.ArenaSpan) error                   { c.spans++; return nil }
func (c *countSink) Pod(brainplane.ArenaPodStatus) error               { return nil }
func (c *countSink) Deployment(brainplane.ArenaDeploymentStatus) error { return nil }
func (c *countSink) Event(brainplane.ArenaKubernetesEvent) error       { return nil }
func (c *countSink) Rollout(brainplane.ArenaRollout) error             { return nil }

// verifyLogs writes a LABELLED SYNTHETIC archive whose BrainView holds n
// logs, then verifies it through a counting sink, returning the member size
// the peak heap growth during verification, and the heap still live after
// a collection.
func verifyLogs(t *testing.T, n int) (size, peak, retained int64) {
	t.Helper()
	v := archivetest.View()
	base := v.Logs[0]
	v.Logs = make([]brainplane.ArenaLogRecord, n)
	for i := range n {
		r := base
		r.At = archivetest.T0.Add(time.Duration(i) * (50 * time.Second / time.Duration(n)))
		r.RequestID = fmt.Sprintf("req-%x-%x", i, i*7+1)
		v.Logs[i] = r
	}
	ep := archivetest.Episode(archivetest.FID, true)
	ep.BrainView = v
	dir := t.TempDir()
	if _, err := archive.WriteEpisode(dir, ep); err != nil {
		t.Fatal(err)
	}
	v, ep = brainplane.ArenaView{}, archive.Episode{}
	r := openRoot(t, dir)

	runtime.GC()
	var base0 runtime.MemStats
	runtime.ReadMemStats(&base0)
	stop := make(chan struct{})
	sampled := make(chan uint64)
	go func() {
		var m runtime.MemStats
		p := uint64(0)
		for {
			select {
			case <-stop:
				sampled <- p
				return
			default:
				runtime.ReadMemStats(&m)
				p = max(p, m.HeapInuse)
				time.Sleep(time.Millisecond)
			}
		}
	}()
	sink := &countSink{}
	got, err := archive.Open(r, fid, archive.Options{BrainView: sink})
	close(stop)
	top := <-sampled
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if sink.logs != n || len(got.BrainView.Logs) != 0 {
		t.Fatalf("streamed %d of %d logs (materialized %d)", sink.logs, n, len(got.BrainView.Logs))
	}

	runtime.KeepAlive(got)

	return got.BrainViewSize, int64(top) - int64(base0.HeapInuse), int64(after.HeapAlloc) - int64(base0.HeapAlloc)
}

// TestStreamingVerificationIsBounded: the view is never materialized.
// Under a 24 MiB soft memory limit, a 41 MB BrainView verifies with its
// peak heap below the member size, and the heap kept afterwards does not
// grow with the view (the transient peak is garbage the collector is
// pacing, not retained data).
func TestStreamingVerificationIsBounded(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(20))
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(24 << 20))
	small, pSmall, rSmall := verifyLogs(t, 100_000)
	large, pLarge, rLarge := verifyLogs(t, 300_000)
	t.Logf("BrainView %d MB: peak +%d MB, retained %+d KB; BrainView %d MB: peak +%d MB, retained %+d KB",
		small>>20, pSmall>>20, rSmall>>10, large>>20, pLarge>>20, rLarge>>10)
	if pLarge >= large*3/4 {
		t.Fatalf("peak heap growth %d bytes for a %d byte BrainView", pLarge, large)
	}
	if rLarge-rSmall > 1<<20 {
		t.Fatalf("retained heap grows with the view: %d vs %d bytes", rLarge, rSmall)
	}
}

// TestLargeBrainViewTailInArchive: a BrainView member with a 32 MiB tail
// keeps the archive's classification and precedence. Sealed by the
// manifest, a whitespace or malformed tail is a non-canonical BrainView
// (CORRUPT); the same tail not matching the manifest digest is a manifest
// mismatch first. The verification of the tail allocates a fixed buffer.
func TestLargeBrainViewTailInArchive(t *testing.T) {
	entries, seal, _, manifest, err := archivetest.Valid()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		tail   []byte
		sealed bool
		code   string
	}{
		{"whitespace, sealed", bytes.Repeat([]byte(" \n"), 16<<20), true, archive.ENonCanonical},
		{"malformed, sealed", append([]byte("x"), bytes.Repeat([]byte{0xff}, 32<<20)...), true, archive.ENonCanonical},
		{"whitespace, not sealed", bytes.Repeat([]byte(" "), 32<<20), false, archive.EManifestMismatch},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := map[string][]byte{}
			for k, v := range entries {
				e[k] = v
			}
			e[arenafmt.EntryBrainView] = append(append([]byte{}, entries[arenafmt.EntryBrainView]...), c.tail...)
			var a []byte
			if c.sealed {
				a, _, err = archive.BuildArchive(archivetest.FID, seal, e)
			} else {
				ms := archivetest.Members(entries, manifest)
				for i := range ms {
					if ms[i].Name == arenafmt.EntryBrainView {
						ms[i].Body = e[arenafmt.EntryBrainView]
					}
				}
				a, err = archive.BuildRaw(ms, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err := archive.Install(dir, archivetest.FID, a); err != nil {
				t.Fatal(err)
			}
			a, e = nil, nil
			r := openRoot(t, dir)
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, err := archive.Open(r, archivetest.FID, archive.Options{BrainView: &countSink{}})
			runtime.ReadMemStats(&after)
			var ae *archive.Error
			if !errors.As(err, &ae) || ae.Code != c.code || ae.Category != archive.CatCorrupt {
				t.Fatalf("got %v, want %s", err, c.code)
			}
			t.Logf("%s: %v; %d KiB allocated while reading a %d MiB tail", c.name, ae.Code, (after.TotalAlloc-before.TotalAlloc)>>10, len(c.tail)>>20)
		})
	}
}
