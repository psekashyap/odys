package odysrec

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/leakscan"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

var ctx = context.Background()

// repoRoot is the repository root (this package cannot import testkit,
// which depends on the evaluator plane, which depends on this package).
func repoRoot() string {
	_, file, _, _ := runtime.Caller(0)

	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
}

// Canary is the evaluator-only token planted in testdata/records/invalid.
const Canary = "ODYS-CANARY-EVAL-7f3a91c2"

func p6Index() string {
	return filepath.Join(repoRoot(), "factory", "tests", "fixtures", "brainview_episodes", "PROVENANCE.json")
}

// copyDir copies the files of src (one level) into a fresh temp dir.
func copyDir(t *testing.T, src string, mutate func(name string, b []byte) []byte) string {
	t.Helper()
	dst := t.TempDir()
	files, err := filepath.Glob(filepath.Join(src, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no records in %s", src)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if mutate != nil {
			b = mutate(filepath.Base(f), b)
		}
		if err := os.WriteFile(filepath.Join(dst, filepath.Base(f)), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return dst
}

func load(t *testing.T, o Options) *Set {
	t.Helper()
	s, err := Load(o)
	if err != nil {
		t.Fatal(err)
	}

	return s
}

func index(t *testing.T, s *Set) providers.RecordIndex {
	t.Helper()

	return s.Index(ctx).Data.(providers.RecordIndex)
}

// refusalCodes maps each refusal's base file name (known to the set, never
// served) to its code.
func refusalCodes(s *Set) map[string]string {
	out := map[string]string{}
	for _, r := range s.refusals {
		out[filepath.Base(r.path)] = r.ref.Code
	}

	return out
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	return b
}

// TestSchemasPinnedToContracts: the embedded schemas are byte-identical
// copies of contracts/schemas (the integration owner's source of truth).
func TestSchemasPinnedToContracts(t *testing.T) {
	src, _ := filepath.Glob(filepath.Join(repoRoot(), "contracts", "schemas", "*.schema.json"))
	if len(src) != len(Contracts) {
		t.Fatalf("contracts/schemas has %d schemas, reader knows %d", len(src), len(Contracts))
	}
	for _, f := range src {
		want, _ := os.ReadFile(f)
		got, err := schemaFS.ReadFile("schemas/" + filepath.Base(f))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: embedded copy differs from contracts/schemas (re-copy it)", filepath.Base(f))
		}
	}
}

// TestContractExamplesServeSynthetic: the five contract examples verify,
// link (decision <-> trace, score -> features) and are SYNTHETIC; their
// synthetic BrainView is not loaded, so no evidence value is shown.
func TestContractExamplesServeSynthetic(t *testing.T) {
	dir := copyDir(t, filepath.Join(repoRoot(), "contracts", "examples"), nil)
	s := load(t, Options{RecordsDir: dir, AllowSynthetic: true})
	ix := index(t, s)
	if len(ix.Records) != 5 || len(ix.Refusals) != 0 {
		t.Fatalf("records %d refusals %+v", len(ix.Records), ix.Refusals)
	}
	for _, r := range ix.Records {
		want := providers.DataSynthetic
		if r.Contract == ContractScore {
			want = providers.DataShadow
			if r.SourceDataState != providers.DataSynthetic {
				t.Errorf("%s: source %q", r.RecordID, r.SourceDataState)
			}
		}
		if r.DataState != want || r.SealStatus != "VERIFIED" {
			t.Errorf("%s: %s %s", r.RecordID, r.DataState, r.SealStatus)
		}
	}
	if st := s.Index(ctx).State; st != providers.DataSynthetic {
		t.Fatalf("index state %s", st)
	}
	a, ok := s.Decision(ctx, "dec-example-0001")
	if !ok || a.State != providers.DataSynthetic {
		t.Fatalf("decision: %v %s", ok, a.State)
	}
	v := a.Data.(providers.DecisionView)
	if v.Trace.Status != Bound || v.Trace.DataState != providers.DataSynthetic || len(v.Trace.Record) == 0 {
		t.Fatalf("trace %+v", v.Trace)
	}
	for _, e := range v.Evidence {
		if e.Status != SourceNotLoaded || e.Value != nil {
			t.Errorf("%s: %s", e.EvidenceID, e.Status)
		}
	}
	if v.Inputs.BrainView.Status != NotLoaded || v.Inputs.Features[0].Status != Bound || v.Inputs.Scores[0].Status != Bound {
		t.Fatalf("inputs %+v", v.Inputs)
	}
	obs := s.Observability(ctx)
	o := obs.Data.(providers.Observability)
	if obs.State != providers.DataSynthetic || len(o.Streams) != 6 {
		t.Fatalf("observability %s %d", obs.State, len(o.Streams))
	}
	byID := map[string]providers.StreamStatus{}
	for _, st := range o.Streams {
		byID[st.StreamID] = st
	}
	if m1 := byID["M1"]; m1.Status != "NOT_SCOREABLE" || m1.Reason != "GOLDEN_VECTOR_PARITY_UNVERIFIED" || m1.Parity != "UNVERIFIED" || m1.Score != nil {
		t.Errorf("M1 %+v", m1)
	}
	if m5 := byID["M5-D01"]; m5.Status != "SCORED" || m5.Verdict != "NO_THRESHOLD" || m5.Threshold != nil || m5.Score == nil || *m5.Score != 0.42 {
		t.Errorf("M5-D01 %+v", m5)
	}
	for _, id := range []string{"M2", "M3", "M4", "M5-D02"} {
		if st := byID[id]; st.Status != "NO_RECORD" || st.Score != nil || st.Runtime != nil {
			t.Errorf("%s %+v", id, st)
		}
	}
	if o.Disagreement.Status != "NOT_COMPUTABLE" {
		t.Errorf("disagreement %+v", o.Disagreement)
	}
}

// TestSyntheticNeedsConsent: without AllowSynthetic every SYNTHETIC record
// is refused, visibly.
func TestSyntheticNeedsConsent(t *testing.T) {
	dir := copyDir(t, filepath.Join(repoRoot(), "contracts", "examples"), nil)
	ix := index(t, load(t, Options{RecordsDir: dir}))
	if len(ix.Records) != 0 || len(ix.Refusals) != 5 {
		t.Fatalf("records %d refusals %d", len(ix.Records), len(ix.Refusals))
	}
	for _, r := range ix.Refusals {
		if r.Code != CodeSyntheticRefused {
			t.Errorf("%s: %s", r.RecordID, r.Code)
		}
	}
}

// TestP6FixturesAreReplay: an index of the genuine sealed P6 shape (here the
// public tree's generated views listed with no data_state marker) serves its
// reduced views as REPLAY, marked reduced, bound to their full views, without
// any path that names a fault family. The public index itself declares
// SYNTHETIC and is served so (TestP6IndexDataStateDecidesTheLabel).
func TestP6FixturesAreReplay(t *testing.T) {
	s := load(t, Options{ReplayIndexes: []string{p6ReplayIndex(t)}})
	a := s.Replays(ctx)
	views := a.Data.([]providers.BrainViewRef)
	if a.State != providers.DataReplay || len(views) != 2 {
		t.Fatalf("%s %d", a.State, len(views))
	}
	want := map[string]struct{ sha, full, check string }{
		"ep-5e0000045e5e5e5e5e5e": {"ee524a57ae4ec208e7fb3b8a80c3f71acc1c90266f45bfe380085669caed5330", "40172a4975637ed1864af14e9752e747adc5761b63272273f15072da4ab8a79c", ArenaNotCanonical},
		"ep-5e0000055e5e5e5e5e5e": {"fcc20d7585b1b681c1dbf68d3b96b8413094b6df1d187b62cd4ce07db513bc3c", "deb7e439213e1054f299869b74ee23f36745f6e6d224425098c94f8ba0893b5e", ArenaNotCanonical},
	}
	for _, v := range views {
		w := want[v.EpisodeID]
		if v.SHA256 != w.sha || v.FullSHA256 != w.full || v.ArenaCheck != w.check || !v.Reduced || v.DataState != providers.DataReplay ||
			v.Index.Kind != IndexP6Fixture || v.Index.File != "PROVENANCE.json" || v.Counts.Metrics == 0 {
			t.Errorf("%+v", v)
		}
	}
	body := regexp.MustCompile(`[0-9a-f]{16,}`).ReplaceAllString(strings.ToLower(string(mustJSON(t, s.Index(ctx).Data))+string(mustJSON(t, a.Data))), "#")
	for _, bad := range []string{"f06", "f09", "/home/", "fixtures", "bad_deploy", "bad-deploy"} {
		if strings.Contains(body, bad) {
			t.Errorf("served data names %q", bad)
		}
	}
}

// TestBoundRecordsResolveEvidence: SYNTHETIC records citing the reduced f06
// BrainView (listed by an index of the genuine sealed shape, so REPLAY)
// resolve each evidence pointer to the exact JSON at that pointer, and say
// why when they cannot.
func TestBoundRecordsResolveEvidence(t *testing.T) {
	s := load(t, Options{RecordsDir: filepath.Join("testdata", "records", "bound-synthetic"), ReplayIndexes: []string{p6ReplayIndex(t)}, AllowSynthetic: true})
	if ix := index(t, s); len(ix.Records) != 7 || len(ix.Refusals) != 0 {
		t.Fatalf("records %d refusals %+v", len(ix.Records), ix.Refusals)
	}
	a, ok := s.Decision(ctx, "dec-test-bound-synthetic-0001")
	if !ok || a.State != providers.DataSynthetic {
		t.Fatalf("%v %s", ok, a.State)
	}
	v := a.Data.(providers.DecisionView)
	var bv struct {
		Metrics    []json.RawMessage `json:"metrics"`
		Kubernetes struct {
			Events []json.RawMessage `json:"events"`
		} `json:"kubernetes"`
	}
	raw, _ := os.ReadFile(filepath.Join(repoRoot(), "factory", "tests", "fixtures", "brainview_episodes", "f06", "brainview.json"))
	if err := json.Unmarshal(raw, &bv); err != nil {
		t.Fatal(err)
	}
	got := map[string]providers.EvidenceLink{}
	for _, e := range v.Evidence {
		got[e.EvidenceID] = e
	}
	if e := got["ev-1"]; e.Status != Resolved || !bytes.Equal(e.Value, bv.Metrics[0]) || e.SourceKind != BrainViewSchema || e.SourceState != providers.DataReplay {
		t.Errorf("ev-1 %+v", e)
	}
	if e := got["ev-2"]; e.Status != Resolved || !bytes.Equal(e.Value, bv.Kubernetes.Events[0]) {
		t.Errorf("ev-2 %+v", e)
	}
	if e := got["ev-4"]; e.Status != NotFound || e.Value != nil {
		t.Errorf("ev-4 %+v", e)
	}
	if e := got["ev-6"]; e.Status != TooLarge || e.Value != nil || e.Bytes <= MaxExcerptBytes {
		t.Errorf("ev-6 %+v", e)
	}
	if e := got["ev-5"]; e.Status != Resolved || string(e.Value) != `"GOLDEN_VECTOR_PARITY_UNVERIFIED"` || e.SourceKind != ContractScore || e.SourceState != providers.DataSynthetic {
		t.Errorf("ev-5 %+v", e)
	}
	if v.Inputs.BrainView.Status != Bound || v.Inputs.BrainView.DataState != providers.DataReplay || v.Trace.Status != Bound {
		t.Errorf("inputs %+v trace %s", v.Inputs.BrainView, v.Trace.Status)
	}
	o := s.Observability(ctx).Data.(providers.Observability)
	if o.Disagreement.Status != "COMPUTED" || o.Disagreement.WindowsCompared != 1 || o.Disagreement.WindowsDisagreeing != 1 {
		t.Errorf("disagreement %+v", o.Disagreement)
	}
}

// TestReplayIsDerivedFromBinding: records claiming REPLAY are REPLAY only
// when they bind to a verified REPLAY BrainView (an index of the genuine
// sealed shape); scores stay SHADOW.
func TestReplayIsDerivedFromBinding(t *testing.T) {
	dir := filepath.Join("testdata", "records", "bound-replay")
	s := load(t, Options{RecordsDir: dir, ReplayIndexes: []string{p6ReplayIndex(t)}})
	ix := index(t, s)
	if len(ix.Records) != 7 || len(ix.Refusals) != 0 {
		t.Fatalf("records %d refusals %+v", len(ix.Records), ix.Refusals)
	}
	for _, r := range ix.Records {
		want := providers.DataReplay
		if r.Contract == ContractScore {
			want = providers.DataShadow
		}
		if r.DataState != want {
			t.Errorf("%s: %s", r.RecordID, r.DataState)
		}
	}
	a, _ := s.Decision(ctx, "dec-test-bound-replay-0001")
	if v := a.Data.(providers.DecisionView); v.Summary.DataState != providers.DataReplay || v.Trace.DataState != providers.DataReplay {
		t.Errorf("%+v", v.Summary)
	}
	// it cites a SHADOW score, so the view as a whole is SHADOW
	if a.State != providers.DataShadow {
		t.Errorf("decision view state %s", a.State)
	}
	if st := s.Observability(ctx).State; st != providers.DataShadow {
		t.Errorf("observability %s", st)
	}
	// without the index nothing binds: every REPLAY claim is refused
	ix = index(t, load(t, Options{RecordsDir: dir}))
	if len(ix.Records) != 0 || len(ix.Refusals) != 7 {
		t.Fatalf("unbound: records %d refusals %d", len(ix.Records), len(ix.Refusals))
	}
	for _, r := range ix.Refusals {
		if r.Code != CodeReplayUnbound {
			t.Errorf("%s: %s", r.RecordID, r.Code)
		}
	}
}

// TestInvalidRecordsRefused: sealed records that break a contract rule or
// claim a reserved state, evaluator records and unknown schemas are
// refused; an evaluator record's name and content never appear.
func TestInvalidRecordsRefused(t *testing.T) {
	s := load(t, Options{RecordsDir: filepath.Join("testdata", "records", "invalid"), AllowSynthetic: true})
	ix := index(t, s)
	codes := refusalCodes(s)
	for f, want := range map[string]string{"rules-two-leading.json": CodeRulesFailed, "reserved-state.json": CodeStateReserved,
		"unknown-schema.json": CodeUnknownSchema, Canary + "-evaluation.json": CodeEvaluatorRecord} {
		if codes[f] != want {
			t.Errorf("%q: %q, want %s", f, codes[f], want)
		}
	}
	if len(ix.Records) != 0 {
		t.Fatalf("served %d", len(ix.Records))
	}
	for _, a := range []providers.ODYSAnswer{s.Index(ctx), s.Decisions(ctx), s.Observability(ctx), s.Replays(ctx)} {
		if b := mustJSON(t, a.Data); len(leakscan.Scan(b, []string{Canary})) > 0 {
			t.Fatalf("canary reached the Brain plane: %s", b)
		}
	}
}

// TestTamperedRecordsRefused: an edit after sealing, an unknown key and a
// duplicate key are each refused, and a decision whose trace was refused
// shows the trace as NOT_LOADED.
func TestTamperedRecordsRefused(t *testing.T) {
	dir := copyDir(t, filepath.Join("testdata", "records", "bound-synthetic"), func(name string, b []byte) []byte {
		switch name {
		case "trace.json":
			return bytes.Replace(b, []byte(`"rollout coincides with onset"`), []byte(`"rollout coincides with onset!"`), 1)
		case "score-m2.json":
			return bytes.Replace(b, []byte(`"schema": "odys.model.score.v1",`), []byte(`"schema": "odys.model.score.v1", "extra": 1,`), 1)
		case "score-m3.json":
			return bytes.Replace(b, []byte(`"schema": "odys.model.score.v1",`), []byte(`"schema": "odys.model.score.v1", "schema": "odys.model.score.v1",`), 1)
		}
		return b
	})
	s := load(t, Options{RecordsDir: dir, ReplayIndexes: []string{p6Index()}, AllowSynthetic: true})
	codes := refusalCodes(s)
	for f, want := range map[string]string{"trace.json": CodeSealMismatch, "score-m2.json": CodeSchemaInvalid, "score-m3.json": CodeNotStrictJSON} {
		if codes[f] != want {
			t.Errorf("%s: %q, want %s", f, codes[f], want)
		}
	}
	a, ok := s.Decision(ctx, "dec-test-bound-synthetic-0001")
	if !ok {
		t.Fatal("decision refused")
	}
	if v := a.Data.(providers.DecisionView); v.Trace.Status != NotLoaded || v.Trace.Record != nil {
		t.Errorf("trace %+v", v.Trace)
	}
}

// TestTamperedBrainViewRefused: a BrainView whose bytes no longer hash to
// the index's sha256 is refused, and an evidence-pack entry without a
// passing leakage precheck is never loaded.
func TestTamperedBrainViewRefused(t *testing.T) {
	dir := t.TempDir()
	raw, _ := os.ReadFile(filepath.Join(filepath.Dir(p6Index()), "f09", "brainview.json"))
	sha := sha256Hex(raw)
	tampered := bytes.Replace(raw, []byte(`"svc-0`), []byte(`"svc-9`), 1)
	_ = os.MkdirAll(filepath.Join(dir, "x"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "x", "brainview.json"), tampered, 0o600)
	_ = os.WriteFile(filepath.Join(dir, "ep-00000000000000000001.brainview.json"), raw, 0o600)
	ix := `{"episodes":{"x":{"episode_id":"ep-5e0000055e5e5e5e5e5e","reduced_brainview_sha256":"` + sha + `","source_brainview_sha256":"` + sha + `"}}}`
	_ = os.WriteFile(filepath.Join(dir, "PROVENANCE.json"), []byte(ix), 0o600)
	pack := `{"schema":"` + IndexEvidencePack + `","data_state":"REPLAY","episodes":[{"brainview_sha256":"` + sha +
		`","episode_id":"ep-00000000000000000001","file":"ep-00000000000000000001.brainview.json","leakage_precheck":"FAIL","leakage_problems":["x"]}]}`
	_ = os.WriteFile(filepath.Join(dir, "BRAIN-INDEX.json"), []byte(pack), 0o600)
	s := load(t, Options{ReplayIndexes: []string{filepath.Join(dir, "PROVENANCE.json"), filepath.Join(dir, "BRAIN-INDEX.json")}})
	codes := map[string]string{}
	for _, r := range index(t, s).Refusals {
		codes[r.RecordID] = r.Code
	}
	if codes["ep-5e0000055e5e5e5e5e5e"] != "BRAINVIEW_SHA256_MISMATCH" || codes["ep-00000000000000000001"] != "LEAKAGE_PRECHECK_NOT_PASS" {
		t.Fatalf("%v", codes)
	}
	if len(s.Replays(ctx).Data.([]providers.BrainViewRef)) != 0 {
		t.Fatal("a refused view was served")
	}
	if _, err := Load(Options{ReplayIndexes: []string{filepath.Join(dir, "x", "brainview.json")}}); err == nil {
		t.Fatal("a BrainView was accepted as an index")
	}
}

// TestEvidencePack loads the genuine sealed evidence pack when
// ODYS_EVIDENCE_PACK names its brain/ directory (14 views, ~525 MB).
func TestEvidencePack(t *testing.T) {
	dir := os.Getenv("ODYS_EVIDENCE_PACK")
	if dir == "" {
		t.Skip("ODYS_EVIDENCE_PACK not set")
	}
	s := load(t, Options{ReplayIndexes: []string{filepath.Join(dir, "BRAIN-INDEX.json")}})
	views := s.Replays(ctx).Data.([]providers.BrainViewRef)
	if len(views) != 14 || len(index(t, s).Refusals) != 0 {
		t.Fatalf("views %d refusals %+v", len(views), index(t, s).Refusals)
	}
	for _, v := range views {
		if v.ArenaCheck != ArenaVerified || v.Reduced || v.DataState != providers.DataReplay {
			t.Errorf("%+v", v)
		}
	}
}

func TestPointerResolution(t *testing.T) {
	doc := []byte(`{"a/b":{"m~n":[10,{"x":"y"}]},"big":"` + strings.Repeat("z", MaxExcerptBytes) + `","n":null}`)
	got := ResolveBytes(doc, []string{"/a~1b/m~0n/1/x", "/a~1b/m~0n/0", "/a~1b", "/a~1b/m~0n/2", "/big", "/n", "", "/nope", "relative"})
	for p, want := range map[string]string{"/a~1b/m~0n/1/x": `"y"`, "/a~1b/m~0n/0": "10", "/a~1b": `{"m~n":[10,{"x":"y"}]}`, "/n": "null"} {
		if got[p].Status != Resolved || string(got[p].Value) != want {
			t.Errorf("%s: %+v", p, got[p])
		}
	}
	for p, want := range map[string]string{"/a~1b/m~0n/2": NotFound, "/big": TooLarge, "": TooLarge, "/nope": NotFound, "relative": NotFound} {
		if got[p].Status != want || got[p].Value != nil {
			t.Errorf("%s: %+v", p, got[p])
		}
	}
	bad := ResolveStream(bytes.NewReader(doc), strings.Repeat("0", 64), []string{"/n"})
	if bad["/n"].Status != SourceIntegrityFailed {
		t.Errorf("integrity: %+v", bad["/n"])
	}
}

// TestPathsNeverServed: a records tree laid out by scenario (directories
// named after fault families) never puts that layout on the Brain plane:
// records and refusals name ids and digests only.
func TestPathsNeverServed(t *testing.T) {
	root := t.TempDir()
	for _, sub := range []string{"f06-bad-deploy", "F09_MINIO"} {
		_ = os.MkdirAll(filepath.Join(root, sub), 0o700)
	}
	src := filepath.Join("testdata", "records", "bound-synthetic")
	for _, f := range []string{"decision.json", "trace.json", "features.json"} {
		b, _ := os.ReadFile(filepath.Join(src, f))
		_ = os.WriteFile(filepath.Join(root, "f06-bad-deploy", f), b, 0o600)
	}
	b, _ := os.ReadFile(filepath.Join(src, "score-m1.json"))
	_ = os.WriteFile(filepath.Join(root, "F09_MINIO", "score.json"), bytes.Replace(b, []byte(`"SHADOW"`), []byte(`"SHADOW" `), 1), 0o600)
	_ = os.WriteFile(filepath.Join(root, "F09_MINIO", "broken.json"), []byte(`{"schema":"odys.decision.v2"}`), 0o600)
	s := load(t, Options{RecordsDir: root, ReplayIndexes: []string{p6Index()}, AllowSynthetic: true})
	ix := index(t, s)
	if len(ix.Records) < 3 || len(ix.Refusals) == 0 {
		t.Fatalf("records %d refusals %d", len(ix.Records), len(ix.Refusals))
	}
	var body []byte
	for _, a := range []providers.ODYSAnswer{s.Index(ctx), s.Decisions(ctx), s.Observability(ctx), s.Replays(ctx)} {
		body = append(body, mustJSON(t, a.Data)...)
	}
	a, _ := s.Decision(ctx, "dec-test-bound-synthetic-0001")
	body = append(body, mustJSON(t, a.Data)...)
	// digests are hex and may contain "f06" by chance: scan everything else
	low := regexp.MustCompile(`[0-9a-f]{16,}`).ReplaceAllString(strings.ToLower(string(body)), "#")
	for _, bad := range []string{"f06", "f09", "bad-deploy", "minio", "broken.json"} {
		if strings.Contains(low, bad) {
			t.Errorf("served data names %q", bad)
		}
	}
	if len(s.RefusalLog()) != len(ix.Refusals) || !strings.Contains(strings.Join(s.RefusalLog(), "\n"), "F09_MINIO/broken.json") {
		t.Errorf("the server log must keep the paths: %v", s.RefusalLog())
	}
}

func TestFlagsRefusedInReleaseMode(t *testing.T) {
	f := Flags{Indexes: []string{p6Index()}}
	if _, err := f.Load(true, false); err != ErrReleaseMode {
		t.Fatalf("%v", err)
	}
}
