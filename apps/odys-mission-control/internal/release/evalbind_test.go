package release_test

import (
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
)

// TestEvaluatorBinding covers the approval transplant (independent review
// C-1): the evaluator-only binding names the case, episodes, provenance,
// approval and oracle a release covers, and the signed release commits to
// it. A binding from another release, or any edited field, is refused.
func TestEvaluatorBinding(t *testing.T) {
	a := newFixture(t)
	va, err := a.verify(t)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := evalbind.Verify(canon(t, a.bind), va); err != nil {
		t.Fatalf("valid binding refused: %v", err)
	}

	// B: a second valid release for another case under the same key
	b := newFixture(t)
	b.rel.ReleaseID, b.rel.Sequence = "rel-test-0002", 8
	b.bind.ReleaseID, b.bind.CaseID, b.bind.Nonce = "rel-test-0002", "canary-case-91d2", hexOf("nonce-b")
	b.commit(t)
	if _, err := release.VerifyRelease(b.releaseRaw(t), b.keyset(t), b.pin(), release.PolicyForTests, now); err != nil {
		t.Fatal(err)
	}
	_, err = evalbind.Verify(canon(t, b.bind), va)
	wantCode(t, "B's binding under A's release (transplant)", err, release.CodeBinding)

	edits := []struct {
		name string
		edit func(b *evalbind.Binding)
		code release.Code
	}{
		{"case id", func(b *evalbind.Binding) { b.CaseID = "canary-case-91d2" }, release.CodeBinding},
		{"episode added", func(b *evalbind.Binding) {
			b.EpisodeIDs = append(b.EpisodeIDs, "ep-ffffffffffffffffffff")
		}, release.CodeBinding},
		{"provenance", func(b *evalbind.Binding) { b.ProvenanceSHA256 = hexOf("forged provenance") }, release.CodeBinding},
		{"approval", func(b *evalbind.Binding) { b.ApprovalSHA256 = hexOf("transplanted approval") }, release.CodeBinding},
		{"approval anchor", func(b *evalbind.Binding) { b.ApprovalAnchorSHA256 = hexOf("attacker anchor") }, release.CodeBinding},
		{"oracle record", func(b *evalbind.Binding) { b.Oracle.OracleRecordSHA256 = hexOf("self-vouching oracle") }, release.CodeBinding},
		{"nonce", func(b *evalbind.Binding) { b.Nonce = hexOf("guess") }, release.CodeBinding},
		{"another release id", func(b *evalbind.Binding) { b.ReleaseID = "rel-test-0009" }, release.CodeBinding},
		{"episodes unsorted", func(b *evalbind.Binding) { b.EpisodeIDs[0], b.EpisodeIDs[1] = b.EpisodeIDs[1], b.EpisodeIDs[0] }, release.CodeMalformed},
		{"episode duplicated", func(b *evalbind.Binding) { b.EpisodeIDs[1] = b.EpisodeIDs[0] }, release.CodeMalformed},
		{"no episodes", func(b *evalbind.Binding) { b.EpisodeIDs = []string{} }, release.CodeMalformed},
		{"oracle parity not PASS", func(b *evalbind.Binding) { b.Oracle.ParityStatus = "NOT_RUN" }, release.CodeMalformed},
		{"short arena revision", func(b *evalbind.Binding) { b.Oracle.ArenaRevision = "614ed667" }, release.CodeMalformed},
	}
	for _, e := range edits {
		bind := a.bind
		bind.EpisodeIDs = append([]string(nil), a.bind.EpisodeIDs...)
		e.edit(&bind)
		_, err := evalbind.Verify(canon(t, bind), va)
		wantCode(t, e.name, err, e.code)
	}
	// even an edit the release re-commits to needs a new release signature
	edited := newFixture(t)
	sig := signDomain(t, edited.rk, release.ReleaseSchema, edited.rel)
	edited.bind.CaseID = "canary-case-91d2"
	edited.commit(t)
	resigned := canon(t, release.SignedRelease{Release: edited.rel, Signature: sig})
	_, err = release.VerifyRelease(resigned, edited.keyset(t), edited.pin(), release.PolicyForTests, now)
	wantCode(t, "re-committed without re-signing", err, release.CodeSignature)

	_, err = evalbind.Verify(canon(t, a.bind), &release.VerifiedRelease{})
	wantCode(t, "unverified release", err, release.CodePolicy)
	_, err = evalbind.Verify(canon(t, a.bind), nil)
	wantCode(t, "no release", err, release.CodePolicy)
}

// TestVerifiedBindingImmutable: the verified binding is returned as a copy.
func TestVerifiedBindingImmutable(t *testing.T) {
	f := newFixture(t)
	v, err := f.verify(t)
	if err != nil {
		t.Fatal(err)
	}
	vb, err := evalbind.Verify(canon(t, f.bind), v)
	if err != nil {
		t.Fatal(err)
	}
	b := vb.Binding()
	b.EpisodeIDs[0], b.CaseID = "ep-ffffffffffffffffffff", "canary-case-91d2"
	if got := vb.Binding(); got.EpisodeIDs[0] != f.bind.EpisodeIDs[0] || got.CaseID != f.bind.CaseID {
		t.Fatal("editing the returned binding changed the verified binding")
	}
	if !vb.Verified() || (&evalbind.VerifiedBinding{}).Verified() {
		t.Fatal("Verified() does not distinguish a verified binding from a zero value")
	}
}

// TestFactoryEpisodeBinding (docs/PHASE-H-SECURITY-VALIDATION.md, task 4):
// for a FACTORY_V2_EPISODE bundle the evaluator plane's facts name the arena
// episode id as case_id and the bundle's one opaque episode id as
// episode_ids (internal/evalplane/factory.go, factoryFacts). Such a binding
// is well formed (an arena id matches the case-id pattern), verifies under
// its release and passes Check against factory-shaped facts; the two ids
// swapped, or the case id of another episode, are refused.
func TestFactoryEpisodeBinding(t *testing.T) {
	const arena, opaque = "ep-0123456789abcdef0123", "ep-fedcba9876543210fedc"
	f := newFixture(t)
	f.bind.CaseID, f.bind.EpisodeIDs = arena, []string{opaque}
	f.commit(t)
	va, err := f.verify(t)
	if err != nil {
		t.Fatal(err)
	}
	vb, err := evalbind.Verify(canon(t, f.bind), va)
	if err != nil {
		t.Fatalf("a factory-shaped binding is refused: %v", err)
	}
	b := vb.Binding()
	facts := evalbind.Facts{CaseID: arena, EpisodeIDs: []string{opaque}, ProvenanceSHA256: b.ProvenanceSHA256, ApprovalSHA256: b.ApprovalSHA256,
		ApprovalID: b.ApprovalID, ApprovalKeyID: b.ApprovalKeyID, ApprovalAnchorSHA256: b.ApprovalAnchorSHA256,
		ClassificationSHA256: b.ClassificationSHA256, Oracle: b.Oracle}
	if err := evalbind.Check(b, facts); err != nil {
		t.Fatalf("factory facts: %v", err)
	}
	swapped := facts
	swapped.CaseID, swapped.EpisodeIDs = opaque, []string{arena}
	wantCode(t, "arena and opaque ids swapped", evalbind.Check(b, swapped), release.CodeBinding)
	other := facts
	other.CaseID = "ep-0123456789abcdef0124"
	wantCode(t, "another episode's arena id", evalbind.Check(b, other), release.CodeBinding)
}
