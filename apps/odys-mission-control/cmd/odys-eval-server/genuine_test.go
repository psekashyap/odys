package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainserve"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestGenuineFactoryBundleFourPerspectives opens the genuine TEST-authority
// FACTORY_V2_EPISODE bundle (written by the export package's
// TestGenuineFactoryEpisodeTestAuthority) in process, through the servers'
// own handlers, WITHOUT the release gate and custody (a SEALED_EXPORT is
// served by the binaries only under a root-owned deployment: BLOCKED here).
// It records what each perspective's routes return and requires that no
// evaluator truth token, in any spelling, appears in any Brain-origin
// response, while the authenticated evaluator answers carry them.
//
//	ODYS_PHASE_H_BUNDLE  the exported bundle
//	ODYS_PHASE_H_KEYS    the directory holding test-anchor.json (TEST approval anchor) and receiving PERSPECTIVES.json
func TestGenuineFactoryBundleFourPerspectives(t *testing.T) {
	dir, keysDir := os.Getenv("ODYS_PHASE_H_BUNDLE"), os.Getenv("ODYS_PHASE_H_KEYS")
	if dir == "" || keysDir == "" {
		t.Skip("ODYS_PHASE_H_BUNDLE and ODYS_PHASE_H_KEYS name the genuine TEST-authority bundle")
	}
	d, _, err := bundle.ReadDescriptor(dir)
	if err != nil || d.BundleKind != bundle.KindSealedExport {
		t.Fatalf("descriptor %+v %v", d, err)
	}
	anchorRaw, err := os.ReadFile(filepath.Join(keysDir, "test-anchor.json"))
	if err != nil {
		t.Fatal(err)
	}
	anchor, anchorSHA, err := approval.ParseAnchor(anchorRaw, bundle.SHA256Hex(anchorRaw))
	if err != nil {
		t.Fatal(err)
	}
	// Brain origin: the Brain server's handler over the verified partition
	store, err := brainplane.Open(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	set, err := odysrec.Attach(store, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	lim := httpx.Limits{MaxInFlight: 64, RatePerSec: 1e9, Burst: 1 << 30, Timeout: time.Minute}
	brainH := brainserve.Handler(store, nil, lim, testkit.Hosts)
	corpus, n := testkit.CrawlBrainTraces(t, brainH, "", 2000)

	// evaluator origin: TEST authority (a TEST deployment requires TEST)
	keyFile := filepath.Join(t.TempDir(), "k")
	if err := authz.NewKeyFile(keyFile); err != nil {
		t.Fatal(err)
	}
	keys, err := authz.LoadKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	// the production rule refuses a TEST approval
	if _, err := evalplane.Open(evalplane.Options{BundleDir: dir, Keys: keys, Now: clock, TrustAnchor: anchor, TrustAnchorSHA256: anchorSHA, ODYS: set}); err == nil {
		t.Fatal("an OPERATOR-requiring evaluator served a TEST-authority bundle")
	}
	eval, err := evalplane.Open(evalplane.Options{BundleDir: dir, Keys: keys, Now: clock, TrustAnchor: anchor, TrustAnchorSHA256: anchorSHA,
		RequiredApprovalPurpose: approval.PurposeTest, ODYS: set})
	if err != nil {
		t.Fatalf("evaluator plane: %v", err)
	}
	tok, err := keys.Mint(authz.RoleEvaluator, "phase-h", time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	evalH := Handler(store, eval, keys, nil, lim, httpx.OriginPolicy{}, testkit.Hosts, clock)
	ep := store.Manifest().Episodes[0]
	answers := map[string]json.RawMessage{}
	var evCorpus bytes.Buffer
	for _, r := range []string{"/factory", "/phases", "/guard", "/world", "/q01", "/dq", "/truth", "/metrics"} {
		code, b := testkit.Get(t, evalH, "/api/v1/evaluator/episodes/"+ep+r, tok)
		if code != 200 {
			t.Fatalf("%s: %d %.200s", r, code, b)
		}
		answers["evaluator"+r] = b
		evCorpus.Write(b)
	}
	_, pb := testkit.Get(t, evalH, "/api/v1/evaluator/provenance", tok)
	answers["evaluator/provenance"] = pb
	evCorpus.Write(pb)
	evBrain, _ := testkit.CrawlBrainTraces(t, evalH, tok, 200)

	// the truth tokens, derived from the evaluator partition exactly as
	// the exporter derived them
	var fv struct {
		Data evalplane.FactoryEpisodeView `json:"data"`
	}
	if err := json.Unmarshal(answers["evaluator/factory"], &fv); err != nil {
		t.Fatal(err)
	}
	tokens := genuineTokens(t, dir)
	if len(tokens.Long) < 20 {
		t.Fatalf("only %d tokens", len(tokens.Long))
	}
	for name, c := range map[string][]byte{"Brain server": corpus, "evaluator server Brain routes": evBrain} {
		if hits := testkit.ScanLeaks(c, tokens.Long); len(hits) > 0 {
			t.Errorf("%s: evaluator tokens in Brain-origin responses: %v", name, hits)
		}
		if hits := factoryeval.ScanShort(c, tokens.Short, true); len(hits) > 0 {
			t.Errorf("%s: short evaluator codes in Brain-origin responses: %v", name, hits)
		}
	}
	found := testkit.ScanLeaks(evCorpus.Bytes(), tokens.Long)
	if len(found) < 5 {
		t.Errorf("positive control: the evaluator answers carry only %d tokens: %v", len(found), found)
	}

	// what each perspective's routes return
	pick := func(route string) json.RawMessage {
		_, b := testkit.Get(t, brainH, route, "")
		return b
	}
	summary := map[string]any{
		"bundle_kind": d.BundleKind, "brain_requests": n, "brain_bytes": len(corpus), "tokens_long": len(tokens.Long), "tokens_short": tokens.Short,
		"evaluator_positive_control_hits": len(found),
		"world_and_brain": map[string]json.RawMessage{"episodes": pick("/api/v1/brain/episodes"), "summary": pick("/api/v1/brain/episodes/" + ep + "/summary"),
			"health": pick("/api/v1/brain/episodes/" + ep + "/health"), "quality": pick("/api/v1/brain/episodes/" + ep + "/quality")},
		"odys": map[string]json.RawMessage{"index": pick("/api/v1/brain/odys/index"), "replays": pick("/api/v1/brain/odys/replays"),
			"sequences": pick("/api/v1/brain/odys/sequences"), "governance": pick("/api/v1/brain/odys/governance"),
			"observability": pick("/api/v1/brain/odys/observability")},
		"evaluator": answers,
	}
	sb, _ := json.MarshalIndent(summary, "", " ")
	if err := os.WriteFile(filepath.Join(keysDir, "PERSPECTIVES.json"), sb, 0o600); err != nil {
		t.Fatal(err)
	}
	// a bundle exported with --evidence-class RESHAPED_QUALIFICATION_STORE
	// is labelled reshaped, never fresh live
	want := odysrec.LabelFreshLive
	if fv.Data.DataLabel == odysrec.LabelReshaped {
		want = odysrec.LabelReshaped
	}
	if !strings.Contains(string(summary["odys"].(map[string]json.RawMessage)["replays"]), want) ||
		strings.Contains(string(corpus), `"state":"LIVE"`) {
		t.Errorf("the genuine campaign view must be %s, never LIVE", want)
	}
	t.Logf("Brain origin: %d requests, %d bytes, 0 of %d long and %d short tokens; evaluator: %d tokens present (positive control)",
		n, len(corpus), len(tokens.Long), len(tokens.Short), len(found))
}

// genuineTokens re-derives the export's truth tokens from the sealed
// evaluator partition.
func genuineTokens(t *testing.T, dir string) factoryeval.Tokens {
	t.Helper()

	return genuineParsed(t, dir).TruthTokens()
}

// genuineParsed re-verifies the sealed evaluator partition's records.
func genuineParsed(t *testing.T, dir string) *factoryeval.Parsed {
	t.Helper()
	var m evalplane.Manifest
	raw, err := os.ReadFile(filepath.Join(dir, "evaluator", "EVAL-MANIFEST.json"))
	if err != nil || json.Unmarshal(raw, &m) != nil || m.Factory == nil {
		t.Fatalf("manifest: %v", err)
	}
	fm := m.Factory
	rd := func(role string) []byte {
		rel, ok := fm.Sources[role]
		if !ok {
			return nil
		}
		b, err := os.ReadFile(filepath.Join(dir, "evaluator", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	src := factoryeval.Sources{Lifecycle: rd("lifecycle"), Events: rd("events"), StageSums: rd("stage_sums"), Truth: rd("truth"), TruthSeal: fm.TruthSeal,
		Dataset: rd("dataset"), Scenario: rd("scenario"), GuardLedger: rd("guard_ledger"), GuardResult: rd("guard_result"),
		SeqEval: rd("odys:eval-seq/SEQUENCE-EVALUATION.json"), Intake: rd("odys:eval-seq/INTAKE.json"), Journals: map[string][]byte{}}
	if rel, ok := fm.Sources["world"]; ok {
		src.World, src.WorldDigest = rd("world"), strings.TrimSuffix(strings.TrimPrefix(rel, "factory/run/world-"), ".json")
	}
	for role := range fm.Sources {
		if id, ok := strings.CutPrefix(role, "journal:"); ok {
			src.Journals[id] = rd(role)
		}
	}
	p, err := factoryeval.Parse(src, factoryeval.Expect{EpisodeID: fm.ArenaEpisodeID, ArchiveSHA256: fm.ArchiveSHA256, BrainViewSHA256: fm.BrainViewSHA256,
		BrainView5sSHA256: fm.BrainView5sSHA256})
	if err != nil {
		t.Fatal(err)
	}

	return p
}
