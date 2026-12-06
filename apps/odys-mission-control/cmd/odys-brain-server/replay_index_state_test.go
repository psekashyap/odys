package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// p6Declared is the data state the shipped P6 fixture index declares, REPLAY
// when it declares none (the private tree's reduced subsets of sealed Factory
// views); the public tree's generated fixture declares SYNTHETIC. It returns
// the state and the source kind the server must serve it under.
func p6Declared(t *testing.T) (state, kind string) {
	t.Helper()
	raw, err := os.ReadFile(p6Index)
	if err != nil {
		t.Fatal(err)
	}
	var probe struct {
		DataState string `json:"data_state"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatal(err)
	}
	if probe.DataState == "SYNTHETIC" {
		return "SYNTHETIC", "SYNTHETIC_FIXTURE"
	}

	return "REPLAY", "SEALED_RECORD"
}

// p6ReplayIndex copies the shipped P6 index with every data_state marker
// removed, beside copies of its views (same bytes): the shape of the genuine
// sealed P6 index, which is REPLAY.
func p6ReplayIndex(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(p6Index)
	if err != nil {
		t.Fatal(err)
	}
	var ix map[string]any
	if err := json.Unmarshal(raw, &ix); err != nil {
		t.Fatal(err)
	}
	delete(ix, "data_state")
	dir := t.TempDir()
	for k, v := range ix["episodes"].(map[string]any) {
		delete(v.(map[string]any), "data_state")
		view, err := os.ReadFile(filepath.Join(filepath.Dir(p6Index), k, "brainview.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, k), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, k, "brainview.json"), view, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := json.Marshal(ix)
	p := filepath.Join(dir, "PROVENANCE.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}

	return p
}
