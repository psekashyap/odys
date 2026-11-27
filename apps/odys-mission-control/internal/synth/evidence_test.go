package synth

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/science"
)

// TestEvidenceRecordsParse: every record of the synthetic evidence tree is
// accepted by the same parsers genuine records go through.
func TestEvidenceRecordsParse(t *testing.T) {
	ev, err := WriteEvidence(t.TempDir(), Default)
	if err != nil {
		t.Fatal(err)
	}
	read := func(rel string) []byte {
		b, err := os.ReadFile(filepath.Join(ev.CaseRoot, rel))
		if err != nil {
			t.Fatal(err)
		}

		return b
	}
	for i, slot := range []string{"P000001", "P000002"} {
		id := ev.ArenaIDs[i]
		r, err := os.OpenRoot(filepath.Join(ev.CaseRoot, "episodes", slot, "run", "archive"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Open(r, id, archive.Options{}); err != nil {
			t.Fatalf("%s archive: %v", slot, err)
		}
		r.Close()
		if _, err := science.DecodeDatasetManifest(read("episodes/" + slot + "/run/dataset/" + id + ".json")); err != nil {
			t.Fatalf("%s dataset: %v", slot, err)
		}
		if _, err := science.DecodeExperimentTruth(read("evaluator-private/" + slot + "/experiment-truth/" + id + ".json")); err != nil {
			t.Fatalf("%s truth: %v", slot, err)
		}
		if _, err := science.VerifyDQ(read("evaluator-private/"+slot+"/external-dq/out/dq.json"), read("evaluator-private/"+slot+"/external-dq/out/eligibility.json")); err != nil {
			t.Fatalf("%s dq: %v", slot, err)
		}
		if _, err := science.VerifyGuard(read("episodes/"+slot+"/state/GUARD-LEDGER.jsonl"), read("episodes/"+slot+"/state/GUARD-RESULT.json")); err != nil {
			t.Fatalf("%s guard: %v", slot, err)
		}
		if _, err := science.DecodePromExport(read("episodes/"+slot+"/prometheus-export/SUMMARY.json"), read("episodes/"+slot+"/prometheus-export/DERIVED.json"), id); err != nil {
			t.Fatalf("%s prom: %v", slot, err)
		}
		mats, _ := filepath.Glob(filepath.Join(ev.CaseRoot, "episodes", slot, "run", "world-artifacts", "worlds", "materialized-*.json"))
		if len(mats) != 1 {
			t.Fatal("materialized world")
		}
		raw, _ := os.ReadFile(mats[0])
		if _, err := science.DecodeMaterializedWorld(raw, id, ""); err != nil {
			t.Fatalf("%s world: %v", slot, err)
		}
	}
	q, err := science.DecodeQ01(read("evaluator-private/P000002/q01/Q01-VERDICT.json"))
	if err != nil {
		t.Fatal(err)
	}
	cr, _ := os.ReadFile(ev.CaseResult)
	c, err := science.DecodeCaseResult(cr)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Slots[1].BindQ01(q); err != nil {
		t.Fatal(err)
	}
	if _, err := science.DecodeJournal(read("episodes/P000002/run/journal/"+ev.ArenaIDs[1]+"/F-ODYS-SYNTHETIC.json"), ev.ArenaIDs[1], "F-ODYS-SYNTHETIC"); err != nil {
		t.Fatal(err)
	}
}
