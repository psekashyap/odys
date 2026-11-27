package brainplane_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// dualBundle exports the labelled synthetic dual-cadence Factory fixture.
func dualBundle(t *testing.T) string {
	t.Helper()
	src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{Dual: &testkit.DualPlant{}})
	out := filepath.Join(t.TempDir(), "bundle")
	if _, err := export.RunFactoryEpisode(export.FactoryOptions{EvidenceRoot: src.Root, Episode: src.Factory, ODYS: src.ODYS, Pack: src.Pack,
		EpisodeID: src.EpisodeID, Out: out, AllowSynthetic: true, Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")}); err != nil {
		t.Fatal(err)
	}

	return out
}

// TestDualCadenceStore: the Brain store serves each episode of a
// dual-cadence bundle on its own cadence (the 15 s projection on 15 s, the
// episode_5s projection on 5 s with its pre-roll), and refuses a manifest
// whose episode_5s does not name the BRAIN_5S projection.
func TestDualCadenceStore(t *testing.T) {
	dir := dualBundle(t)
	store, err := brainplane.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	m := store.Manifest()
	mux := http.NewServeMux()
	store.Register(mux)
	for _, ep := range m.Episodes {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/brain/episodes/"+ep+"/quality", nil))
		var env struct {
			Data brainplane.Quality `json:"data"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &env) != nil {
			t.Fatalf("%s quality: %d", ep, rec.Code)
		}
		q := env.Data
		want := brainplane.ProfileFactory72427B7
		if ep == m.Episode5s {
			want = brainplane.ProfileBrain5S
		}
		if q.Window.Cadence() != want || q.SeriesComplete == 0 || q.StepConformant != q.Series {
			t.Errorf("%s: cadence %s, complete %d/%d, conformant %d", ep, q.Window.Cadence(), q.SeriesComplete, q.Series, q.StepConformant)
		}
	}
	store.Close()

	var other string
	for _, ep := range m.Episodes {
		if ep != m.Episode5s {
			other = ep
		}
	}
	for name, edit := range map[string]func(*bundle.BrainManifest){
		"episode_5s names no listed episode": func(b *bundle.BrainManifest) { b.Episode5s = "ep-00000000000000000000" },
		"episode_5s names the 15 s episode":  func(b *bundle.BrainManifest) { b.Episode5s = other },
		"no episode_5s beside two episodes":  func(b *bundle.BrainManifest) { b.Episode5s = "" },
		"episode_5s without the export kind": func(b *bundle.BrainManifest) { b.ExportKind, b.ODYS = "", nil },
	} {
		d := filepath.Join(t.TempDir(), "b")
		if err := os.CopyFS(d, os.DirFS(dir)); err != nil {
			t.Fatal(err)
		}
		editJSON(t, filepath.Join(d, "brain", "BRAIN-MANIFEST.json"), edit)
		resealOnly(t, d)
		if s, err := brainplane.Open(d, true); err == nil {
			s.Close()
			t.Errorf("%s: opened", name)
		} else if !strings.Contains(err.Error(), "invalid") && !strings.Contains(err.Error(), "manifest") {
			t.Logf("%s: %v", name, err)
		}
	}
}
