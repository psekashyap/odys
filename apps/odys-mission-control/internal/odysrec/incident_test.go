package odysrec

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The fixture is a TEST FIXTURE made by testdata/gen_incident_reports.py with
// the real writer (apps/odys-reports/incident_report.py) and a fake provider
// over the SYNTHETIC revision-2 records: decision 0 shows the fake narrator's
// grounded text, decision 1 the template after its text was rejected,
// decision 2 the template after the provider failed.
const incidentFixture = "testdata/incident-reports-test-fixture"
const incidentEp = "ep-5e0000045e5e5e5e5e5e"

func copyIncident(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.Walk(incidentFixture, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(incidentFixture, p)
		if fi.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func editIncident(t *testing.T, dir string, d int, edit func(map[string]any), restamp bool) {
	t.Helper()
	p := filepath.Join(dir, incidentEp, []string{"d000", "d001", "d002"}[d], "INCIDENT-REPORT.json")
	raw, _ := os.ReadFile(p)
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
	if err := os.WriteFile(p, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestIncidentReportsLoadTheWritersRecords(t *testing.T) {
	set, err := LoadIncidentReports(incidentFixture)
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Reports) != 3 || len(set.Refusals) != 0 {
		t.Fatalf("reports %d refusals %+v", len(set.Reports), set.Refusals)
	}
	r0, r1, r2 := set.Reports["dec-test-0"], set.Reports["dec-test-1"], set.Reports["dec-test-2"]
	if r0.Shown != "llm" || r0.Badge != "Written by anthropic claude-sonnet-5-5 from ODYS evidence" || r0.LLM.Status != "ACCEPTED" ||
		r0.Grounding.Passed == nil || !*r0.Grounding.Passed || r0.Markdown == r0.TemplateMarkdown {
		t.Fatalf("d0 %+v %+v", r0.LLM, r0.Grounding)
	}
	if r1.Shown != "template" || r1.Badge != "Template report" || r1.LLM.Status != "REJECTED" || r1.Markdown != r1.TemplateMarkdown ||
		len(r1.Grounding.Problems) == 0 || len(r1.Grounding.Failures) != len(r1.Grounding.Problems) {
		t.Fatalf("d1 %+v %+v", r1.LLM, r1.Grounding)
	}
	if f := r1.Grounding.Failures[0]; f.Section == nil || f.Sentence == nil || f.Rule == "" || f.Token == nil {
		t.Fatalf("d1 failure %+v: the section, sentence, rule and offending word are recorded", f)
	}
	if len(r0.Grounding.Failures) != 0 || r0.Grounding.Failures == nil {
		t.Fatalf("d0 failures %+v", r0.Grounding.Failures)
	}
	if r2.Shown != "template" || r2.LLM.Status != "FAILED" || r2.LLM.CostEstimateUSD != nil {
		t.Fatalf("d2 %+v", r2.LLM)
	}
	if len(r0.Citations) == 0 || r0.Citations[0].ID != "ev-1" || !hex64.MatchString(r0.DecisionSHA256) {
		t.Fatalf("d0 citations %+v", r0.Citations)
	}
}

func TestIncidentReportsRefuseForgedOrInconsistentRecords(t *testing.T) {
	cases := []struct {
		name    string
		d       int
		edit    func(map[string]any)
		restamp bool
		want    string
	}{
		{"edited after stamping", 0, func(m map[string]any) { m["markdown"] = "## Summary\n\nsvc-001 is fine." }, false, "STAMP_MISMATCH"},
		{"an unknown field", 0, func(m map[string]any) { m["html"] = "<b>x</b>" }, true, "RECORD_MALFORMED"},
		{"wrong schema", 0, func(m map[string]any) { m["schema"] = "odys.incident-report.v2" }, true, "RECORD_MALFORMED"},
		{"llm text shown without passing grounding", 0, func(m map[string]any) { sub(m, "grounding")["passed"] = false }, true, "RECORD_INCONSISTENT"},
		{"llm text shown as not accepted", 0, func(m map[string]any) { sub(m, "llm")["status"] = "REJECTED" }, true, "RECORD_INCONSISTENT"},
		{"a badge naming another model", 0, func(m map[string]any) { m["badge"] = "Written by anthropic claude-opus-5-5 from ODYS evidence" }, true, "RECORD_INCONSISTENT"},
		{"a template badge on llm text", 0, func(m map[string]any) { m["badge"] = "Template report" }, true, "RECORD_INCONSISTENT"},
		{"a template report that is not the template", 1, func(m map[string]any) { m["markdown"] = "## Summary\n\nrewritten" }, true, "RECORD_INCONSISTENT"},
		{"a template report with an llm badge", 1, func(m map[string]any) { m["badge"] = "Written by anthropic claude-sonnet-5-5 from ODYS evidence" }, true, "RECORD_INCONSISTENT"},
		{"an unknown shown value", 1, func(m map[string]any) { m["shown"] = "html" }, true, "RECORD_INCONSISTENT"},
		{"another episode", 1, func(m map[string]any) { m["episode_ref"] = "ep-0000000000000000000a" }, true, "RECORD_INCONSISTENT"},
		{"another decision index", 1, func(m map[string]any) { m["decision_index"] = json.Number("2") }, true, "RECORD_INCONSISTENT"},
		{"a decision hash that is not one", 1, func(m map[string]any) { m["decision_sha256"] = "abc" }, true, "RECORD_INCONSISTENT"},
		{"a decision id no route takes", 1, func(m map[string]any) { m["decision_id"] = "../d1" }, true, "RECORD_INCONSISTENT"},
		{"a citation id no route takes", 1, func(m map[string]any) {
			m["citations"].([]any)[0].(map[string]any)["id"] = "javascript:alert(1)"
		}, true, "RECORD_INCONSISTENT"},
		{"a second report of one decision", 2, func(m map[string]any) { m["decision_id"] = "dec-test-1" }, true, "DUPLICATE_DECISION"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := copyIncident(t)
			editIncident(t, dir, c.d, c.edit, c.restamp)
			set, err := LoadIncidentReports(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(set.Refusals) != 1 || set.Refusals[0].Code != c.want || len(set.Reports) != 2 {
				t.Fatalf("want one %s refusal and 2 reports: %+v (%d reports)", c.want, set.Refusals, len(set.Reports))
			}
			if strings.Contains(set.Refusals[0].Path, dir) || !strings.HasPrefix(set.Refusals[0].Path, incidentEp+"/") {
				t.Fatalf("a refusal names the record relative to the directory: %s", set.Refusals[0].Path)
			}
		})
	}
}

func TestIncidentReportsReadOnlyTheirOwnFiles(t *testing.T) {
	dir := copyIncident(t)
	d1 := filepath.Join(dir, incidentEp, "d001", "INCIDENT-REPORT.json")
	if err := os.Remove(d1); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, incidentEp, "d000", "INCIDENT-REPORT.json"), d1); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, incidentEp, "d009"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(dir, "..not-an-episode", "d000"), 0o700)
	set, err := LoadIncidentReports(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Reports) != 2 || len(set.Refusals) != 1 || set.Refusals[0].Code != "RECORD_UNREADABLE" {
		t.Fatalf("%d %+v", len(set.Reports), set.Refusals)
	}
	if _, err := LoadIncidentReports(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing directory is an error")
	}
}
