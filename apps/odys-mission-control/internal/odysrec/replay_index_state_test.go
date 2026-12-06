package odysrec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// p6Variant writes a copy of the shipped P6 fixture index into a fresh temp
// dir, beside copies of its views (same bytes, so the same sha256 values),
// with every data_state marker removed and then set as given: top is the
// index's own data_state ("" leaves it absent), episodes the value written
// into every episode entry ("" leaves it absent).
func p6Variant(t *testing.T, top, episodes string) string {
	t.Helper()
	raw, err := os.ReadFile(p6Index())
	if err != nil {
		t.Fatal(err)
	}
	var ix map[string]any
	if err := json.Unmarshal(raw, &ix); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	delete(ix, "data_state")
	if top != "" {
		ix["data_state"] = top
	}
	eps, _ := ix["episodes"].(map[string]any)
	if len(eps) == 0 {
		t.Fatal("the shipped P6 index lists no episode")
	}
	for k, v := range eps {
		e := v.(map[string]any)
		delete(e, "data_state")
		if episodes != "" {
			e["data_state"] = episodes
		}
		view, err := os.ReadFile(filepath.Join(filepath.Dir(p6Index()), k, "brainview.json"))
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

// p6ReplayIndex is the shipped P6 index with no data_state marker: the shape
// of the genuine sealed P6 index (reduced subsets of sealed Factory views),
// which is REPLAY.
func p6ReplayIndex(t *testing.T) string { return p6Variant(t, "", "") }

// TestP6IndexDataStateDecidesTheLabel: a P6 fixture index (recognised by shape)
// is REPLAY when it says REPLAY or says nothing; when it says SYNTHETIC its
// views, their world, the replay list and every evidence excerpt from them are
// SYNTHETIC (never REPLAY), it needs AllowSynthetic, and no record claiming
// REPLAY binds to it. An episode entry that contradicts the index, and any
// other state (LIVE included), refuse the index.
func TestP6IndexDataStateDecidesTheLabel(t *testing.T) {
	check := func(t *testing.T, s *Set, state, origin, label string) {
		t.Helper()
		a := s.Replays(ctx)
		views := a.Data.([]providers.BrainViewRef)
		if a.State != state || len(views) == 0 {
			t.Fatalf("replays %s %d", a.State, len(views))
		}
		for _, v := range views {
			if v.DataState != state || v.Origin != origin || v.DisplayLabel != label || !v.Reduced || v.Index.Kind != IndexP6Fixture {
				t.Errorf("%+v", v)
			}
			w, ok := s.World(ctx, v.EpisodeID)
			if !ok || w.State != state {
				t.Errorf("world %s: %v %s", v.EpisodeID, ok, w.State)
			}
		}
	}
	t.Run("absent is REPLAY", func(t *testing.T) {
		check(t, load(t, Options{ReplayIndexes: []string{p6ReplayIndex(t)}}), providers.DataReplay, OriginP6Reduced, LabelReduced)
	})
	t.Run("REPLAY is REPLAY", func(t *testing.T) {
		check(t, load(t, Options{ReplayIndexes: []string{p6Variant(t, "REPLAY", "REPLAY")}}), providers.DataReplay, OriginP6Reduced, LabelReduced)
	})
	t.Run("SYNTHETIC is SYNTHETIC through views, world and evidence", func(t *testing.T) {
		ixPath := p6Variant(t, "SYNTHETIC", "SYNTHETIC")
		s := load(t, Options{RecordsDir: filepath.Join("testdata", "records", "bound-synthetic"), ReplayIndexes: []string{ixPath}, AllowSynthetic: true})
		check(t, s, providers.DataSynthetic, OriginSynthetic, LabelSynthetic)
		a, ok := s.Decision(ctx, "dec-test-bound-synthetic-0001")
		if !ok || a.State != providers.DataSynthetic {
			t.Fatalf("%v %s", ok, a.State)
		}
		v := a.Data.(providers.DecisionView)
		if v.Inputs.BrainView.Status != Bound || v.Inputs.BrainView.DataState != providers.DataSynthetic {
			t.Errorf("inputs %+v", v.Inputs.BrainView)
		}
		views := 0
		for _, e := range v.Evidence {
			if e.SourceKind == BrainViewSchema {
				views++
				if e.SourceState != providers.DataSynthetic {
					t.Errorf("%s: excerpt state %s", e.EvidenceID, e.SourceState)
				}
			}
		}
		if views == 0 {
			t.Fatal("no evidence resolved from the view")
		}
		if st := s.Index(ctx).State; st != providers.DataSynthetic {
			t.Errorf("index %s", st)
		}
		// records claiming REPLAY never bind to a SYNTHETIC view
		ix := index(t, load(t, Options{RecordsDir: filepath.Join("testdata", "records", "bound-replay"), ReplayIndexes: []string{ixPath}, AllowSynthetic: true}))
		if len(ix.Records) != 0 || len(ix.Refusals) == 0 {
			t.Fatalf("records %d refusals %d", len(ix.Records), len(ix.Refusals))
		}
		for _, r := range ix.Refusals {
			if r.Code != CodeReplayUnbound {
				t.Errorf("%s: %s", r.RecordID, r.Code)
			}
		}
	})
	t.Run("SYNTHETIC needs AllowSynthetic", func(t *testing.T) {
		if _, err := Load(Options{ReplayIndexes: []string{p6Variant(t, "SYNTHETIC", "")}}); err == nil {
			t.Fatal("a SYNTHETIC fixture index was served without AllowSynthetic")
		}
	})
	for name, v := range map[string][2]string{
		"episode contradicts SYNTHETIC": {"SYNTHETIC", "REPLAY"},
		"episode contradicts absent":    {"", "SYNTHETIC"},
		"LIVE is refused":               {"LIVE", ""},
		"LIVE_NOT_VERIFIED is refused":  {"LIVE_NOT_VERIFIED", ""},
		"SHADOW is refused":             {"SHADOW", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(Options{ReplayIndexes: []string{p6Variant(t, v[0], v[1])}, AllowSynthetic: true}); err == nil {
				t.Fatalf("index data_state %q / episode %q accepted", v[0], v[1])
			}
		})
	}
	// the shipped index is served in the state it declares (REPLAY when it
	// declares none): a synthetic fixture is never shown as REPLAY
	t.Run("shipped index", func(t *testing.T) {
		raw, err := os.ReadFile(p6Index())
		if err != nil {
			t.Fatal(err)
		}
		var probe struct {
			DataState string `json:"data_state"`
		}
		if err := json.Unmarshal(raw, &probe); err != nil {
			t.Fatal(err)
		}
		want, origin, label := providers.DataReplay, OriginP6Reduced, LabelReduced
		if probe.DataState == providers.DataSynthetic {
			want, origin, label = providers.DataSynthetic, OriginSynthetic, LabelSynthetic
		}
		check(t, load(t, Options{ReplayIndexes: []string{p6Index()}, AllowSynthetic: true}), want, origin, label)
	})
}
