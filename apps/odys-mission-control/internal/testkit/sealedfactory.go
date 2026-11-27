package testkit

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
)

// SealedFactory is a FACTORY_V2_EPISODE SEALED_EXPORT-shaped TEST FIXTURE:
// the LABELLED SYNTHETIC Factory fixture exported under a disposable
// TEST-purpose factory approval (verified and recorded; the export itself
// stays SYNTHETIC_TEST), then relabelled to the shape a release-mode
// server requires, exactly as SealedFixture does for a Day 9 case. Its
// records are synthetic, its oracle identity is fabricated (FixtureOracle)
// and its approval is TEST authority: it exists only so tests can exercise
// release enforcement of the kind. No production binary can serve it: a
// SEALED_EXPORT is served only under a PRODUCTION deployment, which requires
// an OPERATOR approval. The export's own TEST-authority switch is not used.
type SealedFactory struct {
	Sealed
	Source FactorySource
	// Approval is the exported factory approval as signed.
	Approval approval.FactoryApproval
	// Priv is the disposable TEST signing key, for tests that re-sign a
	// forged approval with the same identity.
	Priv ed25519.PrivateKey
}

// SealedFactoryFixture builds the fixture under dir (which must not exist).
func SealedFactoryFixture(t testing.TB, dir string) SealedFactory {
	t.Helper()
	must := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	scratch := t.TempDir()
	src := WriteFactoryFixture(t, filepath.Join(scratch, "src"), FactoryPlant{})
	classification := filepath.Join(ModuleRoot(), "CLASSIFICATION.json")
	base := export.FactoryOptions{EvidenceRoot: src.Root, Episode: src.Factory, ODYS: src.ODYS, Pack: src.Pack, EpisodeID: src.EpisodeID,
		Out: dir, AllowSynthetic: true, Classification: classification}
	plan := base
	plan.PlanSources = true
	res, err := export.RunFactoryEpisode(plan)
	must(err)
	// the draft of a synthetic plan is refused (approval.FactoryDraft); the
	// fixture drafts from a copy without the synthetic signatures, as the
	// export package's own approval tests do
	p := *res.FactoryPlan
	p.SyntheticSignatures = []string{}
	pb, err := json.Marshal(p)
	must(err)
	planPath := filepath.Join(scratch, "plan.json")
	must(os.WriteFile(planPath, pb, 0o600))
	sk, ak, err := approval.GenerateKey("odys-test-fixture-operator ("+FixtureMark+")", approval.PurposeTest, time.Now().Add(24*time.Hour))
	must(err)
	keyPath := filepath.Join(scratch, "key.json")
	kb, err := approval.MarshalSigningKey(sk)
	must(err)
	must(os.WriteFile(keyPath, kb, 0o600))
	_, priv, err := approval.LoadSigningKey(keyPath)
	must(err)
	anchorBytes, err := approval.MarshalAnchor(ak)
	must(err)
	anchorPath := filepath.Join(scratch, "anchor.json")
	must(os.WriteFile(anchorPath, anchorBytes, 0o644))
	anchorSHA := sha256Hex(anchorBytes)
	a, err := approval.FactoryDraft(approval.FactoryDraftInput{ApprovalID: "test-fixture-factory-approval-001", Operator: "TEST OPERATOR (" + FixtureMark + ")",
		Statement: FixtureMark + ": synthetic verification only, not an evidence approval", EvidenceRoot: src.Root, Plan: planPath,
		Destination: dir, Classification: classification, OracleArenaRevision: FixtureOracle.ArenaRevision, ValidFor: time.Hour})
	must(err)
	signed, err := approval.SignFactory(a, priv)
	must(err)
	approvalPath := filepath.Join(scratch, "approval.json")
	must(os.WriteFile(approvalPath, signed, 0o644))
	run := base
	run.Approval, run.TrustAnchor, run.TrustAnchorSHA256 = approvalPath, anchorPath, anchorSHA
	if _, err := export.RunFactoryEpisode(run); err != nil {
		t.Fatal(err)
	}
	a.KeyID = sk.KeyID
	s := SealedFactory{Sealed: Sealed{Dir: dir, AnchorBytes: anchorBytes, AnchorSHA256: anchorSHA}, Source: src, Approval: a, Priv: priv}
	s.relabelFactory(t)

	return s
}

