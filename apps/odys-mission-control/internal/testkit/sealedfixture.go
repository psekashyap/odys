package testkit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
)

// FixtureMark is written into every relabelled record of a sealed-shaped
// fixture so it can never be mistaken for evidence.
const FixtureMark = "TEST FIXTURE, NOT EVIDENCE"

// Sealed is a SEALED_EXPORT-shaped TEST FIXTURE: a LABELLED SYNTHETIC
// pipeline bundle, approved with a disposable TEST-purpose key, then
// relabelled to the shape a release-mode server requires. Its scientific
// records are synthetic, its oracle identity is fabricated and its approval
// is TEST authority: it exists only so tests can exercise the evaluator
// server's release enforcement. It is TEST-ONLY. No production binary can
// serve it: serving a SEALED_EXPORT needs a PRODUCTION deployment, and a
// PRODUCTION deployment requires an OPERATOR approval, which this fixture
// does not have.
type Sealed struct {
	Dir             string
	Descriptor      bundle.Descriptor
	DescriptorBytes []byte
	BundleID        string
	AnchorBytes     []byte
	AnchorSHA256    string
	// Facts are what the fixture's own records establish (the anchor is the
	// one the fixture was approved under).
	Facts evalbind.Facts
}

// FixtureOracle is the fabricated oracle identity every sealed fixture
// records (40-hex git objects and 64-hex digests of fixed labels).
var FixtureOracle = evalbind.Oracle{
	ArenaRevision:        "614ed667c29a4ca94f823b64965d1bf25f6b3009",
	ArenaTree:            strings.Repeat("5", 40),
	OracleRecordSHA256:   labelSHA("fixture oracle record"),
	EpisodeInspectSHA256: labelSHA("fixture episode-inspect"),
	EpisodeArchiveSHA256: labelSHA("fixture episode-archive"),
	ParityStatus:         evalbind.ParityPass,
}

func labelSHA(label string) string {
	s := sha256.Sum256([]byte(FixtureMark + ": " + label))

	return hex.EncodeToString(s[:])
}

// SealedFixture builds the fixture under dir (which must not exist).
func SealedFixture(t testing.TB, dir string) Sealed {
	t.Helper()
	must := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	scratch := t.TempDir()
	ev, err := synth.WriteEvidence(filepath.Join(scratch, "evidence"), synth.Default)
	must(err)
	classification := filepath.Join(ModuleRoot(), "CLASSIFICATION.json")
	base := export.Options{EvidenceRoot: ev.Root, CaseRoot: ev.CaseRoot, CaseResult: ev.CaseResult, Out: dir,
		AllowSynthetic: true, Classification: classification}
	// the consumed-source plan the operator would review and sign
	plan := base
	plan.PlanSources = true
	res, err := export.Run(plan)
	must(err)
	planBytes, _ := json.Marshal(res.Plan)
	planPath := filepath.Join(scratch, "consumed.json")
	must(os.WriteFile(planPath, planBytes, 0o644))
	// a disposable TEST-purpose approval key, held in memory; its anchor is
	// written apart from the evidence and the bundle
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
	a, err := approval.Draft(approval.DraftInput{ApprovalID: "test-fixture-approval-001", Operator: "TEST OPERATOR (" + FixtureMark + ")",
		Statement: FixtureMark + ": synthetic verification only, not an evidence approval", EvidenceRoot: ev.Root, CaseRoot: ev.CaseRoot,
		CaseResult: ev.CaseResult, Destination: dir, Classification: classification, ConsumedSources: planPath,
		OracleArenaRevision: FixtureOracle.ArenaRevision, ValidFor: time.Hour})
	must(err)
	signed, err := approval.Sign(a, priv)
	must(err)
	approvalPath := filepath.Join(scratch, "approval.json")
	must(os.WriteFile(approvalPath, signed, 0o644))
	run := base
	run.Approval, run.TrustAnchor, run.TrustAnchorSHA256 = approvalPath, anchorPath, anchorSHA
	if _, err := export.Run(run); err != nil {
		t.Fatal(err)
	}
	s := Sealed{Dir: dir, AnchorBytes: anchorBytes, AnchorSHA256: anchorSHA}
	s.relabel(t)

	return s
}

