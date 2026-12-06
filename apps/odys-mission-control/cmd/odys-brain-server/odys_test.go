package main

import (
	"bytes"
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

// odysCanary is the evaluator-only token planted in
// internal/odysrec/testdata/records/invalid.
const odysCanary = "ODYS-CANARY-EVAL-7f3a91c2"

var (
	odysTestdata = filepath.Join(testkit.ModuleRoot(), "internal", "odysrec", "testdata", "records")
	p6Index      = filepath.Join(testkit.RepoRoot(), "factory", "tests", "fixtures", "brainview_episodes", "PROVENANCE.json")
	examplesDir  = filepath.Join(testkit.RepoRoot(), "contracts", "examples")
)

// recordsDir merges record directories into one temp dir (prefixing each
// file with its source directory's name).
func recordsDir(t *testing.T, dirs ...string) string {
	t.Helper()
	out := t.TempDir()
	for _, d := range dirs {
		files, _ := filepath.Glob(filepath.Join(d, "*.json"))
		for _, f := range files {
			if filepath.Base(f) == "build_examples.py" {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(out, filepath.Base(d)+"-"+filepath.Base(f)), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	return out
}

func odysHandler(t *testing.T, bundle synth.Options, o odysrec.Options) http.Handler {
	t.Helper()
	store, err := brainplane.Open(testkit.Bundle(t, bundle), true)
	if err != nil {
		t.Fatal(err)
	}
	set, err := odysrec.Load(o)
	if err != nil {
		t.Fatal(err)
	}
	reg := providers.Default()
	reg.ODYS = set
	store.SetProviders(reg)

	return Handler(store, nil, httpx.DefaultLimits, testkit.Hosts)
}

type odysEnv struct {
	State      string `json:"state"`
	ReasonCode string `json:"reason_code"`
	Source     struct {
		Kind   string `json:"kind"`
		Schema string `json:"schema"`
		SHA256 string `json:"sha256"`
	} `json:"source"`
	Data json.RawMessage `json:"data"`
}

func getODYS(t *testing.T, h http.Handler, route, schema string) odysEnv {
	t.Helper()
	code, b := testkit.Get(t, h, route, "")
	if code != 200 {
		t.Fatalf("%s: %d %s", route, code, b)
	}
	testkit.ValidateSchema(t, schema, b)
	var e odysEnv
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatal(err)
	}

	return e
}

// TestODYSRoutesServeLabelledRecords: the contract examples and the bound
// test records are served SYNTHETIC, the P6 BrainViews in the state their
// index declares (REPLAY for reduced sealed views, SYNTHETIC for generated
// ones), the six streams SHADOW over their source, all conforming to
// openapi.yaml.
func TestODYSRoutesServeLabelledRecords(t *testing.T) {
	h := odysHandler(t, synth.Default, odysrec.Options{RecordsDir: recordsDir(t, examplesDir, filepath.Join(odysTestdata, "bound-synthetic")),
		ReplayIndexes: []string{p6Index}, AllowSynthetic: true})
	ix := getODYS(t, h, "/api/v1/brain/odys/index", "EnvODYSIndex")
	var index providers.RecordIndex
	_ = json.Unmarshal(ix.Data, &index)
	if ix.State != "SYNTHETIC" || ix.Source.Kind != "SYNTHETIC_FIXTURE" || len(index.Records) != 12 || len(index.Refusals) != 0 || len(index.BrainViews) != 2 {
		t.Fatalf("index %s %s records %d refusals %+v views %d", ix.State, ix.Source.Kind, len(index.Records), index.Refusals, len(index.BrainViews))
	}
	rp := getODYS(t, h, "/api/v1/brain/odys/replays", "EnvODYSReplays")
	if st, kind := p6Declared(t); rp.State != st || rp.Source.Kind != kind || rp.Source.Schema != "arena.brainview.v1" {
		t.Fatalf("replays %+v", rp)
	}
	ds := getODYS(t, h, "/api/v1/brain/odys/decisions", "EnvODYSDecisions")
	var sums []providers.DecisionSummary
	_ = json.Unmarshal(ds.Data, &sums)
	if ds.State != "SYNTHETIC" || len(sums) != 2 {
		t.Fatalf("decisions %s %d", ds.State, len(sums))
	}
	for _, s := range sums {
		d := getODYS(t, h, "/api/v1/brain/odys/decisions/"+s.DecisionID, "EnvODYSDecision")
		var v providers.DecisionView
		_ = json.Unmarshal(d.Data, &v)
		if d.State != "SYNTHETIC" || v.Summary.DecisionID != s.DecisionID || v.Trace.Status != "BOUND" || d.Source.SHA256 != s.ContentSHA256 {
			t.Errorf("%s: %s %+v", s.DecisionID, d.State, v.Trace.Status)
		}
		var rec map[string]any
		if err := json.Unmarshal(v.Record, &rec); err != nil || rec["schema"] != "odys.decision.v2" {
			t.Errorf("%s: record %v", s.DecisionID, err)
		}
	}
	ob := getODYS(t, h, "/api/v1/brain/odys/observability", "EnvODYSObservability")
	var o providers.Observability
	_ = json.Unmarshal(ob.Data, &o)
	if ob.State != "SYNTHETIC" || len(o.Streams) != 6 || o.Disagreement.Status != "COMPUTED" {
		t.Fatalf("observability %s %+v", ob.State, o.Disagreement)
	}
	for _, p := range []string{"/api/v1/brain/odys/decisions/nope", "/api/v1/brain/odys/decisions/..%2f"} {
		if code, b := testkit.Get(t, h, p, ""); code != 404 && code != 400 {
			t.Errorf("%s: %d %s", p, code, b)
		}
	}
}

// TestODYSReplayState: records that bind to REPLAY P6 BrainViews (an index
// of the genuine sealed shape) are REPLAY; a decision view citing a SHADOW
// score is SHADOW; the stream view is SHADOW.
func TestODYSReplayState(t *testing.T) {
	h := odysHandler(t, synth.Default, odysrec.Options{RecordsDir: filepath.Join(odysTestdata, "bound-replay"), ReplayIndexes: []string{p6ReplayIndex(t)}})
	if e := getODYS(t, h, "/api/v1/brain/odys/decisions", "EnvODYSDecisions"); e.State != "REPLAY" || e.Source.Kind != "SEALED_RECORD" {
		t.Errorf("decisions %s %s", e.State, e.Source.Kind)
	}
	if e := getODYS(t, h, "/api/v1/brain/odys/decisions/dec-test-bound-replay-0001", "EnvODYSDecision"); e.State != "SHADOW" {
		t.Errorf("decision %s", e.State)
	}
	if e := getODYS(t, h, "/api/v1/brain/odys/observability", "EnvODYSObservability"); e.State != "SHADOW" {
		t.Errorf("observability %s", e.State)
	}
	if e := getODYS(t, h, "/api/v1/brain/odys/index", "EnvODYSIndex"); e.State != "SHADOW" {
		t.Errorf("index %s", e.State)
	}
}

// TestODYSNotConfigured: without a source every ODYS route is value-free.
func TestODYSNotConfigured(t *testing.T) {
	h := open(t, synth.Default)
	for _, c := range brainplane.ODYSRoutes {
		code, b := testkit.Get(t, h, "/api/v1/brain/"+c.Route, "")
		if code != 200 || !strings.Contains(string(b), `"UNAVAILABLE"`) || !strings.Contains(string(b), providers.ReasonNotConfigured) {
			t.Errorf("%s: %d %s", c.Route, code, b)
		}
		testkit.ValidateSchema(t, "EnvValueFree", b)
	}
	code, b := testkit.Get(t, h, "/api/v1/brain/odys/decisions/dec-x", "")
	if code != 200 || !strings.Contains(string(b), `"UNAVAILABLE"`) {
		t.Errorf("decision: %d %s", code, b)
	}
}

// TestODYSCanaryNeverReachesBrain: over the canary bundle, with an
// evaluator record carrying a planted token in the records directory,
// no ODYS or bundle route answers any evaluator-only token.
func TestODYSCanaryNeverReachesBrain(t *testing.T) {
	h := odysHandler(t, synth.CanaryOptions, odysrec.Options{
		RecordsDir:    recordsDir(t, filepath.Join(odysTestdata, "invalid"), filepath.Join(odysTestdata, "bound-synthetic")),
		ReplayIndexes: []string{p6Index}, AllowSynthetic: true})
	var corpus bytes.Buffer
	for _, c := range brainplane.ODYSRoutes {
		_, b := testkit.Get(t, h, "/api/v1/brain/"+c.Route, "")
		corpus.Write(b)
	}
	_, b := testkit.Get(t, h, "/api/v1/brain/odys/decisions/dec-test-bound-synthetic-0001", "")
	corpus.Write(b)
	if !strings.Contains(corpus.String(), "EVALUATOR_RECORD_REFUSED") {
		t.Fatal("the planted evaluator record was not refused visibly")
	}
	if hits := testkit.ScanLeaks(corpus.Bytes(), append(synth.CanaryTokens(), odysCanary)); len(hits) > 0 {
		t.Fatalf("evaluator-only tokens reached the Brain plane: %v", hits)
	}
	// the scan works: the planted file does carry the token
	planted, _ := filepath.Glob(filepath.Join(odysTestdata, "invalid", "*evaluation.json"))
	raw, _ := os.ReadFile(planted[0])
	if len(testkit.ScanLeaks(raw, []string{odysCanary})) == 0 {
		t.Fatal("sentinel: the planted token is not in the fixture")
	}
}

// TestBrainServerHasNoEvaluationFlag: evaluation records cannot be given
// to the Brain server, and ODYS flags are refused in release mode.
func TestBrainServerHasNoEvaluationFlag(t *testing.T) {
	var stderr bytes.Buffer
	err := run([]string{"--bundle", testkit.Bundle(t, synth.Default), "--allow-synthetic", "--eval-records", t.TempDir()}, &stderr)
	if err == nil || !strings.Contains(stderr.String()+err.Error(), "eval-records") {
		t.Fatalf("--eval-records accepted: %v %s", err, stderr.String())
	}
	var f odysrec.Flags
	f.Indexes = []string{p6Index}
	if _, err := f.Load(true, false); err != odysrec.ErrReleaseMode {
		t.Fatalf("release mode: %v", err)
	}
}

// TestODYSRevision2Routes: the revision-2 records (a three-decision
// sequence, bound scores, governance) are served SYNTHETIC over the P6
// views, every answer conforms to openapi.yaml, the rollback is REFUSED with
// APPROVAL_REQUIRED, and the replayed world is in its view's declared state.
func TestODYSRevision2Routes(t *testing.T) {
	td := filepath.Dir(odysTestdata)
	h := odysHandler(t, synth.Default, odysrec.Options{RecordsDir: filepath.Join(odysTestdata, "synthetic-incident"), ReplayIndexes: []string{p6Index},
		AllowSynthetic: true, GovernanceDir: filepath.Join(td, "governance", "synthetic-incident")})
	sq := getODYS(t, h, "/api/v1/brain/odys/sequences", "EnvODYSSequences")
	var sums []providers.SequenceSummary
	_ = json.Unmarshal(sq.Data, &sums)
	if sq.State != "SYNTHETIC" || len(sums) != 1 || sums[0].Binding != "BOUND" {
		t.Fatalf("sequences %s %+v", sq.State, sums)
	}
	s := getODYS(t, h, "/api/v1/brain/odys/sequences/"+sums[0].SequenceID, "EnvODYSSequence")
	var v providers.SequenceView
	_ = json.Unmarshal(s.Data, &v)
	if len(v.Steps) != 3 || s.Source.SHA256 != sums[0].ContentSHA256 {
		t.Fatalf("sequence %+v", v.Summary)
	}
	for _, st := range v.Steps {
		d := getODYS(t, h, "/api/v1/brain/odys/decisions/"+st.DecisionID, "EnvODYSDecision")
		var dv providers.DecisionView
		_ = json.Unmarshal(d.Data, &dv)
		if dv.Admission.Status != "EVALUATED" || dv.Revision2.SequenceID != sums[0].SequenceID {
			t.Errorf("%s: %+v %+v", st.DecisionID, dv.Admission.Status, dv.Revision2)
		}
	}
	g := getODYS(t, h, "/api/v1/brain/odys/governance", "EnvODYSGovernance")
	if !strings.Contains(string(g.Data), `"approval_required":true`) || !strings.Contains(string(g.Data), "APPROVAL_REQUIRED") {
		t.Fatalf("governance %s", g.Data)
	}
	w := getODYS(t, h, "/api/v1/brain/odys/replays/ep-5e0000045e5e5e5e5e5e/world", "EnvODYSWorld")
	if st, _ := p6Declared(t); w.State != st || w.Source.Schema != "arena.brainview.v1" {
		t.Fatalf("world %s %s", w.State, w.Source.Schema)
	}
	getODYS(t, h, "/api/v1/brain/odys/observability", "EnvODYSObservability")
	getODYS(t, h, "/api/v1/brain/odys/index", "EnvODYSIndex")
	for _, p := range []string{"/api/v1/brain/odys/sequences/nope", "/api/v1/brain/odys/replays/ep-00000000000000000000/world", "/api/v1/brain/odys/replays/x/world"} {
		if code, b := testkit.Get(t, h, p, ""); code != 404 && code != 400 {
			t.Errorf("%s: %d %s", p, code, b)
		}
	}
	// no evaluation canary ever reaches the Brain plane
	var corpus bytes.Buffer
	for _, c := range brainplane.ODYSRoutes {
		_, b := testkit.Get(t, h, "/api/v1/brain/"+c.Route, "")
		corpus.Write(b)
	}
	if hits := testkit.ScanLeaks(corpus.Bytes(), []string{"ODYS-CANARY-VERDICT-7d1e", "odys_canary_measure_7d1e"}); len(hits) > 0 {
		t.Fatalf("evaluator-only tokens reached the Brain plane: %v", hits)
	}
}
