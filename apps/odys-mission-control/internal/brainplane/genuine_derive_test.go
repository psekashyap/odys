package brainplane_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
)

// TestGenuineDerivation (docs/PHASE-H-FIX.md, item 1), env-gated: on the
// genuine bundle's Brain partition (Brain-safe data only), the World health
// and feature quality under the previous and the new sample attribution,
// from the sealed view through the projector and as the chunk store serves
// them. Only counts are logged.
func TestGenuineDerivation(t *testing.T) {
	dir := os.Getenv("ODYS_PHASE_H_BUNDLE")
	if dir == "" {
		t.Skip("ODYS_PHASE_H_BUNDLE names the genuine bundle")
	}
	views, _ := filepath.Glob(filepath.Join(dir, "brain", "odys", "*.brainview.json"))
	if len(views) != 1 {
		t.Fatalf("%d views", len(views))
	}
	raw, err := os.ReadFile(views[0])
	if err != nil {
		t.Fatal(err)
	}
	v, err := brainplane.DecodeArenaView(raw)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	raw = nil
	store, err := brainplane.Open(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ep, err := brainplane.ProjectArenaView(v, hex.EncodeToString(sum[:]), "SEALED_ARCHIVE")
	if err != nil {
		t.Fatal(err)
	}
	count := func(h brainplane.Health) (rps, er, p95 int) {
		for _, s := range h.Services {
			for i := range s.RPS {
				if s.RPS[i] != nil {
					rps++
				}
				if s.ErrorRatio[i] != nil {
					er++
				}
				if s.P95MS[i] != nil {
					p95++
				}
			}
		}
		return
	}
	phase, ok := brainplane.SamplePhase(ep)
	t.Logf("sample phase consistent %v, lead %.3f ms; %d series, %d steps", ok, phase*1e3, len(ep.Metrics), len(brainplane.DeriveHealth(ep).TS))
	for _, r := range []struct {
		name string
		h    brainplane.Health
		q    brainplane.Quality
	}{{"previous rule", brainplane.LegacyHealth(ep), brainplane.LegacyQuality(ep)}, {"new rule", brainplane.DeriveHealth(ep), brainplane.DeriveQuality(ep)}} {
		rps, er, p95 := count(r.h)
		t.Logf("%-14s services %d; defined rps %d, error_ratio %d, p95 %d; quality: expected %d per series, complete %d/%d, gaps %d, step-conformant %d",
			r.name, len(r.h.Services), rps, er, p95, r.q.ExpectedSamples, r.q.SeriesComplete, r.q.Series, r.q.SeriesWithGaps, r.q.StepConformant)
	}
	// the chunk store serves the new rule's derivation of the same samples
	m := http.NewServeMux()
	store.Register(m)
	get := func(path string, v any) {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &env) != nil || json.Unmarshal(env.Data, v) != nil {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
	base := "/api/v1/brain/episodes/" + store.Manifest().Episodes[0]
	var sh brainplane.Health
	var sq brainplane.Quality
	get(base+"/health", &sh)
	get(base+"/quality", &sq)
	a, _ := json.Marshal(sh)
	b, _ := json.Marshal(brainplane.DeriveHealth(ep))
	rps, _, p95 := count(sh)
	t.Logf("served by the chunk store: defined rps %d, p95 %d; quality complete %d/%d, expected %d", rps, p95, sq.SeriesComplete, sq.Series, sq.ExpectedSamples)
	if string(a) != string(b) {
		t.Error("the chunk store's health differs from the projected view's")
	}
	if rps == 0 || p95 == 0 || sq.SeriesComplete == 0 {
		t.Error("the genuine episode still derives no measurement")
	}
}
