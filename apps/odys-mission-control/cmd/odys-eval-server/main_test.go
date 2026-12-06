package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// The sealed C13 catalogue v0016 and its SHA256SUMS are private evaluator
// records, not in this repository. A host that holds them names their
// directory in ODYS_C13_CATALOGUE_DIR; without them the catalogue route is
// refused (CATALOGUE_REFUSED), which the conformance tests accept.
var (
	catalogueDir  = c13CatalogueDir()
	catalogue     = filepath.Join(catalogueDir, "CATALOGUE-v0016.json")
	catalogueSums = filepath.Join(catalogueDir, "SHA256SUMS")
)

// catalogueRepoPath is the display path the server is given for the catalogue.
const catalogueRepoPath = "c13-sealing/CATALOGUE-v0016.json"

func c13CatalogueDir() string {
	if d := os.Getenv("ODYS_C13_CATALOGUE_DIR"); d != "" {
		return d
	}

	return filepath.Join(os.TempDir(), "odys-c13-catalogue-not-provided")
}

type fixture struct {
	h     http.Handler
	keys  *authz.Keyring
	token string
	now   time.Time
	eps   []string
	eval  *evalplane.Store
}

func setup(t *testing.T, catPath string) fixture {
	t.Helper()

	return setupDir(t, testkit.Bundle(t, synth.Default), catPath)
}

func setupDir(t *testing.T, dir, catPath string) fixture {
	t.Helper()

	return setupSealed(t, dir, catPath, catalogueSums)
}

