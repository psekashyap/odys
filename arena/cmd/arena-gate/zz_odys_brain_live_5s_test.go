package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

// The BRAIN_5S live view is written once beside the Factory-step view and
// named by the same index line; a window without one names why; with the
// plane off the line is exactly the earlier {seq, window, file, sha256}.
func TestLiveDirSinkWritesTheBrain5sViewOrItsAbsence(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o750); err != nil {
		t.Fatal(err)
	}
	lane, err := newLiveDirSink(root, "ep-5s", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	s5, ok := lane.Sink.(episodeharness.LiveView5sSink)
	if !ok {
		t.Fatal("the live directory sink takes no BRAIN_5S view")
	}
	start := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	w := func(n int) brainview.Window {
		return brainview.Window{Start: start, End: start.Add(time.Duration(n) * 30 * time.Second)}
	}
	if err := s5.WriteLiveViews(1, w(1), []byte(`{"a":1}`), []byte(`{"b":5}`), ""); err != nil {
		t.Fatal(err)
	}
	if err := s5.WriteLiveViews(2, w(2), []byte(`{"a":2}`), nil, brainview.Plane5sThinMismatch); err != nil {
		t.Fatal(err)
	}
	if err := lane.Sink.WriteLiveView(3, w(3), []byte(`{"a":3}`)); err != nil {
		t.Fatal(err)
	}
	if err := s5.WriteLiveViews(1, w(1), []byte(`{"a":1}`), []byte(`{"b":5}`), ""); err == nil {
		t.Fatal("a sequence was written twice")
	}
	dir := filepath.Join(root, "ep-5s")
	raw, err := os.ReadFile(filepath.Join(dir, liveIndexFile))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("index %q", raw)
	}
	b5, err := os.ReadFile(filepath.Join(dir, "live-0001.brainview-5s.json"))
	if err != nil || string(b5) != `{"b":5}` {
		t.Fatalf("5 s view %q %v", b5, err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "live-0001.brainview-5s.json")); fi.Mode().Perm() != 0o444 {
		t.Fatalf("5 s view mode %v", fi.Mode())
	}
	sum := sha256.Sum256(b5)
	var l1, l2 map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &l1)
	_ = json.Unmarshal([]byte(lines[1]), &l2)
	if f, _ := l1["brain_5s"].(map[string]any); f == nil || f["file"] != "live-0001.brainview-5s.json" || f["sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("line 1 %s", lines[0])
	}
	if l2["brain_5s"] != nil || l2["brain_5s_status"] != string(brainview.Plane5sThinMismatch) {
		t.Fatalf("line 2 %s", lines[1])
	}
	if strings.Contains(lines[2], "brain_5s") {
		t.Fatalf("an off-plane line names the Brain plane: %s", lines[2])
	}
}
