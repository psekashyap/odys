package export_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive/archivetest"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/leakscan"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/oracle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/science"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// Every evidence tree here is a LABELLED SYNTHETIC fixture written by
// synth.WriteEvidence into a test temp directory.

func evidence(t *testing.T, o synth.Options) synth.Evidence {
	t.Helper()
	ev, err := synth.WriteEvidence(t.TempDir(), o)
	if err != nil {
		t.Fatal(err)
	}

	return ev
}

func opts(ev synth.Evidence, out string) export.Options {
	return export.Options{EvidenceRoot: ev.Root, CaseRoot: ev.CaseRoot, CaseResult: ev.CaseResult, Out: out, AllowSynthetic: true,
		Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")}
}

func TestSyntheticExportEndToEnd(t *testing.T) {
	ev := evidence(t, synth.Default)
	before, err := archivetest.TreeState(ev.Root)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "bundle")
	res, err := export.Run(opts(ev, out))
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != bundle.KindSyntheticTest || len(res.Provenance.SyntheticSignatures) == 0 {
		t.Fatalf("synthetic source exported as %s (signatures %v)", res.Kind, res.Provenance.SyntheticSignatures)
	}
	if after, _ := archivetest.TreeState(ev.Root); after != before {
		t.Fatal("the exporter changed its source")
	}
	// the G1 servers accept the exported bundle
	bs, err := brainplane.Open(out, true)
	if err != nil {
		t.Fatalf("brain plane refuses the export: %v", err)
	}
	if bs.Kind != bundle.KindSyntheticTest {
		t.Fatal(bs.Kind)
	}
	if _, err := evalplane.Open(evalplane.Options{BundleDir: out, AllowSynthetic: true}); err != nil {
		t.Fatalf("evaluator plane refuses the export: %v", err)
	}
	for _, id := range res.Episodes {
		for _, kind := range []string{"dq", "phases", "metrics", "guard"} {
			if _, err := os.Stat(filepath.Join(out, "evaluator", "records", id, kind+".json")); err != nil {
				t.Fatalf("%s %s record: %v", id, kind, err)
			}
		}
	}
	// determinism: a second export is byte-identical
	out2 := filepath.Join(t.TempDir(), "bundle")
	res2, err := export.Run(opts(ev, out2))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"BUNDLE.json", "brain/SHA256SUMS", "evaluator/SHA256SUMS"} {
		a, _ := os.ReadFile(filepath.Join(out, f))
		b, _ := os.ReadFile(filepath.Join(out2, f))
		if !bytes.Equal(a, b) {
			t.Fatalf("%s differs between two exports", f)
		}
	}
	if res.BundleID != res2.BundleID {
		t.Fatal("bundle id is not deterministic")
	}
	// no host path of the evidence copy reaches the bundle
	_ = filepath.Walk(out, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			b, _ := os.ReadFile(p)
			if bytes.Contains(b, []byte(ev.Root)) {
				t.Errorf("%s carries the evidence host path", p)
			}
		}

		return nil
	})
}

func TestSyntheticNeverUpgraded(t *testing.T) {
	ev := evidence(t, synth.Default)
	o := opts(ev, filepath.Join(t.TempDir(), "bundle"))
	o.AllowSynthetic = false
	if _, err := export.Run(o); export.CodeOf(err) != export.ESyntheticMislabeled {
		t.Fatalf("synthetic source without --allow-synthetic: %v", err)
	}
	// removing the marker does not make it genuine: plan ids, generator,
	// campaign and verdict details still carry the synthetic signature
	if err := os.Remove(filepath.Join(ev.CaseRoot, synth.SyntheticMarker)); err != nil {
		t.Fatal(err)
	}
	if _, err := export.Run(o); export.CodeOf(err) != export.ESyntheticMislabeled {
		t.Fatalf("de-marked synthetic source: %v", err)
	}
	o.AllowSynthetic = true
	res, err := export.Run(o)
	if err != nil || res.Kind != bundle.KindSyntheticTest {
		t.Fatalf("de-marked synthetic source exported as %s: %v", res.Kind, err)
	}
}