func setupSealed(t *testing.T, dir, catPath, sumsPath string) fixture {
	t.Helper()
	keyFile := filepath.Join(t.TempDir(), "k")
	if err := authz.NewKeyFile(keyFile); err != nil {
		t.Fatal(err)
	}
	keys, err := authz.LoadKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	brain, err := brainplane.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	eval, err := evalplane.Open(evalplane.Options{BundleDir: dir, AllowSynthetic: true, Catalogue: catPath, CatalogueSums: sumsPath,
		CatalogueRepoPath: catalogueRepoPath, Keys: keys, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := keys.Mint(authz.RoleEvaluator, "test", time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{h: Handler(brain, eval, keys, nil, httpx.DefaultLimits, httpx.OriginPolicy{}, testkit.Hosts, clock), keys: keys, token: tok, now: now, eval: eval}
	_, b := testkit.Get(t, f.h, "/api/v1/brain/episodes", tok)
	var env struct {
		Data brainplane.EpisodeList `json:"data"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	for _, e := range env.Data.Episodes {
		f.eps = append(f.eps, e.EpisodeID)
	}

	return f
}

func TestUnauthenticatedIsRefused(t *testing.T) {
	f := setup(t, catalogue)
	for _, p := range []string{"/api/v1/evaluator/catalogue", "/api/v1/evaluator/cases", "/api/v1/evaluator/episodes/" + f.eps[0] + "/truth",
		"/api/v1/brain/episodes", "/api/v1/evaluator/provenance", "/api/v1/evaluator/nope"} {
		code, b := testkit.Get(t, f.h, p, "")
		if code != 401 || strings.Contains(string(b), "synthetic-case") {
			t.Fatalf("%s: %d %s", p, code, b)
		}
		testkit.ValidateSchema(t, "Error", b)
	}
	code, b := testkit.Get(t, f.h, "/api/v1/meta", "")
	if code != 200 {
		t.Fatal(code)
	}
	testkit.ValidateSchema(t, "Meta", b)
}

func TestSessionValidation(t *testing.T) {
	f := setup(t, catalogue)
	expired, _ := f.keys.Mint(authz.RoleEvaluator, "x", time.Minute, f.now.Add(-2*time.Hour))
	viewer, _ := f.keys.Mint(authz.RoleBrainViewer, "x", time.Hour, f.now)
	otherKey := filepath.Join(t.TempDir(), "k2")
	_ = authz.NewKeyFile(otherKey)
	ok2, _ := authz.LoadKey(otherKey)
	foreign, _ := ok2.Mint(authz.RoleEvaluator, "x", time.Hour, f.now)
	tampered := f.token[:len(f.token)-2] + "AA"
	parts := strings.SplitN(f.token, ".", 2)
	swapped := strings.Replace(parts[0], "e", "f", 1) + "." + parts[1]
	cases := map[string]struct {
		tok  string
		code int
	}{
		"expired": {expired, 401}, "foreign-key": {foreign, 401}, "tampered-sig": {tampered, 401}, "tampered-payload": {swapped, 401},
		"garbage": {"not-a-token", 401}, "brain-viewer-role": {viewer, 403}, "valid": {f.token, 200},
	}
	for name, c := range cases {
		code, _ := testkit.Get(t, f.h, "/api/v1/evaluator/cases", c.tok)
		if code != c.code {
			t.Errorf("%s: got %d want %d", name, code, c.code)
		}
	}
	if _, err := f.keys.Mint(authz.RoleOperator, "x", time.Hour, f.now); err == nil {
		t.Error("operator sessions must not be mintable in v1")
	}
}

func TestSessionExchange(t *testing.T) {
	f := setup(t, catalogue)
	code, _ := testkit.Do(t, f.h, http.MethodPost, "/api/v1/auth/session", "", []byte(`{"token":"`+f.token+`"}`))
	if code != 204 {
		t.Fatalf("exchange: %d", code)
	}
	for _, body := range []string{`{"token":"bad"}`, `{"token":"` + f.token + `","role":"operator"}`, `not json`} {
		code, _ := testkit.Do(t, f.h, http.MethodPost, "/api/v1/auth/session", "", []byte(body))
		if code != 400 && code != 401 {
			t.Fatalf("%s: %d", body, code)
		}
	}
}

func TestEvaluatorConformance(t *testing.T) {
	f := setup(t, catalogue)
	get := func(p, schema string) []byte {
		code, b := testkit.Get(t, f.h, p, f.token)
		if code != 200 {
			t.Fatalf("%s: %d %s", p, code, b)
		}
		testkit.ValidateSchema(t, schema, b)

		return b
	}
	get("/api/v1/meta", "Meta")
	get("/api/v1/evaluator/catalogue", "EnvCatalogue")
	get("/api/v1/evaluator/cases", "EnvCaseList")
	get("/api/v1/evaluator/provenance", "EnvProvenance")
	for _, ep := range f.eps {
		get("/api/v1/evaluator/episodes/"+ep+"/truth", "EnvTruth")
		get("/api/v1/evaluator/episodes/"+ep+"/world", "EnvWorld")
		for _, p := range []string{"/q01", "/dq"} {
			b := get("/api/v1/evaluator/episodes/"+ep+p, "EnvValueFree")
			if !strings.Contains(string(b), `"REQUIRES_SEALED_EVIDENCE"`) {
				t.Fatalf("%s must be UNAVAILABLE until sealed evidence exists: %s", p, b)
			}
		}
		get("/api/v1/brain/episodes/"+ep+"/topology", "EnvTopology")
	}
	for _, c := range evalplane.EvaluationCapabilities {
		b := get("/api/v1/evaluator/"+c.Route, "EnvValueFree")
		if !strings.Contains(string(b), "NOT_IMPLEMENTED") {
			t.Fatalf("%s: %s", c.Route, b)
		}
	}
	if b := get("/api/v1/evaluator/model-lineage", "EnvValueFree"); !strings.Contains(string(b), "NOT_CONFIGURED") {
		t.Fatalf("model lineage: %s", b)
	}
	if b := get("/api/v1/evaluator/live-status/arena-prometheus", "EnvValueFree"); !strings.Contains(string(b), "LIVE_NOT_VERIFIED") {
		t.Fatalf("live status: %s", b)
	}
}

// TestRealCatalogue pins the projection of the genuine sealed catalogue. It
// needs the private catalogue (ODYS_C13_CATALOGUE_DIR) and skips without it.
func TestRealCatalogue(t *testing.T) {
	if _, err := os.Stat(catalogue); err != nil {
		t.Skip("needs the private sealed C13 catalogue v0016 and its SHA256SUMS (ODYS_C13_CATALOGUE_DIR): not in this repository")
	}
	f := setup(t, catalogue)
	_, b := testkit.Get(t, f.h, "/api/v1/evaluator/catalogue", f.token)
	if strings.Contains(string(b), "/home/") {
		t.Fatal("host home path leaked")
	}
	var env struct {
		State string              `json:"state"`
		Data  evalplane.Catalogue `json:"data"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	c := env.Data
	if env.State != "REPLAY" || c.Source.SHA256 != "96a13f60712154486ffdae16a8da6b3c2e60d006617e9ddccf812a14f4de1fe8" || c.Source.SealStatus != "VERIFIED" {
		t.Fatalf("source: %+v", c.Source)
	}
	if c.Version != "v0016" || c.CanonicalAdmitted != 0 || len(c.Families) != 9 {
		t.Fatalf("header: %s %d %d", c.Version, c.CanonicalAdmitted, len(c.Families))
	}
	for _, fam := range c.Families {
		if fam.Code == "F03" && (fam.ActuatorID != "F-ERROR-RATE" || fam.Label != "Error rate") {
			t.Fatalf("F03 mislabeled: %+v", fam)
		}
		if fam.Code == "F04" && fam.Status != "BLOCKED" {
			t.Fatalf("F04 status %s", fam.Status)
		}
	}
	if c.Dataset.Rows != 11845 || c.Dataset.LeakageCheck != "PASS" {
		t.Fatalf("dataset: %+v", c.Dataset)
	}
}

// TestCatalogueSealMismatch: a catalogue whose bytes differ from its seal is
// refused (UNAVAILABLE), never served. The seal is checked before the
// content is read, so a synthetic catalogue sealed for other bytes serves.
func TestCatalogueSealMismatch(t *testing.T) {
	dir := t.TempDir()
	sealed := []byte(`{"synthetic": "sealed bytes"}`)
	sum := sha256.Sum256(sealed)
	sums := filepath.Join(dir, "SHA256SUMS")
	if err := os.WriteFile(sums, []byte(fmt.Sprintf("%s  CATALOGUE-v0016.json\n", hex.EncodeToString(sum[:]))), 0o644); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "CATALOGUE-v0016.json")
	if err := os.WriteFile(p, append(sealed, ' '), 0o644); err != nil {
		t.Fatal(err)
	}
	f := setupSealed(t, testkit.Bundle(t, synth.Default), p, sums)
	_, body := testkit.Get(t, f.h, "/api/v1/evaluator/catalogue", f.token)
	testkit.ValidateSchema(t, "EnvCatalogue", body)
	if !strings.Contains(string(body), `"CATALOGUE_REFUSED"`) {
		t.Fatalf("tampered catalogue was not refused: %.300s", body)
	}
	if _, pb := testkit.Get(t, f.h, "/api/v1/evaluator/provenance", f.token); !strings.Contains(string(pb), "SEAL_MISMATCH") {
		t.Fatalf("the refusal does not name the seal mismatch: %.400s", pb)
	}
}

// TestCatalogueRefusalNamesNoHostPath: a catalogue (or its seal) that cannot
// be read is refused with its display path and the reason only; the
// absolute host path of the server's files never reaches the browser.
func TestCatalogueRefusalNamesNoHostPath(t *testing.T) {
	dir := t.TempDir()
	present := filepath.Join(dir, "CATALOGUE-v0016.json")
	if err := os.WriteFile(present, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, cat := range map[string]string{"catalogue absent": filepath.Join(dir, "absent", "CATALOGUE-v0016.json"),
		"seal unreadable": present} {
		f := setup(t, cat)
		if name == "seal unreadable" {
			if _, err := os.Stat(catalogueSums); err == nil {
				continue // the sealed SHA256SUMS is in this checkout: the seal is readable
			}
		}
		_, body := testkit.Get(t, f.h, "/api/v1/evaluator/provenance", f.token)
		for _, p := range []string{dir, testkit.RepoRoot(), "/home/"} {
			if strings.Contains(string(body), p) {
				t.Fatalf("%s: the refusal names the host path %s: %.400s", name, p, body)
			}
		}
		if !strings.Contains(string(body), "catalogue_refusal") || !strings.Contains(string(body), "CATALOGUE-v0016.json") {
			t.Fatalf("%s: the refusal does not say which catalogue: %.400s", name, body)
		}
		_, cb := testkit.Get(t, f.h, "/api/v1/evaluator/catalogue", f.token)
		if !strings.Contains(string(cb), `"CATALOGUE_REFUSED"`) {
			t.Fatalf("%s: the catalogue was not refused: %.300s", name, cb)
		}
	}
}

// exported writes a labelled synthetic evidence tree and exports it with
// the real exporter (no oracle; the kind is SYNTHETIC_TEST either way).
func exported(t *testing.T) string {
	t.Helper()
	ev, err := synth.WriteEvidence(t.TempDir(), synth.Default)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "bundle")
	if _, err := export.Run(export.Options{EvidenceRoot: ev.Root, CaseRoot: ev.CaseRoot, CaseResult: ev.CaseResult, Out: out,
		AllowSynthetic: true, Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")}); err != nil {
		t.Fatal(err)
	}

	return out
}

// TestExportedBundleConformance: every scientific record route of an
// exported bundle conforms to the contract and carries the bundle's state;
// a record that does not exist for an episode is UNAVAILABLE, never empty.
func TestExportedBundleConformance(t *testing.T) {
	f := setupDir(t, exported(t), catalogue)
	get := func(p, schema string) []byte {
		code, b := testkit.Get(t, f.h, p, f.token)
		if code != 200 {
			t.Fatalf("%s: %d %s", p, code, b)
		}
		testkit.ValidateSchema(t, schema, b)

		return b
	}
	b := get("/api/v1/evaluator/provenance", "EnvProvenance")
	if !strings.Contains(string(b), `"kind_reason"`) || !strings.Contains(string(b), "PENDING (B-1)") {
		t.Fatalf("export provenance missing: %s", b)
	}
	b = get("/api/v1/evaluator/cases", "EnvCaseList")
	var cases struct {
		Data evalplane.CaseList `json:"data"`
	}
	if err := json.Unmarshal(b, &cases); err != nil || len(cases.Data.Cases) != 1 || !cases.Data.Cases[0].HasRecord {
		t.Fatalf("case list: %v %s", err, b)
	}
	b = get("/api/v1/evaluator/cases/"+cases.Data.Cases[0].CaseID, "EnvCaseRecord")
	if !strings.Contains(string(b), "never inferred from LOCAL_RESEARCH_TRAINABLE") {
		t.Fatal("canonical admission statement missing")
	}
	q01s := 0
	for _, ce := range cases.Data.Cases[0].Episodes {
		for _, kind := range []string{"dq", "phases", "metrics", "guard", "q01"} {
			schema := map[string]string{"dq": "EnvDQ", "phases": "EnvPhases", "metrics": "EnvScientificMetrics", "guard": "EnvGuard", "q01": "EnvQ01"}[kind]
			b := get("/api/v1/evaluator/episodes/"+ce.EpisodeID+"/"+kind, schema)
			has := false
			for _, r := range ce.Records {
				has = has || r == kind
			}
			switch {
			case has && !strings.Contains(string(b), `"state":"SYNTHETIC"`):
				t.Fatalf("%s %s: %s", ce.EpisodeID, kind, b)
			case !has && !strings.Contains(string(b), `"NOT_RECORDED_FOR_EPISODE"`):
				t.Fatalf("%s %s must be UNAVAILABLE: %s", ce.EpisodeID, kind, b)
			}
			if kind == "q01" && has {
				q01s++
			}
		}
	}
	if q01s != 1 {
		t.Fatalf("Q01 records: %d (the controlled-fault episode only)", q01s)
	}
	if code, _ := testkit.Get(t, f.h, "/api/v1/evaluator/cases/no-such-case", f.token); code != 404 {
		t.Fatalf("unknown case: %d", code)
	}
}

// TestRelabelledExportRefused: an exported synthetic bundle whose
// descriptor is relabelled SEALED_EXPORT is refused by the evaluator plane
// (its provenance records the synthetic kind decision).
func TestRelabelledExportRefused(t *testing.T) {
	dir := exported(t)
	p := filepath.Join(dir, "BUNDLE.json")
	raw, _ := os.ReadFile(p)
	var d bundle.Descriptor
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	d.BundleKind, d.Synthetic = bundle.KindSealedExport, false
	raw, _ = json.Marshal(d)
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := evalplane.Open(evalplane.Options{BundleDir: dir}); err == nil {
		t.Fatal("relabelled synthetic export accepted as SEALED_EXPORT")
	}
}

// TestAmbiguousDescriptorRefused (S-1): the evaluator plane refuses an
// exported bundle whose BUNDLE.json repeats a key, at the top level or in
// partitions, although a last-wins decoder would keep the genuine value;
// the untouched bundle opens.
func TestAmbiguousDescriptorRefused(t *testing.T) {
	dir := exported(t)
	p := filepath.Join(dir, "BUNDLE.json")
	genuine, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := evalplane.Open(evalplane.Options{BundleDir: dir, AllowSynthetic: true}); err != nil {
		t.Fatalf("genuine export refused: %v", err)
	}
	for name, edit := range map[string][2]string{
		"duplicate key":           {`"synthetic": true`, `"synthetic": false, "synthetic": true`},
		"duplicate partition key": {`"evaluator": "`, `"evaluator": "x", "evaluator": "`},
	} {
		if !strings.Contains(string(genuine), edit[0]) {
			t.Fatalf("%s: BUNDLE.json has no %s", name, edit[0])
		}
		if err := os.WriteFile(p, []byte(strings.Replace(string(genuine), edit[0], edit[1], 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := evalplane.Open(evalplane.Options{BundleDir: dir, AllowSynthetic: true}); err == nil {
			t.Errorf("%s: ambiguous descriptor accepted", name)
		}
	}
}
