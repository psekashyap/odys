package export_test

import (
	"bytes"
	"encoding/base64"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

func factoryOptions(src testkit.FactorySource, out string) export.FactoryOptions {
	return export.FactoryOptions{EvidenceRoot: src.Root, Episode: src.Factory, ODYS: src.ODYS, Pack: src.Pack, EpisodeID: src.EpisodeID,
		Out: out, AllowSynthetic: true, Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")}
}

// partitionBytes concatenates every file of one bundle partition.
func partitionBytes(t *testing.T, dir string) []byte {
	t.Helper()
	var all bytes.Buffer
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		all.Write(b)
		all.WriteByte('\n')
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	return all.Bytes()
}

// TestFactoryEpisodeExportAccepted: the labelled synthetic Factory V2
// fixture exports as SYNTHETIC_TEST; the Brain partition holds the
// projection, the view, the bundle index and the verified records, and none
// of the planted evaluator canaries; the evaluator partition holds them.
func TestFactoryEpisodeExportAccepted(t *testing.T) {
	src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{})
	out := filepath.Join(t.TempDir(), "bundle")
	res, err := export.RunFactoryEpisode(factoryOptions(src, out))
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if res.Kind != bundle.KindSyntheticTest || res.Provenance.ExportKind != bundle.ExportKindFactoryEpisode || len(res.Episodes) != 1 {
		t.Fatalf("result %+v", res)
	}
	for _, rel := range []string{"brain/odys/BRAIN-INDEX.json", "brain/odys/" + src.EpisodeID + ".brainview.json", "brain/odys/records/brain/sequence.json",
		"brain/odys/governance/d000/VERDICT.json", "brain/episodes/" + res.Episodes[0] + "/EPISODE.json", "evaluator/factory/lifecycle/EPISODE.json",
		"evaluator/factory/archive/truth.json", "evaluator/odys/eval-seq/SEQUENCE-EVALUATION.json", "evaluator/EVAL-MANIFEST.json"} {
		if _, err := os.Stat(filepath.Join(out, rel)); err != nil {
			t.Errorf("missing %s", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "brain", "odys", "records", "brain", "run.json")); err == nil {
		t.Error("an EXCLUDED sidecar reached the Brain partition")
	}
	if hits := testkit.ScanLeaks(partitionBytes(t, filepath.Join(out, "brain")), testkit.FactoryCanaries()); len(hits) > 0 {
		t.Fatalf("canaries in the Brain partition: %v", hits)
	}
	ev := partitionBytes(t, filepath.Join(out, "evaluator"))
	for _, c := range testkit.FactoryCanaries() {
		if len(testkit.ScanLeaks(ev, []string{c})) != 1 {
			t.Errorf("positive control: %s is not in the evaluator partition", c)
		}
	}
	if !bytes.Contains(ev, []byte(`"family": "`+testkit.FactoryCanaryFamily+`"`)) {
		t.Error("positive control: the family code is not in the evaluator partition")
	}
	// a plan run writes nothing and returns the digests to approve
	plan := factoryOptions(src, filepath.Join(t.TempDir(), "never"))
	plan.PlanSources = true
	pr, err := export.RunFactoryEpisode(plan)
	if err != nil || pr.FactoryPlan == nil || len(pr.FactoryPlan.SyntheticSignatures) == 0 || pr.FactoryPlan.ODYSRecordSetSHA256 == "" {
		t.Fatalf("plan: %+v %v", pr.FactoryPlan, err)
	}
	if _, err := os.Stat(plan.Out); err == nil {
		t.Fatal("a plan run wrote its output")
	}
	// without --allow-synthetic a synthetic source is refused
	o := factoryOptions(src, filepath.Join(t.TempDir(), "b2"))
	o.AllowSynthetic = false
	if _, err := export.RunFactoryEpisode(o); export.CodeOf(err) != export.ESyntheticMislabeled && export.CodeOf(err) != export.ERecordRefused {
		t.Fatalf("synthetic source without consent: %v", err)
	}
}

// TestFactoryEpisodeTruthScan (Phase H test 1): a canary taken from each
// evaluator source and copied into any Brain-partition byte refuses the
// export with E_LEAK_DETECTED; records are resealed after the edit, so
// only the truth-token scan can catch it.
func TestFactoryEpisodeTruthScan(t *testing.T) {
	appendTo := func(field *any, canary string) { *field = fmter(*field) + " " + canary + " " }
	cases := map[string]testkit.FactoryPlant{
		"view (log endpoint) / scenario name": {View: func(v *brainplane.ArenaView) { v.Logs[0].Endpoint = "/" + testkit.FactoryCanaryScenario }},
		"decision text / actuator id": {Records: func(r map[string][]byte) {
			testkit.FactoryRecordEdit(t, "brain/d000/decision.json", func(m map[string]any) {
				e := m["explanation"].(map[string]any)
				s := e["summary"]
				appendTo(&s, testkit.FactoryCanaryActuator)
				e["summary"] = s
			})(r)
		}},
		"hypothesis statement / compound id": {Records: func(r map[string][]byte) {
			testkit.FactoryRecordEdit(t, "brain/d001/decision.json", func(m map[string]any) {
				h := m["hypotheses"].([]any)[0].(map[string]any)
				s := h["statement"]
				appendTo(&s, testkit.FactoryCanaryCompound)
				h["statement"] = s
			})(r)
		}},
		"feature input pointer / fault parameter": {Records: func(r map[string][]byte) {
			testkit.FactoryRecordEdit(t, testkit.FirstFactoryRecord(r, "models/features/"), func(m map[string]any) {
				for _, f := range m["features"].([]any) {
					if in := f.(map[string]any)["inputs"].([]any); len(in) > 0 {
						f.(map[string]any)["inputs"] = []any{"/metrics/0/samples/added_latency_ms"}
						return
					}
				}
				t.Fatal("no feature with inputs")
			})(r)
		}},
		"score detail / actuator id (base64 spelling)": {Records: func(r map[string][]byte) {
			testkit.FactoryRecordEdit(t, testkit.FirstFactoryRecord(r, "models/scores/"), func(m map[string]any) {
				ns := m["not_scoreable"].(map[string]any)
				s := ns["detail"]
				appendTo(&s, base64.StdEncoding.EncodeToString([]byte(testkit.FactoryCanaryActuator)))
				ns["detail"] = s
			})(r)
		}},
		"trace text / scenario name (lowercase spelling)": {Records: func(r map[string][]byte) {
			testkit.FactoryRecordEdit(t, "brain/d000/trace.json", func(m map[string]any) {
				q := m["rounds"].([]any)[0].(map[string]any)["queries"].([]any)[0].(map[string]any)
				s := q["result_summary"]
				appendTo(&s, strings.ToLower(testkit.FactoryCanaryScenario))
				q["result_summary"] = s
			})(r)
		}},
		"decision text / family code (whole token)": {Records: func(r map[string][]byte) {
			testkit.FactoryRecordEdit(t, "brain/d002/decision.json", func(m map[string]any) {
				e := m["explanation"].(map[string]any)
				s := e["summary"]
				appendTo(&s, "("+testkit.FactoryCanaryFamily+")")
				e["summary"] = s
			})(r)
		}},
		// docs/PHASE-H-SECURITY-VALIDATION.md task 1: the holes the shipped
		// rule left open
		// (the fixture records its family code in both cases, so the mixed
		// spelling stands for the genuine lowercase-hex code the shipped rule
		// checked in uppercase only)
		"decision text / family code in another case, in a path": {Records: func(r map[string][]byte) {
			testkit.FactoryRecordEdit(t, "brain/d002/decision.json", func(m map[string]any) {
				e := m["explanation"].(map[string]any)
				s := e["summary"]
				appendTo(&s, "faults/"+strings.ToLower(testkit.FactoryCanaryFamily[:2])+testkit.FactoryCanaryFamily[2:]+"/inject")
				e["summary"] = s
			})(r)
		}},
		"decision text / injection instant in a sample spelling": {Records: func(r map[string][]byte) {
			testkit.FactoryRecordEdit(t, "brain/d001/decision.json", func(m map[string]any) {
				e := m["explanation"].(map[string]any)
				s := e["summary"]
				appendTo(&s, "fault applied at 2000-01-01T00:34:00Z" /* the synthetic journal applied_at, on the view grid */)
				e["summary"] = s
			})(r)
		}},
	}
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), plant)
			out := filepath.Join(t.TempDir(), "bundle")
			_, err := export.RunFactoryEpisode(factoryOptions(src, out))
			if export.CodeOf(err) != export.ELeakDetected {
				t.Fatalf("want %s, got %v", export.ELeakDetected, err)
			}
			if _, err := os.Stat(out); err == nil {
				t.Fatal("a refused export wrote its output")
			}
		})
	}
}

func fmter(v any) string {
	s, _ := v.(string)

	return s
}
