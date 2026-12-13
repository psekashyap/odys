package main

import (
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// stamped writes rec with its content stamp (common.stamp) to p and returns the stamp.
func stampedCard(t *testing.T, p string, rec map[string]any) string {
	t.Helper()
	raw, _ := json.Marshal(rec)
	c, err := odysrec.Canonical(raw)
	if err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(c)
	rec["content_sha256"] = hex.EncodeToString(s[:])
	writeJSON(t, p, rec)

	return rec["content_sha256"].(string)
}

// TestScorecardsServedToTheEvaluatorOnly: the evaluator's episode and campaign
// scorecards, bound to the episode of verified ODYS records, are served on the
// evaluator route behind the session with the contract's shape; --scorecards
// needs --odys-records.
func TestScorecardsServedToTheEvaluatorOnly(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	keyFile := filepath.Join(t.TempDir(), "k")
	if err := authz.NewKeyFile(keyFile); err != nil {
		t.Fatal(err)
	}
	keys, _ := authz.LoadKey(keyFile)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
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
	code, b := testkit.Get(t, h, "/api/v1/evaluator/odys/scorecards", tok)
	if code != 200 || !strings.Contains(string(b), `"NOT_CONFIGURED"`) {
		t.Fatalf("unconfigured: %d %s", code, b)
	}
	testkit.ValidateSchema(t, "EnvODYSScorecards", b)

	const ep = "ep-5e0000045e5e5e5e5e5e" // the episode of the synthetic-incident records
	runDir := filepath.Join(t.TempDir(), "run")
	if err := os.MkdirAll(filepath.Join(runDir, ep, "eval-seq"), 0o700); err != nil {
		t.Fatal(err)
	}
	// the sealed intake the evaluator writes beside the scorecard
	ip := filepath.Join(runDir, ep, filepath.FromSlash(evalplane.IntakeFile))
	isha := stampedCard(t, ip, map[string]any{"schema": evalplane.IntakeSchema, "episode_id": ep, "decisions": []any{}})
	iraw, _ := os.ReadFile(ip)
	ifile := sha256.Sum256(iraw)
	sha := stampedCard(t, filepath.Join(runDir, ep, evalplane.EpisodeScorecardFile), map[string]any{
		"schema": evalplane.EpisodeScorecardSchema, "episode_id": ep, "scenario": "SYNTHETIC-F06", "verdict": "PARTIAL",
		"reasons": []string{"DECISION_PARTIAL"}, "evaluation_mode": "RETROSPECTIVE", "blinding": "NON_BLIND",
		"sealed_before_truth": true, "decisions": 3, "data_state": "SYNTHETIC", "intake_sha256": isha,
		"records": map[string]any{"intake": map[string]any{"path": evalplane.IntakeFile, "content_sha256": isha,
			"file_sha256": hex.EncodeToString(ifile[:])}}})
	stampedCard(t, filepath.Join(runDir, evalplane.CampaignScorecardFile), map[string]any{
		"schema": evalplane.CampaignScorecardSchema, "episodes": 1, "evaluable": 1, "verdicts": map[string]int{"PARTIAL": 1},
		"pass_rate": 0, "unreadable_scorecards": []string{},
		"episodes_detail": []map[string]any{{"path": ep + "/SCORECARD.json", "episode_id": ep, "scorecard_sha256": sha}}})
	set, err := odysrec.Load(odysrec.Options{RecordsDir: filepath.Join(odysTestdata, "synthetic-incident"), ReplayIndexes: []string{p6Index}, AllowSynthetic: true})
	if err != nil {
		t.Fatal(err)
	}
	sc, err := evalplane.LoadScorecards(filepath.Dir(runDir), set.EpisodeState)
	if err != nil {
		t.Fatal(err)
	}
	eval.SetScorecardFiles(sc)
	if code, _ := testkit.Get(t, h, "/api/v1/evaluator/odys/scorecards", ""); code != 401 {
		t.Fatalf("unauthenticated: %d", code)
	}
	code, b = testkit.Get(t, h, "/api/v1/evaluator/odys/scorecards", tok)
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	testkit.ValidateSchema(t, "EnvODYSScorecards", b)
	var env struct {
		State string                 `json:"state"`
		Data  evalplane.ScorecardSet `json:"data"`
	}
	_ = json.Unmarshal(b, &env)
	if env.State != "SYNTHETIC" || len(env.Data.Episodes) != 1 || len(env.Data.Campaigns) != 1 || len(env.Data.Refusals) != 0 ||
		env.Data.Episodes[0].Verdict != "PARTIAL" || env.Data.Campaigns[0].Verdicts["PARTIAL"] != 1 {
		t.Fatalf("%s %+v", env.State, env.Data)
	}
	// a Brain-plane session never reads it
	btok, _ := keys.Mint(authz.RoleBrainViewer, "test", time.Hour, now)
	if code, _ := testkit.Get(t, h, "/api/v1/evaluator/odys/scorecards", btok); code == 200 {
		t.Fatalf("a Brain-viewer session read the scorecards: %d", code)
	}
	if err := run([]string{"serve", "--bundle", t.TempDir(), "--key-file", "k", "--scorecards", t.TempDir()}, os.Stdout, os.Stderr); err == nil || !strings.Contains(err.Error(), "--odys-records") {
		t.Fatalf("--scorecards alone accepted: %v", err)
	}
}
