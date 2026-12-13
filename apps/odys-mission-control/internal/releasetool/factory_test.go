package releasetool_test

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/releasetool"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// FACTORY_V2_EPISODE release facts. TEST FIXTURES and disposable TEST keys
// only (testkit.SealedFactoryFixture); everything is written to test
// temporary directories.

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		dst := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func editJSON(t *testing.T, path string, v any, edit func()) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
	edit()
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// replaceApproval installs raw as the bundle's approval as a forger with
// write access would: the provenance records its digest, both partitions
// are re-sealed and the descriptor rewritten.
func replaceApproval(t *testing.T, dir string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "evaluator", export.ApprovalMember), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	var p evalplane.ExportProvenance
	editJSON(t, filepath.Join(dir, "evaluator", "PROVENANCE.json"), &p, func() { p.Approval.ApprovalSHA256 = bundle.SHA256Hex(raw) })
	testkit.ResealFixture(t, dir)
}

func wantRefused(t *testing.T, name string, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: %v, want a refusal containing %q", name, err, want)
	}
}

// TestFactoryEpisodeBundleFacts: the release tool derives, from a
// FACTORY_V2_EPISODE SEALED_EXPORT, the facts the fixture's records
// establish: case_id the arena episode id, episode_ids the one opaque Brain
// id. The TEST-authority
// fixture binds only in a TEST environment; PRODUCTION requires OPERATOR.
func TestFactoryEpisodeBundleFacts(t *testing.T) {
	fx := testkit.SealedFactoryFixture(t, filepath.Join(t.TempDir(), "sealed"))
	now := time.Now()
	f, d, raw, err := releasetool.BundleFacts(fx.Dir, fx.AnchorBytes, now, "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f, fx.Facts) || d.BundleKind != bundle.KindSealedExport || bundle.SHA256Hex(raw) != fx.BundleID {
		t.Fatalf("facts %+v\nwant %+v", f, fx.Facts)
	}
	if f.CaseID != fx.Source.EpisodeID || len(f.EpisodeIDs) != 1 || f.EpisodeIDs[0] == f.CaseID {
		t.Fatalf("case_id %s episode_ids %v (arena id %s)", f.CaseID, f.EpisodeIDs, fx.Source.EpisodeID)
	}
	// parity with the evaluator plane's facts (evalplane.(*Store).Facts) is
	// checked on the genuine bundle (TestGenuineFactoryReleaseFacts): this
	// fixture's bundle-bound ODYS records stay SYNTHETIC, which a
	// SEALED_EXPORT evaluator plane never attaches
	_, _, _, err = releasetool.BundleFacts(fx.Dir, fx.AnchorBytes, now, "PRODUCTION")
	wantRefused(t, "TEST key in a PRODUCTION environment", err, "the PRODUCTION environment requires OPERATOR")
}

