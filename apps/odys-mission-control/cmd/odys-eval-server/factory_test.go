package main

import (
	"bytes"
	"encoding/json"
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

// TestFactoryEpisodeEvaluatorReader: the evaluator server reads the
// FACTORY_V2_EPISODE evaluator partition (internal/factoryeval) and maps it
// to the Evaluator panels; Q01 and DQ stay UNAVAILABLE with a reason; the
// evaluator routes need a session; the authenticated evaluator origin holds
// the evaluator canaries (positive control of test 2 and of the browser
// scan) while its Brain routes hold none.
func TestFactoryEpisodeEvaluatorReader(t *testing.T) {
	src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{})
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
	// without the bundle's records, the independent evaluator's evaluation is refused
	if _, err := evalplane.Open(evalplane.Options{BundleDir: dir, AllowSynthetic: true, Keys: keys, Now: clock}); err == nil {
		t.Fatal("a sequence evaluation was served without its verified sequence")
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
	ep := brain.Manifest().Episodes[0]
	get := func(p, cookie string) (int, []byte) { return testkit.Get(t, h, p, cookie) }
	if code, _ := get("/api/v1/evaluator/episodes/"+ep+"/factory", ""); code != 401 {
		t.Fatalf("factory route without a session: %d", code)
	}
	var corpus bytes.Buffer
	for route, want := range map[string]string{
		"/factory": `"state":"SYNTHETIC"`, "/q01": evalplane.ReasonDay9Construct, "/dq": evalplane.ReasonDay9Construct,
		"/truth": evalplane.ReasonFactoryTruthRoute, "/phases": `"schema":"odys.eval.phases.v1"`, "/guard": `"schema":"odys.eval.guard.v1"`,
		"/metrics": evalplane.ReasonNotExported, "/world": `"services"`,
	} {
		code, b := get("/api/v1/evaluator/episodes/"+ep+route, tok)
		if code != 200 || !strings.Contains(string(b), want) {
			t.Errorf("%s: %d %.300s, want %q", route, code, b, want)
		}
		corpus.Write(b)
	}
	_, b := get("/api/v1/evaluator/episodes/"+ep+"/factory", tok)
	var env struct {
		Data evalplane.FactoryEpisodeView `json:"data"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	v := env.Data
	switch {
	case v.ArenaEpisodeID != src.EpisodeID || len(v.Faults) != 1 || v.Faults[0].ActuatorID != testkit.FactoryCanaryActuator || v.Faults[0].FamilyCode != testkit.FactoryCanaryFamily:
		t.Errorf("truth mapping: %+v", v.Faults)
	case v.Faults[0].AppliedS == nil || v.Faults[0].RemovedS == nil || v.Faults[0].Effect == nil:
		t.Errorf("fault timing: %+v", v.Faults[0])
	case v.TrainingEligibility != "NOT_ASSESSED" || v.Q01 != evalplane.ReasonDay9Construct || v.DataLabel != "SYNTHETIC TEST FIXTURE":
		t.Errorf("eligibility/labels: %s %s %s", v.TrainingEligibility, v.Q01, v.DataLabel)
	case v.SequenceEvaluation == nil || v.SequenceEvaluation.SequenceBinding != "BOUND" || v.SequenceEvaluation.DecisionsBound != v.SequenceEvaluation.Decisions:
		t.Errorf("sequence evaluation binding: %+v", v.SequenceEvaluation)
	case len(v.Lifecycle) == 0 || v.RestorationRole != "EXPERIMENT_RESTORATION":
		t.Errorf("lifecycle: %d events, %s", len(v.Lifecycle), v.RestorationRole)
	}
	_, pb := get("/api/v1/evaluator/provenance", tok)
	if !strings.Contains(string(pb), `"export_kind":"FACTORY_V2_EPISODE"`) || strings.Contains(string(pb), "CANONICAL_ADMITTED") {
		t.Errorf("provenance: %.400s", pb)
	}
	corpus.Write(pb)
	for _, c := range []string{testkit.FactoryCanaryScenario, testkit.FactoryCanaryActuator, testkit.FactoryCanaryCompound, testkit.FactoryCanaryEvalNote} {
		if len(testkit.ScanLeaks(corpus.Bytes(), []string{c})) != 1 {
			t.Errorf("positive control: the authenticated evaluator origin does not show %s", c)
		}
	}
	// the evaluator server's Brain routes are as Brain-safe as the Brain server's
	brainCorpus, _ := testkit.CrawlBrain(t, h, tok)
	if hits := testkit.ScanLeaks(brainCorpus, testkit.FactoryCanaries()); len(hits) > 0 {
		t.Fatalf("canaries on the evaluator server's Brain routes: %v", hits)
	}
}