// relabelFactory turns the LABELLED SYNTHETIC factory export into the
// SEALED_EXPORT shape: manifests not synthetic, the chunk-store episode
// origin SEALED_ARCHIVE, the provenance of a sealed, oracle-checked export
// (fabricated, FixtureMark), both partitions re-sealed and the descriptor
// rewritten.
func (s *SealedFactory) relabelFactory(t testing.TB) {
	t.Helper()
	must := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	rewrite := func(rel string, v any) {
		raw, err := os.ReadFile(filepath.Join(s.Dir, rel))
		must(err)
		must(json.Unmarshal(raw, v))
	}
	write := func(rel string, v any) {
		b, err := json.MarshalIndent(v, "", " ")
		must(err)
		must(os.WriteFile(filepath.Join(s.Dir, rel), append(b, '\n'), 0o644))
	}
	var bm bundle.BrainManifest
	rewrite("brain/BRAIN-MANIFEST.json", &bm)
	bm.Synthetic = false
	write("brain/BRAIN-MANIFEST.json", bm)
	if bm.ExportKind != bundle.ExportKindFactoryEpisode || len(bm.Episodes) != 1 {
		t.Fatalf("not a factory export: %s, %d episodes", bm.ExportKind, len(bm.Episodes))
	}
	p := filepath.Join(s.Dir, "brain", "episodes", bm.Episodes[0], "EPISODE.json")
	raw, err := os.ReadFile(p)
	must(err)
	from, to := []byte(`"kind":"SYNTHETIC_FIXTURE"`), []byte(`"kind":"SEALED_ARCHIVE"`)
	if bytes.Count(raw, from) != 1 {
		t.Fatalf("%s: origin kind not found exactly once", p)
	}
	must(os.WriteFile(p, bytes.Replace(raw, from, to, 1), 0o644))
	// the bundle-bound ODYS records and their replay index stay SYNTHETIC
	// (sealed, content-stamped records are never relabelled): a reader of
	// them needs allowSynthetic, which keeps this fixture visibly synthetic
	var em evalplane.Manifest
	rewrite("evaluator/EVAL-MANIFEST.json", &em)
	em.Synthetic = false
	write("evaluator/EVAL-MANIFEST.json", em)
	if em.Factory == nil || len(em.Cases) != 0 {
		t.Fatal("factory evaluator manifest expected")
	}
	var prov evalplane.ExportProvenance
	rewrite("evaluator/PROVENANCE.json", &prov)
	if prov.Approval.Status != "VERIFIED" || prov.Approval.KeyPurpose != approval.PurposeTest || prov.ExportKind != bundle.ExportKindFactoryEpisode {
		t.Fatalf("fixture approval not verified under a TEST key: %+v", prov.Approval)
	}
	prov.BundleKind = bundle.KindSealedExport
	prov.KindReason = FixtureMark + ": relabelled synthetic factory export for release-enforcement tests"
	prov.SyntheticSignatures = []string{}
	results := []evalplane.Check{{Check: "oracle " + em.Factory.ArenaEpisodeID, Result: "PASS", Detail: FixtureMark + ": fabricated parity result"}}
	resultsSHA, err := evalplane.OracleResultsSHA256(results)
	must(err)
	prov.Oracle = evalplane.OracleProvenance{Status: "PASS", ArenaRevision: FixtureOracle.ArenaRevision, ArenaTree: FixtureOracle.ArenaTree,
		RecordSHA256: FixtureOracle.OracleRecordSHA256, Binaries: map[string]string{"episode-archive": FixtureOracle.EpisodeArchiveSHA256,
			"episode-inspect": FixtureOracle.EpisodeInspectSHA256}, Results: results, ResultsSHA256: resultsSHA}
	write("evaluator/PROVENANCE.json", prov)
	r := ResealFixture(t, s.Dir)
	var d bundle.Descriptor
	rewrite("BUNDLE.json", &d)
	d.BundleKind, d.Synthetic, d.CreatedBy = bundle.KindSealedExport, false, FixtureMark+": "+d.CreatedBy
	braw, err := json.Marshal(d)
	must(err)
	must(os.WriteFile(filepath.Join(s.Dir, "BUNDLE.json"), braw, 0o644))
	s.Descriptor, s.DescriptorBytes, s.BundleID = d, braw, sha256Hex(braw)
	oracle := FixtureOracle
	oracle.ParityResultSHA256 = resultsSHA
	s.Facts = evalbind.Facts{CaseID: em.Factory.ArenaEpisodeID, EpisodeIDs: []string{em.Factory.EpisodeID}, ProvenanceSHA256: r.Facts.ProvenanceSHA256,
		ApprovalSHA256: r.Facts.ApprovalSHA256, ApprovalID: prov.Approval.ApprovalID, ApprovalKeyID: prov.Approval.KeyID,
		ApprovalAnchorSHA256: s.AnchorSHA256, ClassificationSHA256: prov.ClassificationSHA, Oracle: oracle}
}
