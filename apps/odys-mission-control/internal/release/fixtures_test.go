package release_test

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
)

// Every key in these tests is a disposable TEST key derived in memory from
// a labelled seed. None is ever written to disk, and none belongs to a
// PRODUCTION keyset that verifies.

var now = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

func testKey(label string) ed25519.PrivateKey {
	s := sha256.Sum256([]byte("odys-test-seed:" + label))

	return ed25519.NewKeyFromSeed(s[:])
}

func pubOf(k ed25519.PrivateKey) ed25519.PublicKey { return k.Public().(ed25519.PublicKey) }

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func ts(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

func hexOf(label string) string {
	s := sha256.Sum256([]byte(label))

	return hexString(s[:])
}

func canon(t *testing.T, v any) []byte {
	t.Helper()
	b, err := release.Canonical(v)
	if err != nil {
		t.Fatal(err)
	}

	return b
}

// signDomain signs domain + "\x00" + Canonical(v): the test-only stand-in
// for the offline Release Authority and Keyset Authority tooling.
func signDomain(t *testing.T, k ed25519.PrivateKey, domain string, v any) string {
	t.Helper()

	return b64(ed25519.Sign(k, append([]byte(domain+"\x00"), canon(t, v)...)))
}

func keyEntry(k ed25519.PrivateKey, operator string) release.Key {
	return release.Key{KeyID: release.KeyIDOf(pubOf(k)), Purpose: release.PurposeRelease, Operator: operator,
		PublicKey: b64(pubOf(k)), NotBefore: ts(now.Add(-24 * time.Hour)), NotAfter: ts(now.Add(90 * 24 * time.Hour)),
		Status: release.StatusActive, RevokedAt: ""}
}

// fixture is one TEST deployment: a Keyset Authority, a release key, a
// keyset, a release of bundle A and its evaluator binding.
type fixture struct {
	ka, rk     ed25519.PrivateKey
	ks         release.Keyset
	rel        release.Release
	bind       evalbind.Binding
	descriptor []byte
}

const deployment = "odys-test-deploy-a"

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{ka: testKey("keyset-authority"), rk: testKey("release-key-1"),
		descriptor: []byte(`{"schema":"odys.bundle.v1","bundle":"A"}`)}
	f.ks = release.Keyset{Schema: release.KeysetSchema, DeploymentID: deployment, Environment: release.EnvTest, Sequence: 3,
		IssuedAt: ts(now.Add(-time.Hour)), ExpiresAt: ts(now.Add(30 * 24 * time.Hour)),
		Keys: []release.Key{keyEntry(f.rk, "odys-test-release-authority")}}
	sum := sha256.Sum256(f.descriptor)
	f.bind = evalbind.Binding{Schema: evalbind.Schema, ReleaseID: "rel-test-0001", DeploymentID: deployment, Nonce: hexOf("nonce-a"),
		CaseID: "synthetic-case-01", EpisodeIDs: []string{"ep-0123456789abcdef0123", "ep-abcdef0123456789abcd"},
		ProvenanceSHA256: hexOf("provenance"), ApprovalSHA256: hexOf("approval"), ApprovalID: "approval-test-1",
		ApprovalKeyID: "0123456789abcdef", ApprovalAnchorSHA256: hexOf("anchor"), ClassificationSHA256: hexOf("classification"),
		Oracle: evalbind.Oracle{ArenaRevision: strings.Repeat("6", 40), ArenaTree: strings.Repeat("5", 40), OracleRecordSHA256: hexOf("oracle"),
			EpisodeInspectSHA256: hexOf("inspect"), EpisodeArchiveSHA256: hexOf("archive"), ParityStatus: evalbind.ParityPass,
			ParityResultSHA256: hexOf("parity")}}
	f.rel = release.Release{Schema: release.ReleaseSchema, ReleaseID: "rel-test-0001", DeploymentID: deployment, Sequence: 7, Supersedes: "",
		Bundle: release.BundleBinding{BundleID: hexString(sum[:]), BundleKind: release.KindSealedExport,
			BrainSeal: hexOf("brain-seal-a"), EvaluatorSeal: hexOf("evaluator-seal-a")},
		Origins:         release.Origins{Brain: "https://brain.odys.test", Evaluator: "https://eval.odys.test"},
		WebAssetsSHA256: hexOf("web"), Validity: release.Validity{IssuedAt: ts(now.Add(-time.Hour)), NotBefore: ts(now.Add(-time.Hour)),
			ExpiresAt: ts(now.Add(7 * 24 * time.Hour))}, KeyID: release.KeyIDOf(pubOf(f.rk))}
	f.commit(t)

	return f
}

func hexString(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, len(b)*2)
	for _, c := range b {
		out = append(out, digits[c>>4], digits[c&15])
	}

	return string(out)
}

// commit recomputes the release's commitment to the current binding.
func (f *fixture) commit(t *testing.T) {
	t.Helper()
	c, err := evalbind.Commitment(f.bind)
	if err != nil {
		t.Fatal(err)
	}
	f.rel.EvaluatorBindingSHA256 = c
}

func (f *fixture) keysetRaw(t *testing.T) []byte {
	t.Helper()

	return canon(t, release.SignedKeyset{Keyset: f.ks, AuthorityPub: b64(pubOf(f.ka)), Signature: signDomain(t, f.ka, release.KeysetSchema, f.ks)})
}

func (f *fixture) releaseRaw(t *testing.T) []byte {
	t.Helper()

	return canon(t, release.SignedRelease{Release: f.rel, Signature: signDomain(t, f.rk, release.ReleaseSchema, f.rel)})
}

func (f *fixture) kpin() release.KeysetPin {
	return release.KeysetPin{DeploymentID: deployment, AuthorityFingerprints: []string{release.Fingerprint(pubOf(f.ka))}, MinSequence: 2}
}

func (f *fixture) pin() release.Pin {
	return release.Pin{DeploymentID: deployment, ReleaseID: f.rel.ReleaseID, BundleID: f.rel.Bundle.BundleID, Sequence: f.rel.Sequence,
		MinSequence: 5, Origins: f.rel.Origins}
}

func (f *fixture) keyset(t *testing.T) *release.VerifiedKeyset {
	t.Helper()
	ks, err := release.VerifyKeyset(f.keysetRaw(t), f.kpin(), release.PolicyForTests, now)
	if err != nil {
		t.Fatalf("valid TEST keyset refused: %v", err)
	}

	return ks
}

func (f *fixture) verify(t *testing.T) (*release.VerifiedRelease, error) {
	t.Helper()

	return release.VerifyRelease(f.releaseRaw(t), f.keyset(t), f.pin(), release.PolicyForTests, now)
}

// wantCode fails unless err is a refusal with code.
func wantCode(t *testing.T, name string, err error, code release.Code) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: accepted, want refusal %s", name, code)
		return
	}
	if !errors.Is(err, release.Err(code)) {
		t.Errorf("%s: refused with %v, want %s", name, err, code)
	}
}
