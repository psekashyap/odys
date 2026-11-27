package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestBrainLiveControlIsOffByDefaultAndStrict(t *testing.T) {
	if d, c, err := brainLiveRequested(envOf(nil)); d != "" || c != 0 || err != nil {
		t.Fatalf("unset: %q %v %v", d, c, err)
	}
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o750)
	if d, c, err := brainLiveRequested(envOf(map[string]string{EnvBrainLiveDir: dir})); d != dir || c != 60*time.Second || err != nil {
		t.Fatalf("default cadence: %q %v %v", d, c, err)
	}
	if _, c, err := brainLiveRequested(envOf(map[string]string{EnvBrainLiveDir: dir, EnvBrainLiveCadenceS: "15"})); c != 15*time.Second || err != nil {
		t.Fatalf("cadence 15: %v %v", c, err)
	}
	wide := t.TempDir()
	_ = os.Chmod(wide, 0o777)
	link := filepath.Join(t.TempDir(), "l")
	_ = os.Symlink(dir, link)
	for name, env := range map[string]map[string]string{
		"cadence without dir":  {EnvBrainLiveCadenceS: "30"},
		"relative":             {EnvBrainLiveDir: "live"},
		"unclean":              {EnvBrainLiveDir: dir + "/"},
		"missing":              {EnvBrainLiveDir: filepath.Join(dir, "nope")},
		"symlink":              {EnvBrainLiveDir: link},
		"world writable":       {EnvBrainLiveDir: wide},
		"cadence below 10 s":   {EnvBrainLiveDir: dir, EnvBrainLiveCadenceS: "5"},
		"cadence not a number": {EnvBrainLiveDir: dir, EnvBrainLiveCadenceS: "30s"},
		"cadence leading zero": {EnvBrainLiveDir: dir, EnvBrainLiveCadenceS: "030"},
		"cadence above 600 s":  {EnvBrainLiveDir: dir, EnvBrainLiveCadenceS: "601"},
	} {
		if _, _, err := brainLiveRequested(envOf(env)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLiveDirSinkWritesEachViewOnceWithAnIndex(t *testing.T) {
	root := t.TempDir()
	lane, err := newLiveDirSink(root, "ep-0123", io.Discard)
	if err != nil || lane.Sink == nil {
		t.Fatalf("sink: %v", err)
	}
	if _, err := newLiveDirSink(root, "ep-0123", io.Discard); err == nil {
		t.Fatal("an episode's live directory was reused")
	}
	if _, err := newLiveDirSink(root, "../x", io.Discard); err == nil {
		t.Fatal("an episode id that is not a path element was accepted")
	}
	t0 := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	w := brainview.Window{Start: t0, End: t0.Add(30 * time.Second)}
	if err := lane.Sink.WriteLiveView(1, w, []byte(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := lane.Sink.WriteLiveView(1, w, []byte(`{"v":2}`)); err == nil {
		t.Fatal("a live view was overwritten")
	}
	p := filepath.Join(root, "ep-0123", "live-0001.brainview.json")
	b, _ := os.ReadFile(p)
	fi, _ := os.Stat(p)
	if string(b) != `{"v":1}` || fi.Mode().Perm() != 0o444 {
		t.Fatalf("view %q mode %v", b, fi.Mode())
	}
	f, _ := os.Open(filepath.Join(root, "ep-0123", liveIndexFile))
	defer f.Close()
	sc := bufio.NewScanner(f)
	var lines []liveIndexLine
	for sc.Scan() {
		var l liveIndexLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, l)
	}
	if len(lines) != 1 || lines[0].Seq != 1 || lines[0].File != "live-0001.brainview.json" || len(lines[0].SHA256) != 64 {
		t.Fatalf("index %+v", lines)
	}
	ents, _ := os.ReadDir(filepath.Join(root, "ep-0123"))
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temporary file left: %s", e.Name())
		}
	}
}
