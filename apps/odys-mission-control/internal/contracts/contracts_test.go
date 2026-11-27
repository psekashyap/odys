package contracts

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/server"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

type meta struct {
	ID       string `json:"$id"`
	Contract string `json:"x-odys-contract"`
	Plane    string `json:"x-odys-plane"`
	Status   string `json:"x-odys-status"`
}

func schemas(t *testing.T) (map[string]meta, *jsonschema.Compiler) {
	t.Helper()
	dir := filepath.Join(testkit.ModuleRoot(), "api", "schemas")
	files, err := filepath.Glob(filepath.Join(dir, "*.schema.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no schemas: %v", err)
	}
	c := jsonschema.NewCompiler()
	out := map[string]meta{}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		var m meta
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if filepath.Base(f) != m.Contract+".schema.json" || m.ID != "urn:odys:schema:"+m.Contract {
			t.Errorf("%s: id/contract/file name disagree", f)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.AddResource(m.ID, doc); err != nil {
			t.Fatal(err)
		}
		out[m.Contract] = m
	}
	for id := range out {
		if _, err := c.Compile("urn:odys:schema:" + id); err != nil {
			t.Errorf("compile %s: %v", id, err)
		}
	}

	return out, c
}

// TestEveryContractRefHasASchema: every contract a route or panel names exists.
func TestEveryContractRefHasASchema(t *testing.T) {
	all, _ := schemas(t)
	need := map[string]string{server.OperatorContract: "operator route"}
	for _, c := range brainplane.Capabilities {
		need[c.Contract] = "brain route " + c.Route
	}
	for _, c := range evalplane.EvaluationCapabilities {
		need[c.Contract] = "evaluator route " + c.Route
	}
	web, err := os.ReadFile(filepath.Join(testkit.ModuleRoot(), "web", "src", "contracts.ts"))
	if os.IsNotExist(err) {
		if _, derr := os.Stat(filepath.Join(testkit.ModuleRoot(), "web")); os.IsNotExist(derr) {
			t.Log("web/ absent (backend-only tree): skipping the UI capability cross-check")
		} else {
			t.Fatal(err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`'(odys\.[a-z.-]+\.v[0-9]+)'`).FindAllSubmatch(web, -1) {
		need[string(m[1])] = "web/src/contracts.ts"
	}
	for c, who := range need {
		m, ok := all[c]
		if !ok {
			t.Errorf("%s (named by %s) has no schema", c, who)
			continue
		}
		if m.Status != "NOT_IMPLEMENTED" {
			t.Errorf("%s is served as NOT_IMPLEMENTED but its schema says %s", c, m.Status)
		}
	}
}

// TestBrainSchemasCarryNoTruthFields: no Brain-plane contract may define a
// field that could carry evaluator truth.
func TestBrainSchemasCarryNoTruthFields(t *testing.T) {
	all, _ := schemas(t)
	forbidden := regexp.MustCompile(`^(truth|truth_seal|fault|fault_family|actuator|actuator_id|arm|episode_mode|label|labels|case_id|seed|slot_map|experiment)$`)
	for c, m := range all {
		if m.Plane != "brain" {
			continue
		}
		b, _ := os.ReadFile(filepath.Join(testkit.ModuleRoot(), "api", "schemas", c+".schema.json"))
		var doc any
		_ = json.Unmarshal(b, &doc)
		var walk func(any)
		walk = func(v any) {
			switch x := v.(type) {
			case map[string]any:
				if props, ok := x["properties"].(map[string]any); ok {
					for k := range props {
						if forbidden.MatchString(k) {
							t.Errorf("%s: brain-plane field %q", c, k)
						}
					}
				}
				for _, e := range x {
					walk(e)
				}
			case []any:
				for _, e := range x {
					walk(e)
				}
			}
		}
		walk(doc)
	}
}

// TestBundleFilesConformToFormats validates generated bundles and the
// classification file against their implemented format schemas.
func TestBundleFilesConformToFormats(t *testing.T) {
	_, c := schemas(t)
	validate := func(id, file string) {
		t.Helper()
		sch, err := c.Compile("urn:odys:schema:" + id)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		inst, err := jsonschema.UnmarshalJSON(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := sch.Validate(inst); err != nil {
			t.Errorf("%s does not conform to %s: %v", filepath.Base(file), id, err)
		}
	}
	for _, o := range []synth.Options{synth.Default, synth.CanaryOptions} {
		dir := testkit.Bundle(t, o)
		validate("odys.bundle.v1", filepath.Join(dir, "BUNDLE.json"))
		validate("odys.brain.manifest.v1", filepath.Join(dir, "brain", "BRAIN-MANIFEST.json"))
		validate("odys.eval.manifest.v1", filepath.Join(dir, "evaluator", "EVAL-MANIFEST.json"))
		for _, f := range []struct{ glob, id string }{
			{"EPISODE.json", "odys.brain.episode.v2"}, {"metrics.json", "odys.brain.metrics.v1"},
			{"kubernetes.json", "odys.brain.kubernetes.v1"}, {"logs-*.json", "odys.brain.logs-chunk.v1"},
			{"spans-*.json", "odys.brain.spans-chunk.v1"}, {"traces-*.json", "odys.brain.spans-chunk.v1"},
		} {
			files, _ := filepath.Glob(filepath.Join(dir, "brain", "episodes", "ep-*", f.glob))
			if len(files) < 2 {
				t.Fatalf("%s: %d %s files", o.Name, len(files), f.glob)
			}
			for _, e := range files {
				validate(f.id, e)
			}
		}
		eps, _ := filepath.Glob(filepath.Join(dir, "evaluator", "episodes", "*.json"))
		if len(eps) != 2 {
			t.Fatalf("%s: %d evaluator episodes", o.Name, len(eps))
		}
		for _, e := range eps {
			validate("odys.eval.episode.v1", e)
		}
	}
	// Phase H: an exported FACTORY_V2_EPISODE bundle
	fsrc := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "factory-src"), testkit.FactoryPlant{})
	fdir := filepath.Join(t.TempDir(), "factory-bundle")
	if _, err := export.RunFactoryEpisode(export.FactoryOptions{EvidenceRoot: fsrc.Root, Episode: fsrc.Factory, ODYS: fsrc.ODYS, Pack: fsrc.Pack,
		EpisodeID: fsrc.EpisodeID, Out: fdir, AllowSynthetic: true, Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")}); err != nil {
		t.Fatal(err)
	}
	validate("odys.bundle.v1", filepath.Join(fdir, "BUNDLE.json"))
	validate("odys.brain.manifest.v1", filepath.Join(fdir, "brain", "BRAIN-MANIFEST.json"))
	validate("odys.eval.manifest.v1", filepath.Join(fdir, "evaluator", "EVAL-MANIFEST.json"))
	// dual-cadence: the labelled synthetic dual-cadence Factory fixture
	dsrc := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "dual-src"), testkit.FactoryPlant{Dual: &testkit.DualPlant{}})
	ddir := filepath.Join(t.TempDir(), "dual-bundle")
	if _, err := export.RunFactoryEpisode(export.FactoryOptions{EvidenceRoot: dsrc.Root, Episode: dsrc.Factory, ODYS: dsrc.ODYS, Pack: dsrc.Pack,
		EpisodeID: dsrc.EpisodeID, Out: ddir, AllowSynthetic: true, Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")}); err != nil {
		t.Fatal(err)
	}
	validate("odys.brain.manifest.v1", filepath.Join(ddir, "brain", "BRAIN-MANIFEST.json"))
	validate("odys.eval.manifest.v1", filepath.Join(ddir, "evaluator", "EVAL-MANIFEST.json"))
	dualEps, _ := filepath.Glob(filepath.Join(ddir, "brain", "episodes", "ep-*", "EPISODE.json"))
	if len(dualEps) != 2 {
		t.Fatalf("dual-cadence bundle: %d episodes", len(dualEps))
	}
	for _, e := range dualEps {
		validate("odys.brain.episode.v2", e)
		validate("odys.brain.metrics.v1", filepath.Join(filepath.Dir(e), "metrics.json"))
	}
	validate("odys.classification.v1", filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json"))
	if !strings.HasSuffix(testkit.ModuleRoot(), filepath.Join("apps", "odys-mission-control")) {
		t.Fatal("module root")
	}
}