func TestCanaryExportHasNoLeak(t *testing.T) {
	ev := evidence(t, synth.CanaryOptions)
	out := filepath.Join(t.TempDir(), "bundle")
	if _, err := export.Run(opts(ev, out)); err != nil {
		t.Fatal(err)
	}
	var corpus bytes.Buffer
	_ = filepath.Walk(filepath.Join(out, "brain"), func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			b, _ := os.ReadFile(p)
			corpus.Write(b)
		}

		return nil
	})
	if hits := leakscan.Scan(corpus.Bytes(), synth.CanaryTokens()); len(hits) > 0 {
		t.Fatalf("canary tokens in the exported Brain partition: %v", hits)
	}
	ev2, _ := os.ReadFile(filepath.Join(out, "evaluator", "cases", synth.CanaryCaseID+".json"))
	if !bytes.Contains(ev2, []byte(synth.CanaryCaseID)) {
		t.Fatal("canary case not exported to the evaluator partition (test would be vacuous)")
	}
}

func TestPathAuthorization(t *testing.T) {
	ev := evidence(t, synth.Default)
	base := func() export.Options { return opts(ev, filepath.Join(t.TempDir(), "bundle")) }
	outsideCase := t.TempDir()
	if err := os.Symlink(outsideCase, filepath.Join(ev.Root, "escape")); err != nil {
		t.Fatal(err)
	}
	day9 := filepath.Join(t.TempDir(), "day9-ops", "copy")
	_ = os.MkdirAll(day9, 0o755)
	cases := map[string]struct {
		mutate func(o *export.Options)
		code   string
	}{
		"no-evidence-root":    {func(o *export.Options) { o.EvidenceRoot = "" }, export.EProtectedSource},
		"unauthorized-root":   {func(o *export.Options) { o.EvidenceRoot = filepath.Dir(ev.CaseRoot) + "/case" }, export.EProtectedSource},
		"day9-named-root":     {func(o *export.Options) { o.EvidenceRoot = day9 }, export.EProtectedSource},
		"case-symlink-escape": {func(o *export.Options) { o.CaseRoot = filepath.Join(ev.Root, "escape") }, export.EProtectedSource},
		"case-outside-root":   {func(o *export.Options) { o.CaseRoot = outsideCase }, export.EProtectedSource},
		"out-inside-source":   {func(o *export.Options) { o.Out = filepath.Join(ev.Root, "bundle") }, export.EOutputOverlap},
		"out-inside-repo":     {func(o *export.Options) { o.Out = filepath.Join(testkit.ModuleRoot(), "bundle-x") }, export.EOutputOverlap},
		"root-is-protected":   {func(o *export.Options) { o.ProtectedRoots = []string{ev.Root} }, export.EProtectedSource},
		"out-not-empty":       {func(o *export.Options) { o.Out = ev.CaseRoot }, export.EOutputOverlap},
		"out-overlaps-protect": {func(o *export.Options) {
			d := t.TempDir()
			o.ProtectedRoots = []string{d}
			o.Out = filepath.Join(d, "b")
		}, export.EOutputOverlap},
	}
	for name, c := range cases {
		o := base()
		c.mutate(&o)
		if _, err := export.Run(o); export.CodeOf(err) != c.code {
			t.Errorf("%s: got %v, want %s", name, err, c.code)
		}
	}
	if _, err := os.Stat(filepath.Join(testkit.ModuleRoot(), "bundle-x")); err == nil {
		t.Fatal("an export was written inside the repository")
	}
}

