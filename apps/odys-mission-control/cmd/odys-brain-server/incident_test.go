package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

var incidentFixture = filepath.Join(testkit.ModuleRoot(), "internal", "odysrec", "testdata", "incident-reports-test-fixture")

func incidentHandler(t *testing.T, reports string) (http.Handler, func(string) (int, []byte)) {
	t.Helper()
	td := filepath.Dir(odysTestdata)
	store, err := brainplane.Open(testkit.Bundle(t, synth.Default), true)
	if err != nil {
		t.Fatal(err)
	}
	set, err := odysrec.Load(odysrec.Options{RecordsDir: filepath.Join(odysTestdata, "rev2-synthetic"), ReplayIndexes: []string{p6Index},
		AllowSynthetic: true, GovernanceDir: filepath.Join(td, "governance", "rev2-synthetic")})
	if err != nil {
		t.Fatal(err)
	}
	reg := providers.Default()
	reg.ODYS = set
	store.SetProviders(reg)
	if reports != "" {
		ir, err := odysrec.LoadIncidentReports(reports)
		if err != nil {
			t.Fatal(err)
		}
		store.SetIncidentReports(&ir)
	}
	h := Handler(store, nil, httpx.DefaultLimits, testkit.Hosts)

	return h, func(route string) (int, []byte) { return testkit.Get(t, h, route, "") }
}

// TestIncidentReportRouteConforms: the incident report of a verified decision
// (the odysrec TEST FIXTURE, written by the real writer with a fake provider)
// is served in the decision's own data state, bound to it by seal, and
// conforms to openapi.yaml; without --incident-reports the route answers
// NOT_CONFIGURED; a decision without a report answers NO_INCIDENT_REPORT.
func TestIncidentReportRouteConforms(t *testing.T) {
	_, get := incidentHandler(t, "")
	code, b := get("/api/v1/brain/odys/incident-reports/dec-test-rev2-d0")
	testkit.ValidateSchema(t, "EnvODYSIncidentReport", b)
	if code != 200 || !strings.Contains(string(b), `"NOT_CONFIGURED"`) {
		t.Fatalf("unconfigured: %d %s", code, b)
	}
	h, get := incidentHandler(t, incidentFixture)
	for id, shown := range map[string]string{"dec-test-rev2-d0": "llm", "dec-test-rev2-d1": "template", "dec-test-rev2-d2": "template"} {
		code, b := get("/api/v1/brain/odys/incident-reports/" + id)
		if code != 200 {
			t.Fatalf("%s: %d %s", id, code, b)
		}
		testkit.ValidateSchema(t, "EnvODYSIncidentReport", b)
		var e odysEnv
		_ = json.Unmarshal(b, &e)
		var r providers.IncidentReport
		if err := json.Unmarshal(e.Data, &r); err != nil || e.State != "SYNTHETIC" || e.Source.Schema != "odys.incident-report.v1" ||
			e.Source.SHA256 != r.ContentSHA256 || r.Shown != shown || r.DecisionID != id {
			t.Fatalf("%s: %s %+v %s %v", id, e.State, e.Source, r.Shown, err)
		}
		d := getODYS(t, h, "/api/v1/brain/odys/decisions/"+id, "EnvODYSDecision")
		if d.Source.SHA256 != r.DecisionSHA256 {
			t.Fatalf("%s: the report is not bound to the served decision", id)
		}
	}
	if code, b := get("/api/v1/brain/odys/incident-reports/dec-unknown"); code != 404 {
		t.Fatalf("an unknown decision: %d %s", code, b)
	}
	if code, b := get("/api/v1/brain/odys/incident-reports/..%2Fx"); code != 400 && code != 404 {
		t.Fatalf("a bad id: %d %s", code, b)
	}
}

// TestIncidentReportIsServedOnlyForTheDecisionItWasWrittenFrom: a report whose
// decision hash is not the served decision's is not served (a replaced or
// regenerated decision keeps no stale report), nor is a decision without one.
func TestIncidentReportIsServedOnlyForTheDecisionItWasWrittenFrom(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(incidentFixture, "ep-5e0000045e5e5e5e5e5e", "d001", "INCIDENT-REPORT.json")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	m["decision_sha256"] = strings.Repeat("ab", 32)
	delete(m, "content_sha256")
	out, _ := json.Marshal(m)
	c, _ := odysrec.Canonical(out)
	sum := sha256.Sum256(c)
	m["content_sha256"] = hex.EncodeToString(sum[:])
	out, _ = json.Marshal(m)
	_ = os.MkdirAll(filepath.Join(dir, "ep-5e0000045e5e5e5e5e5e", "d001"), 0o700)
	if err := os.WriteFile(filepath.Join(dir, "ep-5e0000045e5e5e5e5e5e", "d001", "INCIDENT-REPORT.json"), out, 0o600); err != nil {
		t.Fatal(err)
	}
	_, get := incidentHandler(t, dir)
	code, b := get("/api/v1/brain/odys/incident-reports/dec-test-rev2-d1")
	testkit.ValidateSchema(t, "EnvODYSIncidentReport", b)
	if code != 200 || !strings.Contains(string(b), `"REPORT_NOT_BOUND_TO_DECISION"`) {
		t.Fatalf("an unbound report: %d %s", code, b)
	}
	code, b = get("/api/v1/brain/odys/incident-reports/dec-test-rev2-d0")
	testkit.ValidateSchema(t, "EnvODYSIncidentReport", b)
	if code != 200 || !strings.Contains(string(b), `"NO_INCIDENT_REPORT"`) {
		t.Fatalf("a decision without a report: %d %s", code, b)
	}
}

// TestIncidentReportsFlag: --incident-reports, else $ODYS_INCIDENT_REPORTS
// (what `./odys ui` exports for the post-seal directory it serves); a
// directory named by the environment that does not exist yet holds no
// reports; both are refused in release mode.
func TestIncidentReportsFlag(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string { return map[string]string{incidentReportsEnv: v}[k] }
	}
	if r, err := incidentReports("", false, env("")); err != nil || r != nil {
		t.Fatalf("unset: %v %v", r, err)
	}
	r, err := incidentReports("", false, env(incidentFixture))
	if err != nil || r == nil || len(r.Reports) != 3 {
		t.Fatalf("from the environment: %v %v", r, err)
	}
	r, err = incidentReports("", false, env(filepath.Join(t.TempDir(), "reports")))
	if err != nil || r == nil || len(r.Reports) != 0 {
		t.Fatalf("a directory not written yet: %v %v", r, err)
	}
	if _, err := incidentReports(filepath.Join(t.TempDir(), "missing"), false, env("")); err == nil {
		t.Fatal("a named directory that does not exist is an error")
	}
	if _, err := incidentReports(incidentFixture, true, env("")); err == nil {
		t.Fatal("refused in release mode")
	}
	if r, err := incidentReports("", true, env(incidentFixture)); err != nil || r != nil {
		t.Fatalf("the environment is not read in release mode: %v %v", r, err)
	}
}
