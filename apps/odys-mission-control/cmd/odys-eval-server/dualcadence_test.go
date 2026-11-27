package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestDualCadenceEvaluator: on a labelled synthetic dual-cadence bundle the
// evaluator routes resolve both Brain episodes (the 15 s and the BRAIN_5S
// projection) to the same Factory episode, whose panel states the 5 s
// plane (ARCHIVED, exported, with its Brain episode); a WITHHELD plane is
// stated with its recorded status and no 5 s episode. The raw 5 s record is
// not served on the evaluator origin either (it is not an exported source).
func TestDualCadenceEvaluator(t *testing.T) {
	for _, tc := range []struct {
		plant    testkit.DualPlant
		status   string
		exported bool
		withheld string
		// noSeqEval removes lane D's sequence evaluation (re-review R-1)
		noSeqEval bool
	}{{testkit.DualPlant{}, "ARCHIVED", true, "", false}, {testkit.DualPlant{Status: "WITHHELD"}, "WITHHELD", false, "", false},
		{testkit.DualPlant{Status: "THIN_MISMATCH"}, "THIN_MISMATCH", false, "", false},
		{testkit.DualPlant{Block: "REFUSED_NAMED"}, "ARCHIVED", false, "PACK_REFUSED", false},
		{testkit.DualPlant{}, "ARCHIVED", false, "POST_SEAL_NOT_VERIFIED", true},
		{testkit.DualPlant{SeqEvalV1: true}, "ARCHIVED", false, "POST_SEAL_NOT_VERIFIED", false}} {
		src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{Dual: &tc.plant})
		if tc.noSeqEval {
			if err := os.Remove(filepath.Join(src.ODYS, "eval-seq", "SEQUENCE-EVALUATION.json")); err != nil {
				t.Fatal(err)
			}
		}
		dir := filepath.Join(t.TempDir(), "bundle")
		if _, err := export.RunFactoryEpisode(export.FactoryOptions{EvidenceRoot: src.Root, Episode: src.Factory, ODYS: src.ODYS, Pack: src.Pack,
			EpisodeID: src.EpisodeID, Out: dir, AllowSynthetic: true, Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")}); err != nil {
			t.Fatal(err)
		}
		keyFile := filepath.Join(t.TempDir(), "k")
		if err := authz.NewKeyFile(keyFile); err != nil {
			t.Fatal(err)
		}
		keys, err := authz.LoadKey(keyFile)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }
		brain, err := brainplane.Open(dir, true)
		if err != nil {
			t.Fatal(err)
		}
		set, err := odysrec.Attach(brain, dir, true)
		if err != nil {
			t.Fatal(err)
		}
		eval, err := evalplane.Open(evalplane.Options{BundleDir: dir, AllowSynthetic: true, Keys: keys, Now: clock, ODYS: set})
		if err != nil {
			t.Fatal(err)
		}
		tok, err := keys.Mint(authz.RoleEvaluator, "test", time.Hour, now)
		if err != nil {
			t.Fatal(err)
		}
		h := Handler(brain, eval, keys, nil, httpx.DefaultLimits, httpx.OriginPolicy{}, testkit.Hosts, clock)
		eps := brain.Manifest().Episodes
		if want := map[bool]int{true: 2, false: 1}[tc.exported]; len(eps) != want {
			t.Fatalf("%s: %d Brain episodes", tc.status, len(eps))
		}
		var corpus bytes.Buffer
		for _, ep := range eps {
			code, b := testkit.Get(t, h, "/api/v1/evaluator/episodes/"+ep+"/factory", tok)
			if code != 200 {
				t.Fatalf("%s %s: %d", tc.status, ep, code)
			}
			testkit.ValidateSchema(t, "EnvFactoryEpisode", b)
			var env struct {
				Data evalplane.FactoryEpisodeView `json:"data"`
			}
			if err := json.Unmarshal(b, &env); err != nil {
				t.Fatal(err)
			}
			p := env.Data.BrainPlane5s
			if p == nil || p.Status != tc.status || p.Exported != tc.exported || p.Withheld != tc.withheld || (tc.withheld != "") != (p.WithheldReason != "") ||
				(env.Data.EpisodeID5s != "") != tc.exported || env.Data.ArenaEpisodeID != src.EpisodeID {
				t.Errorf("%s %s: plane %+v, 5 s episode %q", tc.status, ep, p, env.Data.EpisodeID5s)
			}
			for _, r := range []string{"/phases", "/guard"} {
				if code, b := testkit.Get(t, h, "/api/v1/evaluator/episodes/"+ep+r, tok); code != 200 {
					t.Errorf("%s %s%s: %d", tc.status, ep, r, code)
				} else {
					corpus.Write(b)
				}
			}
			corpus.Write(b)
		}
		if bytes.Contains(corpus.Bytes(), []byte(testkit.FactoryCanaryRaw5s)) {
			t.Errorf("%s: the raw 5 s record is served on the evaluator origin", tc.status)
		}
	}
}

// TestPostSealUnverified5sProjectionRefused (security re-review R-1, defence
// in depth): a bundle forged to project the 5 s episode without lane D's
// sequence evaluation (the evaluator copy and its manifest source removed,
// both partitions re-sealed) is refused when the evaluator plane opens.
func TestPostSealUnverified5sProjectionRefused(t *testing.T) {
	src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{Dual: &testkit.DualPlant{}})
	dir := filepath.Join(t.TempDir(), "bundle")
	if _, err := export.RunFactoryEpisode(export.FactoryOptions{EvidenceRoot: src.Root, Episode: src.Factory, ODYS: src.ODYS, Pack: src.Pack,
		EpisodeID: src.EpisodeID, Out: dir, AllowSynthetic: true, Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")}); err != nil {
		t.Fatal(err)
	}
	mp := filepath.Join(dir, "evaluator", "EVAL-MANIFEST.json")
	raw, err := os.ReadFile(mp)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	f := m["factory"].(map[string]any)
	if f["episode_id_5s"] == nil {
		t.Fatal("the control export projects no 5 s episode")
	}
	sources := f["sources"].(map[string]any)
	rel, _ := sources["odys:eval-seq/SEQUENCE-EVALUATION.json"].(string)
	if rel == "" {
		t.Fatal("the control export records no sequence evaluation source")
	}
	delete(sources, "odys:eval-seq/SEQUENCE-EVALUATION.json")
	if err := os.Remove(filepath.Join(dir, "evaluator", filepath.FromSlash(rel))); err != nil {
		t.Fatal(err)
	}
	b, _ := json.MarshalIndent(m, "", " ")
	if err := os.WriteFile(mp, b, 0o644); err != nil {
		t.Fatal(err)
	}
	testkit.ResealFixture(t, dir)
	brain, err := brainplane.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	set, err := odysrec.Attach(brain, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "k")
	if err := authz.NewKeyFile(keyFile); err != nil {
		t.Fatal(err)
	}
	keys, err := authz.LoadKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	_, err = evalplane.Open(evalplane.Options{BundleDir: dir, AllowSynthetic: true, Keys: keys, Now: time.Now, ODYS: set})
	if err == nil || !strings.Contains(err.Error(), "post-seal leakage verdict ok:true on that 5 s view (R-1, R-2)") {
		t.Fatalf("a 5 s projection without a post-seal verdict opened: %v", err)
	}
}
