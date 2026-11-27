//go:build linux

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Reading the handoff directory and its requests leaves every access time
// as it was (relatime would update an atime older than the mtime).
func TestHandoffReadsLeaveAccessTimesUnchanged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ep-1")
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	body := `{"schema":"odys.recovery-request.v1","episode_id":"ep-1","decision_id":"d-1","verdict_sha256":"` + strings.Repeat("a", 64) +
		`","grant_sha256":"` + strings.Repeat("b", 64) + `","action":"restart_workload","target":"svc-a","issued_at":"2026-11-24T12:00:00Z","expires_at":"2026-11-24T12:05:00Z"}`
	p := filepath.Join(dir, "request-0001.json")
	if err := os.WriteFile(p, []byte(body), 0o444); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, x := range []string{p, dir} {
		if err := os.Chtimes(x, old, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	atime := func(x string) int64 {
		var st syscall.Stat_t
		if err := syscall.Stat(x, &st); err != nil {
			t.Fatal(err)
		}
		return st.Atim.Sec
	}
	before := []int64{atime(dir), atime(p)}
	if r, err := (handoffDir{dir: dir}).Requests(context.Background()); err != nil || len(r) != 1 {
		t.Fatalf("%v %v", r, err)
	}
	if after := []int64{atime(dir), atime(p)}; after[0] != before[0] || after[1] != before[1] {
		t.Fatalf("access times changed: %v -> %v", before, after)
	}
}
