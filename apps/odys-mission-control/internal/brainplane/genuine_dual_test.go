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

// TestGenuineDualCadenceDerivation (docs/DUAL-CADENCE-INGEST.md), env-gated:
// on a genuine dual-cadence bundle's Brain partition (Brain-safe data only),
// each listed episode is served on its own cadence: the 15 s projection on
// 15 s, the BRAIN_5S projection (episode_5s) on 5 s with its metric
// pre-roll. The 5 s view in brain/odys/ is re-projected whole under the
// release-candidate shape and must derive exactly what the chunk store
// serves. Only counts are logged.
func TestGenuineDualCadenceDerivation(t *testing.T) {
	dir := os.Getenv("ODYS_DUAL_BUNDLE")
	if dir == "" {
		t.Skip("ODYS_DUAL_BUNDLE names a genuine dual-cadence bundle")
	}
	store, err := brainplane.Open(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	m := store.Manifest()
	if m.Episode5s == "" || len(m.Episodes) != 2 {
		t.Fatalf("not a dual-cadence bundle: %v / %q", m.Episodes, m.Episode5s)
	}
	mux := http.NewServeMux()
	store.Register(mux)
	get := func(path string, v any) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &env) != nil || json.Unmarshal(env.Data, v) != nil {
			t.Fatalf("%s: %d", path, rec.Code)
		}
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
	served := map[string]brainplane.Health{}
	for _, ep := range m.Episodes {
		base := "/api/v1/brain/episodes/" + ep
		var h brainplane.Health
		var q brainplane.Quality
		get(base+"/health", &h)
		get(base+"/quality", &q)
		rps, er, p95 := count(h)
		want := 15.0
		if ep == m.Episode5s {
			want = brainplane.Step5S
		}
		t.Logf("episode %s: cadence %s step %v s pre-roll %v s; %d services x %d steps; defined rps %d, error_ratio %d, p95 %d; quality expected %d, complete %d/%d, gaps %d, conformant %d",
			ep, q.Window.Cadence(), q.Window.StepS, q.Window.MetricsFromS, len(h.Services), len(h.TS), rps, er, p95, q.ExpectedSamples, q.SeriesComplete, q.Series, q.SeriesWithGaps, q.StepConformant)
		if h.StepS != want || q.Window.StepS != want || rps == 0 || p95 == 0 || q.SeriesComplete == 0 || q.StepConformant != q.Series {
			t.Errorf("episode %s does not derive on its cadence", ep)
		}
		served[ep] = h
	}
	views, _ := filepath.Glob(filepath.Join(dir, "brain", "odys", "*.brainview-5s.json"))
	if len(views) != 1 {
		t.Skipf("%d 5 s views in brain/odys (the records bind the 15 s view)", len(views))
	}
	raw, err := os.ReadFile(views[0])
	if err != nil {
		t.Fatal(err)
	}
	v, err := brainplane.DecodeArenaViewShape(raw, brainplane.ShapeRC5S)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	raw = nil
	ep, err := brainplane.ProjectArenaViewShape(v, hex.EncodeToString(sum[:]), "SEALED_ARCHIVE", brainplane.ShapeRC5S)
	if err != nil {
		t.Fatal(err)
	}
	if ep.EpisodeID != m.Episode5s {
		t.Fatalf("the 5 s view projects to %s, the manifest names %s", ep.EpisodeID, m.Episode5s)
	}
	a, _ := json.Marshal(served[m.Episode5s])
	b, _ := json.Marshal(brainplane.DeriveHealth(ep))
	if string(a) != string(b) {
		t.Error("the chunk store's 5 s health differs from the whole-view projection's")
	}
}