// TestFactoryEpisodeBundleFactsRefusals: every binding of the factory
// approval and every agreement between the bundle's records is enforced.
func TestFactoryEpisodeBundleFactsRefusals(t *testing.T) {
	fx := testkit.SealedFactoryFixture(t, filepath.Join(t.TempDir(), "sealed"))
	day9 := testkit.SealedFixture(t, filepath.Join(t.TempDir(), "day9"))
	now := time.Now()
	fresh := func() string {
		d := filepath.Join(t.TempDir(), "b")
		copyTree(t, fx.Dir, d)
		return d
	}
	forge := func(edit func(a *approval.FactoryApproval)) []byte {
		a := fx.Approval
		a.ConsumedSources = append([]approval.SourceDigest(nil), fx.Approval.ConsumedSources...)
		edit(&a)
		b, err := approval.SignFactory(a, fx.Priv)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	facts := func(dir string, anchor []byte) error {
		_, _, _, err := releasetool.BundleFacts(dir, anchor, now, "TEST")
		return err
	}
	// control: an identical approval re-signed with the same key (ed25519
	// is deterministic: the same bytes) is accepted
	{
		d := fresh()
		replaceApproval(t, d, forge(func(a *approval.FactoryApproval) {}))
		if err := facts(d, fx.AnchorBytes); err != nil {
			t.Fatalf("control: %v", err)
		}
	}
	cases := map[string]struct {
		edit func(d string)
		want string
	}{
		"tampered approval (no reseal)": {func(d string) {
			p := filepath.Join(d, "evaluator", export.ApprovalMember)
			b, _ := os.ReadFile(p)
			b[len(b)/2] ^= 1
			_ = os.WriteFile(p, b, 0o644)
		}, "APPROVAL.json"},
		"tampered approval signature (resealed)": {func(d string) {
			b, _ := os.ReadFile(filepath.Join(d, "evaluator", export.ApprovalMember))
			var s approval.Signed
			_ = json.Unmarshal(b, &s)
			sig, _ := base64.StdEncoding.DecodeString(s.Signature)
			sig[0] ^= 1
			s.Signature = base64.StdEncoding.EncodeToString(sig)
			nb, _ := json.MarshalIndent(s, "", " ")
			replaceApproval(t, d, nb)
		}, "signature does not verify"},
		"approval of another episode": {func(d string) {
			replaceApproval(t, d, forge(func(a *approval.FactoryApproval) { a.EpisodeID = "ep-00000000000000000000" }))
		}, "approves an episode other than the bundle's"},
		"approval of another archive": {func(d string) {
			replaceApproval(t, d, forge(func(a *approval.FactoryApproval) { a.ArchiveSHA256 = strings.Repeat("ab", 32) }))
		}, "the same one archive"},
		"approval of another run directory": {func(d string) {
			replaceApproval(t, d, forge(func(a *approval.FactoryApproval) { a.RunDirSHA256 = strings.Repeat("ab", 32) }))
		}, "run directory"},
		"approval of another dataset record": {func(d string) {
			replaceApproval(t, d, forge(func(a *approval.FactoryApproval) { a.DatasetRecordSHA256 = strings.Repeat("ab", 32) }))
		}, "dataset record"},
		"approval of other consumed sources": {func(d string) {
			replaceApproval(t, d, forge(func(a *approval.FactoryApproval) { a.ConsumedSources[0].SHA256 = strings.Repeat("ab", 32) }))
		}, "consumed sources"},
		"approval of another classification": {func(d string) {
			replaceApproval(t, d, forge(func(a *approval.FactoryApproval) { a.Policy.ClassificationSHA256 = strings.Repeat("ab", 32) }))
		}, "classification"},
		"evaluator manifest names another case (arena episode)": {func(d string) {
			var m evalplane.Manifest
			editJSON(t, filepath.Join(d, "evaluator", "EVAL-MANIFEST.json"), &m, func() { m.Factory.ArenaEpisodeID = "ep-00000000000000000000" })
			testkit.ResealFixture(t, d)
		}, "approves an episode other than the bundle's"},
		"a Day 9 approval in a factory bundle": {func(d string) {
			b, _ := os.ReadFile(filepath.Join(day9.Dir, "evaluator", export.ApprovalMember))
			replaceApproval(t, d, b)
		}, "as a " + approval.FactorySchema + " approval"},
		"the Brain manifest drops the export kind": {func(d string) {
			var bm bundle.BrainManifest
			editJSON(t, filepath.Join(d, "brain", "BRAIN-MANIFEST.json"), &bm, func() { bm.ExportKind = "" })
			testkit.ResealFixture(t, d)
		}, "disagree on the export kind"},
		"provenance drops the export kind": {func(d string) {
			var p evalplane.ExportProvenance
			editJSON(t, filepath.Join(d, "evaluator", "PROVENANCE.json"), &p, func() { p.ExportKind = "" })
			testkit.ResealFixture(t, d)
		}, "disagree on the export kind"},
		"synthetic signatures under a SEALED_EXPORT descriptor": {func(d string) {
			var p evalplane.ExportProvenance
			editJSON(t, filepath.Join(d, "evaluator", "PROVENANCE.json"), &p, func() { p.SyntheticSignatures = []string{"SYNTHETIC FIXTURE"} })
			testkit.ResealFixture(t, d)
		}, "signature-free SEALED_EXPORT"},
		"no oracle parity PASS": {func(d string) {
			var p evalplane.ExportProvenance
			editJSON(t, filepath.Join(d, "evaluator", "PROVENANCE.json"), &p, func() { p.Oracle.Status = "NOT_RUN" })
			testkit.ResealFixture(t, d)
		}, "oracle parity PASS"},
		"a case placed beside the episode": {func(d string) {
			var m evalplane.Manifest
			editJSON(t, filepath.Join(d, "evaluator", "EVAL-MANIFEST.json"), &m, func() {
				m.Cases = []evalplane.Case{{CaseID: "case-x", Episodes: []evalplane.CaseEpisode{{EpisodeID: m.Factory.EpisodeID, Slot: "P000001", Arm: evalplane.ArmHealthy}}}}
			})
			testkit.ResealFixture(t, d)
		}, "exactly its one episode and no case"},
	}
	for name, c := range cases {
		d := fresh()
		c.edit(d)
		wantRefused(t, name, facts(d, fx.AnchorBytes), c.want)
	}
	// a Day 9 approval verified against its own anchor is still not a
	// factory approval
	{
		d := fresh()
		b, _ := os.ReadFile(filepath.Join(day9.Dir, "evaluator", export.ApprovalMember))
		replaceApproval(t, d, b)
		wantRefused(t, "Day 9 approval, Day 9 anchor", facts(d, day9.AnchorBytes), "as a "+approval.FactorySchema+" approval")
	}
	// the reverse: a factory approval in a Day 9 bundle
	{
		d := filepath.Join(t.TempDir(), "d9")
		copyTree(t, day9.Dir, d)
		b, _ := os.ReadFile(filepath.Join(fx.Dir, "evaluator", export.ApprovalMember))
		replaceApproval(t, d, b)
		wantRefused(t, "factory approval in a Day 9 bundle", facts(d, fx.AnchorBytes), "does not verify against the anchor")
	}
	// a SYNTHETIC_TEST factory export is never released, with or without
	// a verified approval
	{
		src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{})
		out := filepath.Join(t.TempDir(), "syn")
		if _, err := export.RunFactoryEpisode(export.FactoryOptions{EvidenceRoot: src.Root, Episode: src.Factory, ODYS: src.ODYS, Pack: src.Pack,
			EpisodeID: src.EpisodeID, Out: out, AllowSynthetic: true, Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")}); err != nil {
			t.Fatal(err)
		}
		wantRefused(t, "SYNTHETIC_TEST factory export", facts(out, fx.AnchorBytes), "only a SEALED_EXPORT can be released")
	}
}

// TestFactoryApprovalSigningDomain: a factory approval record signed in
// the Day 9 signing domain (or a Day 9 record in the factory domain) never
// verifies, with the same key and the same bytes.
func TestFactoryApprovalSigningDomain(t *testing.T) {
	sk, ak, err := approval.GenerateKey("odys-test-domain ("+testkit.FixtureMark+")", approval.PurposeTest, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	seed, _ := base64.StdEncoding.DecodeString(sk.PrivateKey)
	priv := ed25519.NewKeyFromSeed(seed)
	anchorRaw, _ := approval.MarshalAnchor(ak)
	anchor, _, err := approval.ParseAnchor(anchorRaw, bundle.SHA256Hex(anchorRaw))
	if err != nil {
		t.Fatal(err)
	}
	fx := testkit.SealedFactoryFixture(t, filepath.Join(t.TempDir(), "sealed"))
	a := fx.Approval
	good, err := approval.SignFactory(a, priv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := anchor.VerifyFactory(good, time.Time{}); err != nil {
		t.Fatalf("control: %v", err)
	}
	var s approval.Signed
	if err := json.Unmarshal(good, &s); err != nil {
		t.Fatal(err)
	}
	day9Domain := append([]byte(approval.Schema+"\x00"), s.Approval...)
	cross, _ := json.Marshal(approval.Signed{Approval: s.Approval, Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, day9Domain))})
	if _, err := anchor.VerifyFactory(cross, time.Time{}); err == nil || !strings.Contains(err.Error(), "signature does not verify") {
		t.Fatalf("a factory record signed in the Day 9 domain verified: %v", err)
	}
	bare, _ := json.Marshal(approval.Signed{Approval: s.Approval, Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, s.Approval))})
	if _, err := anchor.VerifyFactory(bare, time.Time{}); err == nil {
		t.Fatal("a factory record signed without a domain verified")
	}
	if _, err := anchor.VerifyAttestation(good, time.Now()); err == nil {
		t.Fatal("a factory approval verified as a Day 9 attestation")
	}
}