// relabel turns the LABELLED SYNTHETIC export into the SEALED_EXPORT shape:
// manifests not synthetic, episode origins SEALED_ARCHIVE, provenance of a
// sealed, oracle-checked export (fabricated), both partitions re-sealed and
// the descriptor rewritten. Every relabelled record carries FixtureMark.
func (s *Sealed) relabel(t testing.TB) {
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
	// brain partition
	var bm bundle.BrainManifest
	rewrite("brain/BRAIN-MANIFEST.json", &bm)
	bm.Synthetic = false
	write("brain/BRAIN-MANIFEST.json", bm)
	for _, ep := range bm.Episodes {
		p := filepath.Join(s.Dir, "brain", "episodes", ep, "EPISODE.json")
		raw, err := os.ReadFile(p)
		must(err)
		from, to := []byte(`"kind":"SYNTHETIC_FIXTURE"`), []byte(`"kind":"SEALED_ARCHIVE"`)
		if bytes.Count(raw, from) != 1 {
			t.Fatalf("%s: origin kind not found exactly once", p)
		}
		must(os.WriteFile(p, bytes.Replace(raw, from, to, 1), 0o644))
	}
	// evaluator partition
	var em evalplane.Manifest
	rewrite("evaluator/EVAL-MANIFEST.json", &em)
	em.Synthetic = false
	write("evaluator/EVAL-MANIFEST.json", em)
	if len(em.Cases) != 1 {
		t.Fatalf("fixture has %d cases, want 1", len(em.Cases))
	}
	var ids []string
	for _, ce := range em.Cases[0].Episodes {
		var e evalplane.Episode
		rewrite("evaluator/episodes/"+ce.EpisodeID+".json", &e)
		e.OriginKind = "SEALED_ARCHIVE"
		write("evaluator/episodes/"+ce.EpisodeID+".json", e)
		ids = append(ids, ce.EpisodeID)
	}
	sort.Strings(ids)
	var prov evalplane.ExportProvenance
	rewrite("evaluator/PROVENANCE.json", &prov)
	if prov.Approval.Status != "VERIFIED" || prov.Approval.KeyPurpose != approval.PurposeTest {
		t.Fatalf("fixture approval not verified under a TEST key: %+v", prov.Approval)
	}
	prov.BundleKind = bundle.KindSealedExport
	prov.KindReason = FixtureMark + ": relabelled synthetic export for release-enforcement tests"
	prov.SyntheticSignatures = []string{}
	results := []evalplane.Check{
		{Check: "oracle P000001", Result: "PASS", Detail: FixtureMark + ": fabricated parity result"},
		{Check: "oracle P000002", Result: "PASS", Detail: FixtureMark + ": fabricated parity result"},
	}
	resultsSHA, err := evalplane.OracleResultsSHA256(results)
	must(err)
	prov.Oracle = evalplane.OracleProvenance{Status: "PASS", ArenaRevision: FixtureOracle.ArenaRevision, ArenaTree: FixtureOracle.ArenaTree,
		RecordSHA256: FixtureOracle.OracleRecordSHA256, Binaries: map[string]string{"episode-archive": FixtureOracle.EpisodeArchiveSHA256,
			"episode-inspect": FixtureOracle.EpisodeInspectSHA256}, Results: results, ResultsSHA256: resultsSHA}
	write("evaluator/PROVENANCE.json", prov)
	// re-seal both partitions from disk, in the writer's format
	for _, part := range []string{bundle.PartitionBrain, bundle.PartitionEvaluator} {
		must(reseal(filepath.Join(s.Dir, part)))
	}
	sums := func(part string) string {
		b, err := os.ReadFile(filepath.Join(s.Dir, part, "SHA256SUMS"))
		must(err)
		return sha256Hex(b)
	}
	var d bundle.Descriptor
	rewrite("BUNDLE.json", &d)
	d.BundleKind, d.Synthetic, d.CreatedBy = bundle.KindSealedExport, false, FixtureMark+": "+d.CreatedBy
	d.Partitions.Brain, d.Partitions.Evaluator = sums(bundle.PartitionBrain), sums(bundle.PartitionEvaluator)
	raw, err := json.Marshal(d)
	must(err)
	must(os.WriteFile(filepath.Join(s.Dir, "BUNDLE.json"), raw, 0o644))
	s.Descriptor, s.DescriptorBytes, s.BundleID = d, raw, sha256Hex(raw)
	provRaw, err := os.ReadFile(filepath.Join(s.Dir, "evaluator", "PROVENANCE.json"))
	must(err)
	apRaw, err := os.ReadFile(filepath.Join(s.Dir, "evaluator", export.ApprovalMember))
	must(err)
	oracle := FixtureOracle
	oracle.ParityResultSHA256 = resultsSHA
	s.Facts = evalbind.Facts{CaseID: em.Cases[0].CaseID, EpisodeIDs: ids, ProvenanceSHA256: sha256Hex(provRaw),
		ApprovalSHA256: sha256Hex(apRaw), ApprovalID: prov.Approval.ApprovalID, ApprovalKeyID: prov.Approval.KeyID,
		ApprovalAnchorSHA256: s.AnchorSHA256, ClassificationSHA256: prov.ClassificationSHA, Oracle: oracle}
}