func TestSourceRefusals(t *testing.T) {
	type tc struct {
		mutate func(ev synth.Evidence) error
		code   string
		cause  string
	}
	slot := func(ev synth.Evidence, i int) string {
		return filepath.Join(ev.CaseRoot, "episodes", []string{"P000001", "P000002"}[i])
	}
	rewrite := func(p string, f func([]byte) []byte) error {
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		_ = os.Chmod(p, 0o644)

		return os.WriteFile(p, f(b), 0o644)
	}
	cases := map[string]tc{
		"unclassified-file": {func(ev synth.Evidence) error {
			return os.WriteFile(filepath.Join(ev.CaseRoot, "notes.txt"), []byte("x"), 0o644)
		}, export.EUnclassifiedPath, ""},
		"symlink-in-case": {func(ev synth.Evidence) error {
			return os.Symlink("/etc/hostname", filepath.Join(ev.CaseRoot, "evaluator-private", "link"))
		}, export.EUnsafeSource, ""},
		"stage-seal-tampered": {func(ev synth.Evidence) error {
			m, _ := filepath.Glob(filepath.Join(slot(ev, 1), "run", "dataset", "*.json"))
			return rewrite(m[0], func(b []byte) []byte { return append(b, ' ') })
		}, export.ESealMismatch, ""},
		"consumed-file-unsealed": {func(ev synth.Evidence) error {
			return rewrite(filepath.Join(slot(ev, 0), "SHA256SUMS"), func(b []byte) []byte {
				var keep []string
				for _, l := range strings.Split(string(b), "\n") {
					if !strings.Contains(l, "GUARD-RESULT.json") && l != "" {
						keep = append(keep, l)
					}
				}

				return []byte(strings.Join(keep, "\n") + "\n")
			})
		}, export.EUnsealedEvidence, ""},
		"missing-dq": {func(ev synth.Evidence) error {
			return os.Remove(filepath.Join(ev.CaseRoot, "evaluator-private", "P000002", "external-dq", "out", "dq.json"))
		}, export.EMissingRecord, ""},
		"case-result-other-episode": {func(ev synth.Evidence) error {
			return rewrite(ev.CaseResult, func(b []byte) []byte { return bytes.Replace(b, []byte(ev.ArenaIDs[1]), []byte(ev.ArenaIDs[0]), 1) })
		}, export.EIdentityMismatch, ""},
		"q01-tampered-outcome": {func(ev synth.Evidence) error {
			return rewrite(filepath.Join(ev.CaseRoot, "evaluator-private", "P000002", "q01", "Q01-VERDICT.json"), func(b []byte) []byte {
				return bytes.Replace(b, []byte(`"status": "PASS"`), []byte(`"status": "FAIL"`), 1)
			})
		}, export.ERecordRefused, science.EQ01Inconsistent},
		"q01-not-bound-to-case-result": {func(ev synth.Evidence) error {
			return rewrite(filepath.Join(ev.CaseRoot, "evaluator-private", "P000002", "q01", "Q01-VERDICT.json"), func(b []byte) []byte {
				return bytes.Replace(b, []byte(`"synthetic_effect": 1`), []byte(`"synthetic_effect": 2`), 1)
			})
		}, export.ERecordRefused, science.EDigestMismatch},
		"experiment-truth-remediation": {func(ev synth.Evidence) error {
			return rewrite(filepath.Join(ev.CaseRoot, "evaluator-private", "P000002", "experiment-truth", ev.ArenaIDs[1]+".json"), func(b []byte) []byte {
				return bytes.Replace(b, []byte(`"brain_remediation_under_test": "NO"`), []byte(`"brain_remediation_under_test": "YES"`), 1)
			})
		}, export.ERecordRefused, science.EInvalidRecord},
		"dq-bytes-rebound": {func(ev synth.Evidence) error {
			return rewrite(filepath.Join(ev.CaseRoot, "evaluator-private", "P000001", "external-dq", "out", "dq.json"), func(b []byte) []byte { return append(b, ' ') })
		}, export.ERecordRefused, science.EDigestMismatch},
		"one-slot-only": {func(ev synth.Evidence) error { return os.RemoveAll(slot(ev, 0)) }, export.EUnbalancedCase, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ev := evidence(t, synth.Default)
			if err := c.mutate(ev); err != nil {
				t.Fatal(err)
			}
			_, err := export.Run(opts(ev, filepath.Join(t.TempDir(), "bundle")))
			if export.CodeOf(err) != c.code {
				t.Fatalf("got %v, want %s", err, c.code)
			}
			if c.cause != "" && science.CodeOf(err) != c.cause {
				t.Fatalf("cause %q, want %s (%v)", science.CodeOf(err), c.cause, err)
			}
		})
	}
}

func TestResourceLimitIsNotCorruption(t *testing.T) {
	ev := evidence(t, synth.Default)
	o := opts(ev, filepath.Join(t.TempDir(), "bundle"))
	o.Limits.MaxEntryBytes = 4096
	_, err := export.Run(o)
	if export.CodeOf(err) != export.EResourceLimit {
		t.Fatalf("budget refusal: %v", err)
	}
	var e *export.Error
	if !errors.As(err, &e) || !strings.Contains(e.Detail, "max_entry_bytes") {
		t.Fatalf("refusal does not name its limit: %v", err)
	}
}

