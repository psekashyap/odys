package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainserve"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestDualCadenceBrainServer (docs/DUAL-CADENCE-INGEST.md): the Brain server
// of a labelled synthetic dual-cadence bundle serves both projections, each
// conforming to openapi.yaml with its own cadence (window.profile, step_s,
// metrics_from_s, twin_episode_id), both views through the bundle index,
// and no byte of the raw 5 s record (EVALUATOR class) or any evaluator
// canary on any Brain route.
func TestDualCadenceBrainServer(t *testing.T) {
	dir := t.TempDir()
	src := testkit.WriteFactoryFixture(t, filepath.Join(dir, "src"), testkit.FactoryPlant{Dual: &testkit.DualPlant{}})
	bdir := filepath.Join(dir, "bundle")
	if _, err := export.RunFactoryEpisode(export.FactoryOptions{EvidenceRoot: src.Root, Episode: src.Factory, ODYS: src.ODYS, Pack: src.Pack,
		EpisodeID: src.EpisodeID, Out: bdir, AllowSynthetic: true, Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")}); err != nil {
		t.Fatal(err)
	}
	p, err := brainserve.Prepare(context.Background(), brainserve.Config{BundleDir: bdir, AllowSynthetic: true})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	defer p.Store.Close()
	if p.ODYS == nil || p.ODYS.Refused() != 0 || len(p.ODYS.Views()) != 2 {
		t.Fatalf("bundle-bound ODYS records: %v", p.ODYS)
	}
	h := p.Handler(httpx.DefaultLimits, testkit.Hosts)
	_, list := testkit.Get(t, h, "/api/v1/brain/episodes", "")
	testkit.ValidateSchema(t, "EnvEpisodeList", list)
	var env struct {
		Data brainplane.EpisodeList `json:"data"`
	}
	if err := json.Unmarshal(list, &env); err != nil || len(env.Data.Episodes) != 2 {
		t.Fatalf("episode list %s", list)
	}
	op5 := brainplane.OpaqueEpisodeID(src.View5sSHA256)
	for _, e := range env.Data.Episodes {
		want5 := e.EpisodeID == op5
		if e.TwinEpisodeID == "" || e.TwinEpisodeID == e.EpisodeID || (e.Window.Profile == brainplane.ProfileBrain5S) != want5 ||
			want5 && (e.Window.StepS != 5 || e.Window.MetricsFromS != -15) || !want5 && e.Window.StepS != 15 {
			t.Errorf("episode %+v", e)
		}
		base := "/api/v1/brain/episodes/" + e.EpisodeID
		for route, schema := range map[string]string{"/summary": "EnvSummary", "/topology": "EnvTopology", "/health": "EnvHealth", "/quality": "EnvQuality",
			"/metrics": "EnvSeriesPage", "/logs?limit=50": "EnvLogPage", "/spans?limit=50": "EnvSpanPage", "/kubernetes": "EnvKubernetes"} {
			code, b := testkit.Get(t, h, base+route, "")
			if code != 200 {
				t.Fatalf("%s%s: %d %s", e.EpisodeID, route, code, b)
			}
			testkit.ValidateSchema(t, schema, b)
		}
	}
	for route, schema := range map[string]string{"/api/v1/brain/odys/replays": "EnvODYSReplays", "/api/v1/brain/odys/observability": "EnvODYSObservability"} {
		code, b := testkit.Get(t, h, route, "")
		if code != 200 {
			t.Fatalf("%s: %d", route, code)
		}
		testkit.ValidateSchema(t, schema, b)
	}
	corpus, n := testkit.CrawlBrain(t, h, "")
	if bytes.Contains(corpus, []byte(testkit.FactoryCanaryRaw5s)) || len(testkit.ScanLeaks(corpus, []string{testkit.FactoryCanaryRaw5s})) > 0 {
		t.Fatal("NEGATIVE CONTROL FAILED: the raw 5 s record reached a Brain route")
	}
	if hits := testkit.ScanLeaks(corpus, testkit.FactoryCanaries()); len(hits) > 0 {
		t.Fatalf("evaluator canaries reached the Brain plane: %v", hits)
	}
	if hits := factoryeval.ScanShort(corpus, []string{testkit.FactoryCanaryFamily}, true); len(hits) > 0 {
		t.Fatalf("the family code reached the Brain plane: %v", hits)
	}
	if !bytes.Contains(corpus, []byte(`"profile":"BRAIN_5S"`)) {
		t.Error("the crawl never met the 5 s projection")
	}
	raw, _ := os.ReadFile(filepath.Join(bdir, "brain", "BRAIN-MANIFEST.json"))
	t.Logf("%d Brain requests, %d bytes, 0 canaries; manifest %d bytes", n, len(corpus), len(raw))
}

// TestRefused5sNotServed (security review BLOCKER-1, the reviewer's
// TestSecRefused5sServed modes): when the chain's pack does not export the
// 5 s view, the Brain origin serves no BRAIN_5S episode: the export either
// withholds it or refuses (an unknown block shape).
func TestRefused5sNotServed(t *testing.T) {
	for _, mode := range []string{"pack-15s-only", "pack-5s-REFUSED-precheck-FAIL", "chain-shape-REFUSED-leakage"} {
		dir := t.TempDir()
		d := testkit.DualPlant{}
		switch mode {
		case "pack-15s-only":
			d.Pack = testkit.DualPack15s
		case "chain-shape-REFUSED-leakage":
			d.Block = "REFUSED_NAMED"
		}
		src := testkit.WriteFactoryFixture(t, filepath.Join(dir, "src"), testkit.FactoryPlant{Dual: &d})
		if mode == "pack-5s-REFUSED-precheck-FAIL" {
			p := filepath.Join(src.Pack, "brain", "BRAIN-INDEX.json")
			b, _ := os.ReadFile(p)
			var ix map[string]any
			if err := json.Unmarshal(b, &ix); err != nil {
				t.Fatal(err)
			}
			ix["episodes"].([]any)[0].(map[string]any)["brainview_5s"] = map[string]any{"status": "REFUSED", "leakage_precheck": "FAIL",
				"leakage_problems": []string{"synthetic"}}
			b, _ = json.Marshal(ix)
			if err := os.WriteFile(p, b, 0o644); err != nil {
				t.Fatal(err)
			}
			_ = os.Remove(filepath.Join(src.Pack, "brain", src.EpisodeID+".brainview-5s.json"))
		}
		bdir := filepath.Join(dir, "bundle")
		if _, err := export.RunFactoryEpisode(export.FactoryOptions{EvidenceRoot: src.Root, Episode: src.Factory, ODYS: src.ODYS, Pack: src.Pack,
			EpisodeID: src.EpisodeID, Out: bdir, AllowSynthetic: true, Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")}); err != nil {
			t.Logf("%s: export refused: %v", mode, err)
			continue
		}
		p, err := brainserve.Prepare(context.Background(), brainserve.Config{BundleDir: bdir, AllowSynthetic: true})
		if err != nil {
			t.Fatalf("%s: prepare: %v", mode, err)
		}
		h := p.Handler(httpx.DefaultLimits, testkit.Hosts)
		op5 := brainplane.OpaqueEpisodeID(src.View5sSHA256)
		if code, _ := testkit.Get(t, h, "/api/v1/brain/episodes/"+op5+"/metrics", ""); code != 404 {
			t.Errorf("%s: the 5 s episode is served (HTTP %d)", mode, code)
		}
		_, list := testkit.Get(t, h, "/api/v1/brain/episodes", "")
		if bytes.Contains(list, []byte("BRAIN_5S")) || bytes.Contains(list, []byte(op5)) {
			t.Errorf("%s: the episode list names the 5 s projection", mode)
		}
		p.Store.Close()
	}
}

// TestPostSealUnverified5sNotServed (security re-review R-1, the reviewer's
// R1/R2 probes; re-check R-2, D4/D5): a source without lane D's sequence
// evaluation, or whose ok:true verdict is not about the 5 s view (a 5 s
// evaluation bound to the 15 s view, a v1 evaluation), exports, but the
// Brain server serves only the 15 s episode; the 5 s one is not served.
func TestPostSealUnverified5sNotServed(t *testing.T) {
	for _, probe := range []string{"R1", "R2", "D4", "D5"} {
		dir := t.TempDir()
		plant := testkit.FactoryPlant{Dual: &testkit.DualPlant{SeqEvalV1: probe == "D5"}}
		if probe == "D4" {
			plant.SeqEval = func(se map[string]any, s testkit.FactorySource, ds string) {
				se["view_binding"] = map[string]any{"bound_cadence": "15s", "bound_profile": "FACTORY_72427B7", "bound_sha256": s.ViewSHA256,
					"scanned_view_sha256": s.ViewSHA256, "grid_step_s": 15, "dataset_record_sha256": ds}
			}
		}
		src := testkit.WriteFactoryFixture(t, filepath.Join(dir, "src"), plant)
		switch probe {
		case "R1":
			if err := os.Remove(filepath.Join(src.ODYS, "eval-seq", "SEQUENCE-EVALUATION.json")); err != nil {
				t.Fatal(err)
			}
		case "R2":
			if err := os.RemoveAll(filepath.Join(src.ODYS, "eval-seq")); err != nil {
				t.Fatal(err)
			}
		}
		bdir := filepath.Join(dir, "bundle")
		if _, err := export.RunFactoryEpisode(export.FactoryOptions{EvidenceRoot: src.Root, Episode: src.Factory, ODYS: src.ODYS, Pack: src.Pack,
			EpisodeID: src.EpisodeID, Out: bdir, AllowSynthetic: true, Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")}); err != nil {
			t.Fatalf("%s: %v", probe, err)
		}
		p, err := brainserve.Prepare(context.Background(), brainserve.Config{BundleDir: bdir, AllowSynthetic: true})
		if err != nil {
			t.Fatalf("%s: prepare: %v", probe, err)
		}
		h := p.Handler(httpx.DefaultLimits, testkit.Hosts)
		op5, op15 := brainplane.OpaqueEpisodeID(src.View5sSHA256), brainplane.OpaqueEpisodeID(src.ViewSHA256)
		if code, _ := testkit.Get(t, h, "/api/v1/brain/episodes/"+op5+"/metrics", ""); code != 404 {
			t.Errorf("%s: the 5 s episode is served (HTTP %d)", probe, code)
		}
		if code, _ := testkit.Get(t, h, "/api/v1/brain/episodes/"+op15+"/metrics", ""); code != 200 {
			t.Errorf("%s: the 15 s episode is not served (HTTP %d)", probe, code)
		}
		if _, list := testkit.Get(t, h, "/api/v1/brain/episodes", ""); bytes.Contains(list, []byte("BRAIN_5S")) || bytes.Contains(list, []byte(op5)) {
			t.Errorf("%s: the episode list names the 5 s projection", probe)
		}
		p.Store.Close()
	}
}
