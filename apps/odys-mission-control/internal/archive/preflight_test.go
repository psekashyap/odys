package archive_test

import (
	"bytes"
	"errors"
	"runtime"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive/archivetest"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/arenafmt"
)

// TestBrainViewDecodePreflight: a BrainView member whose estimated decode
// peak exceeds the memory budget is refused from its tar header, before
// the member is buffered, as RESOURCE_LIMIT max_decode_memory.
func TestBrainViewDecodePreflight(t *testing.T) {
	entries, _, _, manifest := valid(t)
	big := bytes.Repeat([]byte(" "), 32<<20) // LABELLED SYNTHETIC padding
	ms := archivetest.Members(entries, manifest)
	for i := range ms {
		if ms[i].Name == arenafmt.EntryBrainView {
			ms[i].Body = big
		}
	}
	raw, err := archive.BuildRaw(ms, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := store(t, raw)
	lim := archive.Limits{MaxDecodeMemory: 64 << 20}.Normalize() // 32 MiB x 16 > 64 MiB
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err = archive.Open(r, fid, archive.Options{Limits: lim})
	runtime.ReadMemStats(&after)
	var e *archive.Error
	if !errors.As(err, &e) || e.Category != archive.CatResourceLimit || e.Limit != "max_decode_memory" {
		t.Fatalf("oversized BrainView: %v", err)
	}
	// the zstd decoder's 8 MiB window is allocated; the 32 MiB member is not
	if grown := after.TotalAlloc - before.TotalAlloc; grown > 16<<20 {
		t.Fatalf("the refused member was buffered: %d bytes allocated", grown)
	}
	// the same archive decodes under a budget that fits
	if _, err := archive.Open(r, fid, archive.Options{Limits: archive.Limits{MaxDecodeMemory: 1 << 31}.Normalize()}); errors.As(err, &e) && e.Limit == "max_decode_memory" {
		t.Fatalf("within budget still refused: %v", err)
	}
}
