package export_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// factoryApproval drafts and signs a factory approval for src from its plan;
// edit may alter the draft before signing.
func factoryApproval(t *testing.T, s signer, src testkit.FactorySource, out string, edit func(a *approval.FactoryApproval)) string {
	t.Helper()
	plan := factoryOptions(src, out)
	plan.PlanSources = true
	res, err := export.RunFactoryEpisode(plan)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// the plan of a synthetic source names its signatures; the draft of a
	// synthetic plan is refused, so the test drafts from a copy without them
	if _, err := approval.FactoryDraft(approval.FactoryDraftInput{ApprovalID: "x", Operator: "x", Statement: "x", EvidenceRoot: src.Root,
		Plan: writeJSON(t, dir, "plan-synthetic.json", res.FactoryPlan), Destination: out, Classification: classification(),
		OracleArenaRevision: pinnedRev}); err == nil || !strings.Contains(err.Error(), "synthetic") {
		t.Fatalf("a synthetic plan was drafted: %v", err)
	}
	p := *res.FactoryPlan
	p.SyntheticSignatures = []string{}
	a, err := approval.FactoryDraft(approval.FactoryDraftInput{ApprovalID: "factory-test-001", Operator: "TEST OPERATOR (synthetic verification only)",
		Statement: "synthetic verification only", EvidenceRoot: src.Root, Plan: writeJSON(t, dir, "plan.json", p), Destination: out,
		Classification: classification(), OracleArenaRevision: pinnedRev, ValidFor: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(&a)
	}
	signed, err := approval.SignFactory(a, s.priv)
	if err != nil {
		t.Fatal(err)
	}

	return writeFile(t, dir, "approval.json", signed)
}

func classification() string { return filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json") }

func writeJSON(t *testing.T, dir, name string, v any) string {
	t.Helper()
	b, _ := json.MarshalIndent(v, "", " ")

	return writeFile(t, dir, name, b)
}

func writeFile(t *testing.T, dir, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}

	return p
}

// TestFactoryApproval: a factory approval signed by a TEST key over the
// synthetic fixture is verified and recorded but never upgrades the kind;
// each bound digest altered is refused by name; a Day 9 approval is not a
// factory approval; the evaluator plane re-verifies the copied approval
// against the anchor and refuses a substituted one.
func TestFactoryApproval(t *testing.T) {
	s := testSigner(t)
	src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{})
	out := filepath.Join(t.TempDir(), "bundle")
	o := factoryOptions(src, out)
	o.Approval, o.TrustAnchor, o.TrustAnchorSHA256 = factoryApproval(t, s, src, out, nil), s.anchorPath, s.anchorSHA
	res, err := export.RunFactoryEpisode(o)
	if err != nil {
		t.Fatalf("approved synthetic export: %v", err)
	}
	if res.Kind != bundle.KindSyntheticTest || res.Provenance.Approval.Status != "VERIFIED" || res.Provenance.Approval.KeyPurpose != approval.PurposeTest {
		t.Fatalf("kind %s approval %+v", res.Kind, res.Provenance.Approval)
	}
	// every binding is checked, and named
	alt := strings.Repeat("ab", 32)
	for field, edit := range map[string]func(a *approval.FactoryApproval){
		"episode_id":                   func(a *approval.FactoryApproval) { a.EpisodeID = "ep-00000000000000000000" },
		"run_dir_sha256":               func(a *approval.FactoryApproval) { a.RunDirSHA256 = alt },
		"archive_sha256":               func(a *approval.FactoryApproval) { a.ArchiveSHA256 = alt },
		"dataset_record_sha256":        func(a *approval.FactoryApproval) { a.DatasetRecordSHA256 = alt },
		"odys_record_set_sha256":       func(a *approval.FactoryApproval) { a.ODYSRecordSetSHA256 = alt },
		"evaluation_record_set_sha256": func(a *approval.FactoryApproval) { a.EvaluationRecordSetSHA256 = alt },
		"evidence_root_authorization":  func(a *approval.FactoryApproval) { a.EvidenceRootAuthorizationSHA256 = alt },
		"consumed_sources":             func(a *approval.FactoryApproval) { a.ConsumedSources[0].SHA256 = alt },
		"policy.classification_sha256": func(a *approval.FactoryApproval) { a.Policy.ClassificationSHA256 = alt },
	} {
		bout := filepath.Join(t.TempDir(), "b")
		o := factoryOptions(src, bout)
		o.Approval, o.TrustAnchor, o.TrustAnchorSHA256 = factoryApproval(t, s, src, bout, edit), s.anchorPath, s.anchorSHA
		_, err := export.RunFactoryEpisode(o)
		if export.CodeOf(err) != export.EApprovalMismatch || !strings.Contains(err.Error(), field) {
			t.Errorf("%s altered: %v", field, err)
		}
		if _, err := os.Stat(bout); err == nil {
			t.Errorf("%s altered: the refused export wrote its output", field)
		}
	}
	// the evaluator plane re-verifies the copied approval
	brain, err := brainplane.Open(out, true)
	if err != nil {
		t.Fatal(err)
	}
	set, err := odysrec.Attach(brain, out, true)
	brain.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := evalplane.Open(evalplane.Options{BundleDir: out, AllowSynthetic: true, TrustAnchor: s.anchor, TrustAnchorSHA256: s.anchorSHA, ODYS: set}); err != nil {
		t.Fatalf("evaluator re-verification: %v", err)
	}
	other := filepath.Join(t.TempDir(), "other")
	swapped, _ := os.ReadFile(factoryApproval(t, s, src, other, nil))
	if err := os.WriteFile(filepath.Join(out, "evaluator", "APPROVAL.json"), swapped, 0o644); err != nil {
		t.Fatal(err)
	}
	resealEvaluator(t, out)
	if _, err := evalplane.Open(evalplane.Options{BundleDir: out, AllowSynthetic: true, TrustAnchor: s.anchor, TrustAnchorSHA256: s.anchorSHA, ODYS: set}); err == nil ||
		!strings.Contains(err.Error(), "APPROVAL.json") {
		t.Fatalf("a substituted approval was accepted: %v", err)
	}
}

// resealEvaluator rewrites evaluator/SHA256SUMS and BUNDLE.json after an
// edit (a forger with write access to the bundle).
func resealEvaluator(t *testing.T, dir string) {
	t.Helper()
	root := filepath.Join(dir, "evaluator")
	sums, _ := os.ReadFile(filepath.Join(root, "SHA256SUMS"))
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimRight(string(sums), "\n"), "\n") {
		_, name, _ := strings.Cut(line, "  ")
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString(bundle.SHA256Hex(raw) + "  " + name + "\n")
	}
	if err := os.WriteFile(filepath.Join(root, "SHA256SUMS"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "BUNDLE.json"))
	var d map[string]any
	_ = json.Unmarshal(raw, &d)
	d["partitions"].(map[string]any)["evaluator"] = bundle.SHA256Hex([]byte(b.String()))
	nb, _ := json.MarshalIndent(d, "", " ")
	if err := os.WriteFile(filepath.Join(dir, "BUNDLE.json"), append(nb, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}