// ResealFixture re-seals a sealed fixture whose evaluator or brain files a
// test edited: both SHA256SUMS are recomputed from disk and BUNDLE.json is
// rewritten with the new partition digests (kind and flags unchanged). It
// returns the new descriptor, its exact bytes, the bundle id and the
// provenance and approval digests the bundle now carries; the other facts
// are unchanged.
func ResealFixture(t testing.TB, dir string) Sealed {
	t.Helper()
	must := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	for _, part := range []string{bundle.PartitionBrain, bundle.PartitionEvaluator} {
		must(reseal(filepath.Join(dir, part)))
	}
	read := func(rel string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		must(err)
		return b
	}
	var d bundle.Descriptor
	must(json.Unmarshal(read("BUNDLE.json"), &d))
	d.Partitions.Brain, d.Partitions.Evaluator = sha256Hex(read("brain/SHA256SUMS")), sha256Hex(read("evaluator/SHA256SUMS"))
	raw, err := json.Marshal(d)
	must(err)
	must(os.WriteFile(filepath.Join(dir, "BUNDLE.json"), raw, 0o644))
	s := Sealed{Dir: dir, Descriptor: d, DescriptorBytes: raw, BundleID: sha256Hex(raw)}
	s.Facts.ProvenanceSHA256 = sha256Hex(read("evaluator/PROVENANCE.json"))
	if ap, err := os.ReadFile(filepath.Join(dir, "evaluator", export.ApprovalMember)); err == nil {
		s.Facts.ApprovalSHA256 = sha256Hex(ap)
	}

	return s
}

// reseal rewrites <part>/SHA256SUMS from the files on disk, sorted by path,
// in bundle.Writer's format.
func reseal(part string) error {
	var names []string
	err := filepath.WalkDir(part, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(part, p)
		rel = filepath.ToSlash(rel)
		if rel != "SHA256SUMS" {
			names = append(names, rel)
		}

		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(names)
	var sums bytes.Buffer
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(part, filepath.FromSlash(n)))
		if err != nil {
			return err
		}
		fmt.Fprintf(&sums, "%s  %s\n", sha256Hex(b), n)
	}

	return os.WriteFile(filepath.Join(part, "SHA256SUMS"), sums.Bytes(), 0o644)
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}
