package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

var (
	odysTestdata = filepath.Join(testkit.ModuleRoot(), "internal", "odysrec", "testdata", "records")
	p6Index      = filepath.Join(testkit.RepoRoot(), "factory", "tests", "fixtures", "brainview_episodes", "PROVENANCE.json")
)

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestDecisionEvaluationsServedOnlyBesideTheirDecision: the evaluator
// server serves file-based odys.decision.evaluation.v1 records bound to a
// verified decision (with its data state), refuses unbound and malformed
// ones, and still serves the ODYS Brain-plane routes to an evaluator only.
func TestDecisionEvaluationsServedOnlyBesideTheirDecision(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	keyFile := filepath.Join(t.TempDir(), "k")
	if err := authz.NewKeyFile(keyFile); err != nil {
		t.Fatal(err)
	}
	keys, _ := authz.LoadKey(keyFile)
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	brain, err := brainplane.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	eval, err := evalplane.Open(evalplane.Options{BundleDir: dir, AllowSynthetic: true, Keys: keys, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	set, err := odysrec.Load(odysrec.Options{RecordsDir: filepath.Join(odysTestdata, "bound-synthetic"), ReplayIndexes: []string{p6Index}, AllowSynthetic: true})
	if err != nil {
		t.Fatal(err)
	}
	reg := providers.Default()
	reg.ODYS = set
	brain.SetProviders(reg)
	var dec struct {
		Seal struct {
			ContentSHA256 string `json:"content_sha256"`
		} `json:"seal"`
	}
	raw, _ := os.ReadFile(filepath.Join(odysTestdata, "bound-synthetic", "decision.json"))
	_ = json.Unmarshal(raw, &dec)
	evDir := t.TempDir()
	good := map[string]any{"subject_sha256": dec.Seal.ContentSHA256, "truth_seal": "sha256:" + strings.Repeat("ab", 32), "verdict": "BLIND:PASS",
		"measures": []map[string]any{{"name": "detected", "value": 1.0}, {"name": "detection_delay_s", "value": 15}}, "evaluator_tool_sha256": strings.Repeat("cd", 32)}
	writeJSON(t, filepath.Join(evDir, "good.json"), good)
	unbound := map[string]any{}
	for k, v := range good {
		unbound[k] = v
	}
	unbound["subject_sha256"] = strings.Repeat("0", 64)
	writeJSON(t, filepath.Join(evDir, "unbound.json"), unbound)
	extra := map[string]any{"extra": true}
	for k, v := range good {
		extra[k] = v
	}
	writeJSON(t, filepath.Join(evDir, "extra.json"), extra)
	_ = os.WriteFile(filepath.Join(evDir, "dup.json"), []byte(`{"subject_sha256":"x","subject_sha256":"y"}`), 0o600)
	files, err := evalplane.LoadEvaluations(evDir, set.DecisionSeal)
	if err != nil {
		t.Fatal(err)
	}
	eval.SetEvaluationFiles(files)
	tok, _ := keys.Mint(authz.RoleEvaluator, "test", time.Hour, now)
	h := Handler(brain, eval, keys, nil, httpx.DefaultLimits, httpx.OriginPolicy{}, testkit.Hosts, clock)

	if code, _ := testkit.Get(t, h, "/api/v1/evaluator/decision-evaluations", ""); code != 401 {
		t.Fatalf("unauthenticated: %d", code)
	}
	code, b := testkit.Get(t, h, "/api/v1/evaluator/decision-evaluations", tok)
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	testkit.ValidateSchema(t, "EnvEvaluatorCapability", b)
	var env struct {
		State string                  `json:"state"`
		Data  evalplane.EvaluationSet `json:"data"`
	}
	_ = json.Unmarshal(b, &env)
	if env.State != "SYNTHETIC" || len(env.Data.Evaluations) != 1 || env.Data.Evaluations[0].SubjectDecision != "dec-test-bound-synthetic-0001" {
		t.Fatalf("%s %+v", env.State, env.Data.Evaluations)
	}
	codes := map[string]string{}
	for _, r := range env.Data.Refusals {
		codes[r.File] = r.Code
	}
	if codes["unbound.json"] != evalplane.EvalCodeSubjectMissing || codes["extra.json"] != evalplane.EvalCodeMalformed || codes["dup.json"] != evalplane.EvalCodeMalformed {
		t.Fatalf("refusals %v", codes)
	}
	// the other evaluation kinds keep their value-free contract state
	code, b = testkit.Get(t, h, "/api/v1/evaluator/rca-evaluations", tok)
	if code != 200 || !strings.Contains(string(b), `"NOT_IMPLEMENTED"`) {
		t.Fatalf("rca: %d %s", code, b)
	}
	// the ODYS Brain-plane routes are served here, behind the session
	if code, _ := testkit.Get(t, h, "/api/v1/brain/odys/decisions", ""); code != 401 {
		t.Fatalf("brain odys unauthenticated: %d", code)
	}
	code, b = testkit.Get(t, h, "/api/v1/brain/odys/decisions/dec-test-bound-synthetic-0001", tok)
	if code != 200 || !strings.Contains(string(b), `"state":"SYNTHETIC"`) {
		t.Fatalf("brain odys: %d %.200s", code, b)
	}
	testkit.ValidateSchema(t, "EnvODYSDecision", b)
}

// TestEvalRecordsNeedODYSRecords: --eval-records alone is refused.
func TestEvalRecordsNeedODYSRecords(t *testing.T) {
	err := run([]string{"serve", "--bundle", t.TempDir(), "--key-file", "k", "--eval-records", t.TempDir()}, os.Stdout, os.Stderr)
	if err == nil || !strings.Contains(err.Error(), "--odys-records") {
		t.Fatalf("%v", err)
	}
}

// TestScienceRecordsServedToTheEvaluatorOnly: Q1/Q2 step records bound to the
// episode of verified ODYS records are served on the evaluator route, behind
// the session, with that episode's data state and the contract's shape;
// --science-records needs --odys-records.
func TestScienceRecordsServedToTheEvaluatorOnly(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	keyFile := filepath.Join(t.TempDir(), "k")
	if err := authz.NewKeyFile(keyFile); err != nil {
		t.Fatal(err)
	}
	keys, _ := authz.LoadKey(keyFile)
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	brain, err := brainplane.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	eval, err := evalplane.Open(evalplane.Options{BundleDir: dir, AllowSynthetic: true, Keys: keys, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(brain, eval, keys, nil, httpx.DefaultLimits, httpx.OriginPolicy{}, testkit.Hosts, clock)
	tok, _ := keys.Mint(authz.RoleEvaluator, "test", time.Hour, now)
	// not configured: value-free
	code, b := testkit.Get(t, h, "/api/v1/evaluator/odys/science", tok)
	if code != 200 || !strings.Contains(string(b), `"NOT_CONFIGURED"`) {
		t.Fatalf("unconfigured: %d %s", code, b)
	}
	testkit.ValidateSchema(t, "EnvODYSScience", b)
	set, err := odysrec.Load(odysrec.Options{RecordsDir: filepath.Join(odysTestdata, "synthetic-incident"), ReplayIndexes: []string{p6Index}, AllowSynthetic: true})
	if err != nil {
		t.Fatal(err)
	}
	sc, err := evalplane.LoadScience(filepath.Join(testkit.ModuleRoot(), "internal", "odysrec", "testdata", "science", "synthetic-incident"), set.EpisodeState)
	if err != nil {
		t.Fatal(err)
	}
	eval.SetScienceFiles(sc)
	if code, _ := testkit.Get(t, h, "/api/v1/evaluator/odys/science", ""); code != 401 {
		t.Fatalf("unauthenticated: %d", code)
	}
	code, b = testkit.Get(t, h, "/api/v1/evaluator/odys/science", tok)
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	testkit.ValidateSchema(t, "EnvODYSScience", b)
	var env struct {
		State string               `json:"state"`
		Data  evalplane.ScienceSet `json:"data"`
	}
	_ = json.Unmarshal(b, &env)
	if env.State != "SYNTHETIC" || len(env.Data.Steps) != 1 || len(env.Data.Steps[0].Episodes) != 1 || env.Data.Steps[0].Episodes[0].Qualified {
		t.Fatalf("%s %+v %+v", env.State, env.Data.Steps, env.Data.Refusals)
	}
	if err := run([]string{"serve", "--bundle", t.TempDir(), "--key-file", "k", "--science-records", t.TempDir()}, os.Stdout, os.Stderr); err == nil || !strings.Contains(err.Error(), "--odys-records") {
		t.Fatalf("--science-records alone accepted: %v", err)
	}
}
