package export

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
)

// TestGenuineFactoryEpisodeTestAuthority exports one genuine sealed Factory
// V2 episode under TEST authority. It runs only when the operator
// names an isolated copy (never the Factory store in place):
//
//	ODYS_PHASE_H_SOURCE   evidence root of the copy (ODYS-EVIDENCE-ROOT.json, factory/, odys/, pack/)
//	ODYS_PHASE_H_EPISODE  the arena episode id
//	ODYS_PHASE_H_OUT      bundle directory to create
//	ODYS_ORACLE_BIN       pinned oracle bin directory (scripts/build-oracle.sh)
//	ODYS_PHASE_H_KEYS     disposable directory for the TEST approval key and anchor (outside any checkout)
//	ODYS_EXPORT_EVIDENCE_CLASS optional: RESHAPED_QUALIFICATION_STORE (FactoryOptions.EvidenceClass)
//	ODYS_EXPORT_EVIDENCE_LABEL optional: the bundle's evidence label (FactoryOptions.EvidenceLabel), shown on both origins
//	ODYS_EXPORT_LABEL     optional: the approval id, operator and statement name this evidence source (e.g. a
//	                      reshaped qualification store, not an installed release); default: the built-in TEST AUTHORITY labels
//
// The approval key is a disposable TEST-purpose key; the exporter's
// required purpose is switched to TEST for this test only. The bundle is
// SEALED_EXPORT under TEST authority: its provenance records the TEST
// purpose, and only a TEST deployment would serve it. The same approval is
// first refused under the production rule (OPERATOR required).
func TestGenuineFactoryEpisodeTestAuthority(t *testing.T) {
	srcRoot, ep, out, bin, keys := os.Getenv("ODYS_PHASE_H_SOURCE"), os.Getenv("ODYS_PHASE_H_EPISODE"), os.Getenv("ODYS_PHASE_H_OUT"),
		os.Getenv("ODYS_ORACLE_BIN"), os.Getenv("ODYS_PHASE_H_KEYS")
	if srcRoot == "" || ep == "" || out == "" || bin == "" || keys == "" {
		t.Skip("ODYS_PHASE_H_SOURCE, ODYS_PHASE_H_EPISODE, ODYS_PHASE_H_OUT, ODYS_ORACLE_BIN and ODYS_PHASE_H_KEYS name the genuine TEST-authority run")
	}
	home, _ := os.UserHomeDir()
	modRoot, _ := filepath.Abs(filepath.Join("..", ".."))
	classification := filepath.Join(modRoot, "CLASSIFICATION.json")
	base := FactoryOptions{EvidenceRoot: srcRoot, Episode: filepath.Join(srcRoot, "factory"), ODYS: filepath.Join(srcRoot, "odys"),
		Pack: filepath.Join(srcRoot, "pack"), EpisodeID: ep, Out: out, Classification: classification, OracleBin: bin,
		ProtectedRoots: []string{filepath.Join(home, "factory-store")}, EvidenceLabel: os.Getenv("ODYS_EXPORT_EVIDENCE_LABEL"),
		EvidenceClass: os.Getenv("ODYS_EXPORT_EVIDENCE_CLASS")}
	plan := base
	plan.PlanSources = true
	res, err := RunFactoryEpisode(plan)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	pb, _ := json.MarshalIndent(res.FactoryPlan, "", " ")
	planPath := filepath.Join(keys, "factory-plan.json")
	must(t, os.WriteFile(planPath, pb, 0o600))
	sk, ak, err := approval.GenerateKey("odys TEST authority (disposable)", approval.PurposeTest, time.Now().Add(24*time.Hour))
	must(t, err)
	kb, _ := approval.MarshalSigningKey(sk)
	keyPath := filepath.Join(keys, "test-approval-key.json")
	must(t, os.WriteFile(keyPath, kb, 0o600))
	_, priv, err := approval.LoadSigningKey(keyPath)
	must(t, err)
	anchorBytes, _ := approval.MarshalAnchor(ak)
	anchorPath := filepath.Join(keys, "test-anchor.json")
	must(t, os.WriteFile(anchorPath, anchorBytes, 0o644))
	oracleRec := filepath.Join(filepath.Dir(filepath.Clean(bin)), "ORACLE.json")
	approvalID, operator := "phase-h-test-authority-001", "TEST AUTHORITY (Phase H, lane C, disposable)"
	statement := "TEST AUTHORITY: offline Phase H export of one genuine sealed Factory V2 episode; not a production approval"
	if label := os.Getenv("ODYS_EXPORT_LABEL"); label != "" {
		approvalID, operator = "si3-dual-cadence-test-authority-001", "TEST AUTHORITY (SI3 decision 3, disposable)"
		statement = "TEST AUTHORITY: offline dual-cadence export of " + label + "; not a production approval"
	}
	a, err := approval.FactoryDraft(approval.FactoryDraftInput{ApprovalID: approvalID, Operator: operator,
		Statement: statement, EvidenceRoot: srcRoot,
		Plan: planPath, Destination: out, Classification: classification, OracleRecord: oracleRec, ValidFor: 2 * time.Hour})
	must(t, err)
	signed, err := approval.SignFactory(a, priv)
	must(t, err)
	approvalPath := filepath.Join(keys, "factory-approval.json")
	must(t, os.WriteFile(approvalPath, signed, 0o600))
	run := base
	run.Approval, run.TrustAnchor, run.TrustAnchorSHA256 = approvalPath, anchorPath, sha256Hex(anchorBytes)

	// production rule: a TEST key never authorizes a SEALED_EXPORT
	if _, err := RunFactoryEpisode(run); CodeOf(err) != EUntrustedKey {
		t.Fatalf("TEST key under the production rule: %v, want %s", err, EUntrustedKey)
	}
	if entries, _ := os.ReadDir(out); len(entries) != 0 {
		t.Fatalf("a refused export wrote %d entries", len(entries))
	}

	saved := factoryApprovalPurpose
	factoryApprovalPurpose = func() string { return approval.PurposeTest }
	t.Cleanup(func() { factoryApprovalPurpose = saved })
	res, err = RunFactoryEpisode(run)
	if err != nil {
		t.Fatalf("TEST-authority export: %v", err)
	}
	if res.Kind != bundle.KindSealedExport || res.Provenance.Approval.KeyPurpose != approval.PurposeTest || res.Provenance.Oracle.Status != "PASS" {
		t.Fatalf("result %s, approval %+v, oracle %s", res.Kind, res.Provenance.Approval, res.Provenance.Oracle.Status)
	}
	sum, _ := json.MarshalIndent(map[string]any{"bundle_id": res.BundleID, "bundle_kind": res.Kind, "export_kind": res.Provenance.ExportKind,
		"episodes": res.Episodes, "checks": res.Provenance.Checks, "oracle": res.Provenance.Oracle, "approval": res.Provenance.Approval,
		"kind_reason": res.Provenance.KindReason, "stats": res.Stats, "trust_anchor_sha256": sha256Hex(anchorBytes)}, "", " ")
	must(t, os.WriteFile(filepath.Join(keys, "EXPORT-RESULT.json"), sum, 0o600))
	t.Logf("%s", sum)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