// TestExportWithOracle: the pinned oracle verifies the synthetic archives
// on a scratch copy; the kind stays SYNTHETIC_TEST.
func TestExportWithOracle(t *testing.T) {
	bin := oracle.Bin()
	if bin == "" {
		if os.Getenv(oracle.EnvRequire) == "1" {
			t.Fatal("ODYS_REQUIRE_ORACLE=1 but ODYS_ORACLE_BIN is not set")
		}
		t.Skip("SKIPPED: ODYS_ORACLE_BIN not set")
	}
	ev := evidence(t, synth.Default)
	o := opts(ev, filepath.Join(t.TempDir(), "bundle"))
	o.OracleBin = bin
	before, _ := archivetest.TreeState(ev.Root)
	res, err := export.Run(o)
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != bundle.KindSyntheticTest || res.Provenance.Oracle.Status != "PASS" || len(res.Provenance.Oracle.Results) != 2 {
		t.Fatalf("kind %s oracle %+v", res.Kind, res.Provenance.Oracle)
	}
	// the oracle's identity is recorded for a release binding: arena tree,
	// the exact ORACLE.json digest, both binaries, and the results digest
	// that the evaluator server recomputes
	op := res.Provenance.Oracle
	rec, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Clean(bin)), "ORACLE.json"))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := evalplane.OracleResultsSHA256(op.Results)
	if len(op.ArenaTree) != 40 || op.RecordSHA256 != hex.EncodeToString(func() []byte { h := sha256.Sum256(rec); return h[:] }()) || len(op.Binaries) != 2 || op.ResultsSHA256 != want || want == "" {
		t.Fatalf("oracle identity not recorded: %+v", op)
	}
	if after, _ := archivetest.TreeState(ev.Root); after != before {
		t.Fatal("oracle run touched the evidence copy")
	}
}

// TestStreamedStressEvidenceExports: an evidence tree whose BrainViews were
// generated and archived by streaming (never held whole) exports through
// the streaming verifier and projector, with the pinned oracle when it is
// available, and the Brain plane serves it.
func TestStreamedStressEvidenceExports(t *testing.T) {
	small := synth.Stress{Name: "stress-export", Seed: 11, Services: 39, TracesPerStep: 6, SampleRatio: 0.5}
	ev, err := synth.WriteStressEvidence(filepath.Join(t.TempDir(), "ev"), small)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "bundle")
	o := opts(ev, out)
	o.OracleBin = os.Getenv("ODYS_ORACLE_BIN")
	res, err := export.Run(o)
	if err != nil {
		t.Fatal(err)
	}
	if o.OracleBin != "" && res.Provenance.Oracle.Status != "PASS" {
		t.Fatalf("oracle: %+v", res.Provenance.Oracle)
	}
	s, err := brainplane.Open(out, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

// TestOracleRecordIsStrict: the oracle build record beside the binaries is
// decoded strictly and must carry the whole oracle identity a release
// binding commits to (40-hex arena revision and tree); anything else refuses
// the export before any binary is run.
func TestOracleRecordIsStrict(t *testing.T) {
	ev := evidence(t, synth.Default)
	const rev, tree = "614ed667c29a4ca94f823b64965d1bf25f6b3009", "5555555555555555555555555555555555555555"
	good := `{"schema":"odys.oracle.v1","arena_revision":"` + rev + `","arena_tree":"` + tree + `","go_version":"go1.24.7","build_flags":"-trimpath","binaries":{"episode-archive":"` + strings.Repeat("a", 64) + `","episode-inspect":"` + strings.Repeat("b", 64) + `"}}`
	for name, rec := range map[string]string{
		"unknown field":      strings.Replace(good, `"build_flags"`, `"extra":1,"build_flags"`, 1),
		"missing arena_tree": strings.Replace(good, `"arena_tree":"`+tree+`",`, ``, 1),
		"short revision":     strings.Replace(good, rev, "614ed667", 1),
		"duplicate key":      strings.Replace(good, `"go_version"`, `"schema":"odys.oracle.v1","go_version"`, 1),
	} {
		dir := t.TempDir()
		bin := filepath.Join(dir, "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, b := range []string{"episode-archive", "episode-inspect"} {
			if err := os.WriteFile(filepath.Join(bin, b), []byte("not run"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "ORACLE.json"), []byte(rec), 0o644); err != nil {
			t.Fatal(err)
		}
		o := opts(ev, filepath.Join(t.TempDir(), "bundle"))
		o.OracleBin = bin
		_, err := export.Run(o)
		if export.CodeOf(err) != export.EOracleRequired {
			t.Errorf("%s: %v, want %s", name, err, export.EOracleRequired)
		}
	}
}
