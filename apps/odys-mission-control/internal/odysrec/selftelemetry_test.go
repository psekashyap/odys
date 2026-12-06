package odysrec

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The fixture is a TEST FIXTURE made by testdata/gen_self_telemetry.py with
// the real producer (factory/self_observability.py collect) over a small
// synthetic run tree: nothing ran on any cluster.
const selfTelemetryFixture = "testdata/self-telemetry-test-fixture"

func TestSelfTelemetryFixtureLoadsWithEveryPart(t *testing.T) {
	rec, state, err := LoadSelfTelemetry(selfTelemetryFixture)
	if err != nil {
		t.Fatal(err)
	}
	if state != "SYNTHETIC" || len(rec.FileSHA256) != 64 || rec.ContentSHA256 == "" {
		t.Fatalf("state %q sha %q", state, rec.FileSHA256)
	}
	if len(rec.Stages) != 11 || rec.Stages[0].Stage != "ingest" || rec.Stages[10].Stage != "report" {
		t.Fatalf("stages: %+v", rec.Stages)
	}
	if len(rec.Brain.Decisions) == 0 || len(rec.Governance.Verdicts) == 0 || rec.Governance.Approvals.Pending != 1 {
		t.Fatalf("brain/governance: %+v %+v", rec.Brain, rec.Governance)
	}
	if len(rec.Models) == 0 || rec.Models[0].Stream != "M1" || rec.Models[0].Drift.Value == nil || len(rec.InferenceLog) == 0 {
		t.Fatalf("models: %+v", rec.Models)
	}
	if rec.Reports.AcceptanceRate == nil || rec.Safety.Conformance.Status != "PASS" || rec.Traces.Count != 1 {
		t.Fatalf("reports/safety: %+v %+v", rec.Reports, rec.Safety)
	}
	if !strings.Contains(rec.Statement, "never an input of the Brain") {
		t.Fatalf("statement: %q", rec.Statement)
	}
}

// rewrite edits the fixture record into dir (optionally re-stamped), so that
// only the check under test can refuse it.
func rewrite(t *testing.T, edit func(map[string]any), restamp bool) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(selfTelemetryFixture, "SELF-TELEMETRY.json"))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	out, _ := json.Marshal(m)
	if restamp {
		c, err := Canonical(out, "content_sha256")
		if err != nil {
			t.Fatal(err)
		}
		m["content_sha256"] = sha256Hex(c)
		out, _ = json.Marshal(m)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SELF-TELEMETRY.json"), out, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSelfTelemetryRestampedUnchangedStillLoads(t *testing.T) {
	if _, _, err := LoadSelfTelemetry(rewrite(t, func(map[string]any) {}, true)); err != nil {
		t.Fatal(err)
	}
}

func TestSelfTelemetryRefusesForgedOrUnboundedRecords(t *testing.T) {
	first := func(m map[string]any, k string) map[string]any { return m[k].([]any)[0].(map[string]any) }
	cases := []struct {
		name    string
		edit    func(map[string]any)
		restamp bool
		want    string
	}{
		{"edited after stamping", func(m map[string]any) { m["episodes"] = json.Number("7") }, false, "stamp mismatch"},
		{"an unknown field", func(m map[string]any) { m["executed"] = true }, true, "malformed"},
		{"wrong schema", func(m map[string]any) { m["schema"] = "odys.self-telemetry.v2" }, true, "malformed"},
		{"a served-only field", func(m map[string]any) { m["file_sha256"] = strings.Repeat("0", 64) }, true, "malformed"},
		{"a data state outside the set", func(m map[string]any) { m["data_state"] = "SHADOW" }, true, "closed set"},
		{"no data state", func(m map[string]any) { m["data_state"] = "" }, true, "closed set"},
		{"a stage out of order", func(m map[string]any) { first(m, "stages")["stage"] = "report" }, true, "stage"},
		{"a missing stage", func(m map[string]any) { m["stages"] = m["stages"].([]any)[1:] }, true, "stages"},
		{"an unknown stream", func(m map[string]any) { first(m, "models")["stream"] = "svc-001" }, true, "model"},
		{"an unbounded label", func(m map[string]any) {
			first(m["governance"].(map[string]any), "verdicts")["reason"] = "pod/svc-001-7f9c {x}"
		}, true, "verdict"},
		{"a second label on a count", func(m map[string]any) {
			first(m["brain"].(map[string]any), "incidents")["reason"] = "x"
		}, true, "carries"},
		{"an empty data state on a record with episodes", func(m map[string]any) { m["data_state"] = "NONE" }, true, "empty"},
		{"a data state on a record with no episode", func(m map[string]any) { m["episodes"] = json.Number("0") }, true, "empty"},
		{"an inference-log subject over the limit", func(m map[string]any) {
			first(m, "inference_log")["subject"] = strings.Repeat("s", maxSelfInferenceSubject+1)
		}, true, "inference log"},
		{"an unknown conformance status", func(m map[string]any) {
			m["safety"].(map[string]any)["conformance"].(map[string]any)["status"] = "PROVEN"
		}, true, "conformance"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := LoadSelfTelemetry(rewrite(t, c.edit, c.restamp))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, err)
			}
		})
	}
}

// A collect that read no episode writes an explicit empty record: data
// state NONE, served as an empty state, never as REPLAY.
func TestSelfTelemetryEmptyRecordLoadsAsNone(t *testing.T) {
	dir := rewrite(t, func(m map[string]any) { m["data_state"] = "NONE"; m["episodes"] = json.Number("0") }, true)
	rec, state, err := LoadSelfTelemetry(dir)
	if err != nil || state != SelfTelemetryEmpty || rec.Episodes != 0 {
		t.Fatalf("state %q episodes %d: %v", state, rec.Episodes, err)
	}
}

func TestSelfTelemetrySubjectAtTheLimitLoads(t *testing.T) {
	dir := rewrite(t, func(m map[string]any) {
		m["inference_log"].([]any)[0].(map[string]any)["subject"] = strings.Repeat("s", maxSelfInferenceSubject)
	}, true)
	if _, _, err := LoadSelfTelemetry(dir); err != nil {
		t.Fatal(err)
	}
}

func TestSelfTelemetryRefusesAnOversizedOrMissingRecord(t *testing.T) {
	if _, _, err := LoadSelfTelemetry(t.TempDir()); err == nil {
		t.Fatal("a missing record loaded")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SELF-TELEMETRY.json"), bytes.Repeat([]byte(" "), maxSelfTelemetry+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadSelfTelemetry(dir); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized: %v", err)
	}
}
