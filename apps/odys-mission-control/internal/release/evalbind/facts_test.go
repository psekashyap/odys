package evalbind

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
)

func hexOf(label string) string {
	s := sha256.Sum256([]byte(label))

	return hex.EncodeToString(s[:])
}

func factsFixture() (Binding, Facts) {
	o := Oracle{ArenaRevision: strings.Repeat("6", 40), ArenaTree: strings.Repeat("5", 40), OracleRecordSHA256: hexOf("o"),
		EpisodeInspectSHA256: hexOf("i"), EpisodeArchiveSHA256: hexOf("r"), ParityStatus: ParityPass, ParityResultSHA256: hexOf("q")}
	f := Facts{CaseID: "synthetic-case-01", EpisodeIDs: []string{"ep-0123456789abcdef0123", "ep-abcdef0123456789abcd"},
		ProvenanceSHA256: hexOf("p"), ApprovalSHA256: hexOf("a"), ApprovalID: "approval:test:1", ApprovalKeyID: "0123456789abcdef",
		ApprovalAnchorSHA256: hexOf("anchor"), ClassificationSHA256: hexOf("c"), Oracle: o}
	b := Binding{Schema: Schema, ReleaseID: "rel-test-0001", DeploymentID: "odys-test-deploy-a", Nonce: hexOf("nonce"),
		CaseID: f.CaseID, EpisodeIDs: append([]string(nil), f.EpisodeIDs...), ProvenanceSHA256: f.ProvenanceSHA256,
		ApprovalSHA256: f.ApprovalSHA256, ApprovalID: f.ApprovalID, ApprovalKeyID: f.ApprovalKeyID,
		ApprovalAnchorSHA256: f.ApprovalAnchorSHA256, ClassificationSHA256: f.ClassificationSHA256, Oracle: o}

	return b, f
}

// TestCheckNamesEveryMismatch: a binding equal to the facts passes; every
// single-field difference is refused with a binding refusal naming the
// field, so nothing a release commits to is left uncompared.
func TestCheckNamesEveryMismatch(t *testing.T) {
	b, f := factsFixture()
	if err := Check(b, f); err != nil {
		t.Fatalf("equal facts refused: %v", err)
	}
	// facts in another order are the same facts
	g := f
	g.EpisodeIDs = []string{f.EpisodeIDs[1], f.EpisodeIDs[0]}
	if err := Check(b, g); err != nil {
		t.Fatalf("episode order should not matter: %v", err)
	}
	edits := map[string]func(*Facts){
		"case_id":                       func(f *Facts) { f.CaseID += "x" },
		"episode_ids":                   func(f *Facts) { f.EpisodeIDs = f.EpisodeIDs[:1] },
		"provenance_sha256":             func(f *Facts) { f.ProvenanceSHA256 = hexOf("P") },
		"approval_sha256":               func(f *Facts) { f.ApprovalSHA256 = hexOf("A") },
		"approval_id":                   func(f *Facts) { f.ApprovalID = "other" },
		"approval_key_id":               func(f *Facts) { f.ApprovalKeyID = "fedcba9876543210" },
		"approval_anchor_sha256":        func(f *Facts) { f.ApprovalAnchorSHA256 = hexOf("ANCHOR") },
		"classification_sha256":         func(f *Facts) { f.ClassificationSHA256 = hexOf("C") },
		"oracle.arena_revision":         func(f *Facts) { f.Oracle.ArenaRevision = strings.Repeat("7", 40) },
		"oracle.arena_tree":             func(f *Facts) { f.Oracle.ArenaTree = strings.Repeat("8", 40) },
		"oracle.oracle_record_sha256":   func(f *Facts) { f.Oracle.OracleRecordSHA256 = hexOf("O") },
		"oracle.episode_inspect_sha256": func(f *Facts) { f.Oracle.EpisodeInspectSHA256 = hexOf("I") },
		"oracle.episode_archive_sha256": func(f *Facts) { f.Oracle.EpisodeArchiveSHA256 = hexOf("R") },
		"oracle.parity_status":          func(f *Facts) { f.Oracle.ParityStatus = "FAIL" },
		"oracle.parity_result_sha256":   func(f *Facts) { f.Oracle.ParityResultSHA256 = hexOf("Q") },
	}
	for field, edit := range edits {
		g := f
		g.EpisodeIDs = append([]string(nil), f.EpisodeIDs...)
		edit(&g)
		err := Check(b, g)
		if release.CodeOf(err) != release.CodeBinding || !strings.Contains(err.Error(), field) {
			t.Errorf("%s edited: %v, want a binding refusal naming the field", field, err)
		}
	}
	// a substituted episode of the same count
	g = f
	g.EpisodeIDs = []string{f.EpisodeIDs[0], "ep-ffffffffffffffffffff"}
	if err := Check(b, g); release.CodeOf(err) != release.CodeBinding {
		t.Errorf("substituted episode: %v", err)
	}
	// duplicate facts episodes never equal a binding's unique list
	g.EpisodeIDs = []string{f.EpisodeIDs[0], f.EpisodeIDs[0]}
	if err := Check(b, g); release.CodeOf(err) != release.CodeBinding {
		t.Errorf("duplicate episodes: %v", err)
	}
}

// TestApprovalIDPatternMatchesApproval: every approval id internal/approval
// accepts can be bound (the patterns were once narrower here).
func TestApprovalIDPatternMatchesApproval(t *testing.T) {
	b, _ := factsFixture()
	for _, id := range []string{"approval:test:1", "a", strings.Repeat("x", 128), "_lead", ".dot", "-dash"} {
		b.ApprovalID = id
		if err := b.formats(); err != nil {
			t.Errorf("approval id %q refused: %v", id, err)
		}
	}
	for _, id := range []string{"", strings.Repeat("x", 129), "sp ace", "slash/"} {
		b.ApprovalID = id
		if err := b.formats(); err == nil {
			t.Errorf("approval id %q accepted", id)
		}
	}
}
