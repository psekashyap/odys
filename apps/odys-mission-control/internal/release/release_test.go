package release_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
)

// TestValidFixture: the TEST deployment verifies end to end, so every
// refusal below is caused by the one change it makes.
func TestValidFixture(t *testing.T) {
	f := newFixture(t)
	v, err := f.verify(t)
	if err != nil {
		t.Fatalf("valid release refused: %v", err)
	}
	if err := v.BindBundle(f.descriptor, release.KindSealedExport, f.rel.Bundle.BrainSeal, f.rel.Bundle.EvaluatorSeal); err != nil {
		t.Fatalf("released bundle refused: %v", err)
	}
	if err := v.BindWebAssets(f.rel.WebAssetsSHA256); err != nil {
		t.Fatalf("released web assets refused: %v", err)
	}
	if !v.ExpiresAt().Equal(now.Add(7 * 24 * time.Hour)) {
		t.Fatalf("expiry %v", v.ExpiresAt())
	}
}

// TestCanonicalDecoding: anything but the exact canonical bytes is refused,
// at every nesting level, before any field is trusted.
func TestCanonicalDecoding(t *testing.T) {
	f := newFixture(t)
	good := string(f.keysetRaw(t))
	var indented bytes.Buffer
	_ = json.Indent(&indented, []byte(good), "", " ")
	once := func(old, new string) string {
		if !strings.Contains(good, old) {
			t.Fatalf("fixture lacks %q", old)
		}
		return strings.Replace(good, old, new, 1)
	}
	cases := []struct {
		name string
		raw  string
		code release.Code
	}{
		{"empty", "", release.CodeMalformed},
		{"top-level array", "[" + good + "]", release.CodeMalformed},
		{"indented", indented.String(), release.CodeNoncanonical},
		{"trailing newline", good + "\n", release.CodeNoncanonical},
		{"trailing data", good + "{}", release.CodeMalformed},
		{"byte-order mark", "\xef\xbb\xbf" + good, release.CodeMalformed},
		{"invalid UTF-8", once(`"odys-test-release-authority"`, "\"odys-test-\xff\""), release.CodeMalformed},
		{"key order", once(`{"keyset":`, `{"authority_pub":"x","keyset":`), release.CodeDuplicateKey},
		{"duplicate top-level key", once(`"signature":`, `"signature":"x","signature":`), release.CodeDuplicateKey},
		{"case-variant key", once(`"signature":`, `"Signature":`), release.CodeUnknownKey},
		{"Unicode-fold key", once(`"signature":`, `"ſignature":`), release.CodeUnknownKey},
		{"unknown key", once(`{"keyset":`, `{"note":"x","keyset":`), release.CodeUnknownKey},
		{"missing key", once(`,"signature":`, `,"x":`), release.CodeUnknownKey},
		{"nested duplicate", once(`"purpose":"RELEASE"`, `"purpose":"RELEASE","purpose":"RELEASE"`), release.CodeDuplicateKey},
		{"nested unknown", once(`"purpose":"RELEASE"`, `"purpose":"RELEASE","scope":"all"`), release.CodeUnknownKey},
		{"escaped character", once(`"RELEASE"`, `"\u0052ELEASE"`), release.CodeNoncanonical},
		{"float sequence", once(`"sequence":3`, `"sequence":3.0`), release.CodeMalformed},
		{"exponent sequence", once(`"sequence":3`, `"sequence":3e0`), release.CodeMalformed},
		{"oversized", good + strings.Repeat(" ", release.MaxDocumentBytes), release.CodeMalformed},
	}
	for _, c := range cases {
		_, err := release.VerifyKeyset([]byte(c.raw), f.kpin(), release.PolicyForTests, now)
		wantCode(t, c.name, err, c.code)
	}
	// a missing key is refused as such when nothing replaces it
	var m map[string]json.RawMessage
	_ = json.Unmarshal([]byte(good), &m)
	delete(m, "signature")
	missing, _ := release.Canonical(struct {
		Keyset       json.RawMessage `json:"keyset"`
		AuthorityPub json.RawMessage `json:"authority_pub"`
	}{m["keyset"], m["authority_pub"]})
	_, err := release.VerifyKeyset(missing, f.kpin(), release.PolicyForTests, now)
	wantCode(t, "missing signature", err, release.CodeMissingKey)
}

// TestKeysetAuthority: only the pinned Keyset Authority grants RELEASE
// purpose, over the exact keyset, for the pinned deployment, never
// rolling back below the pinned sequence.
func TestKeysetAuthority(t *testing.T) {
	raw := func(f *fixture, t *testing.T) []byte { return f.keysetRaw(t) }
	cases := []struct {
		name string
		mut  func(t *testing.T, f *fixture) ([]byte, release.KeysetPin)
		code release.Code
	}{
		{"authority not pinned", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			p := f.kpin()
			p.AuthorityFingerprints = []string{hexOf("another authority")}
			return raw(f, t), p
		}, release.CodeUnknownSigner},
		{"signature bit flip", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			s := release.SignedKeyset{Keyset: f.ks, AuthorityPub: b64(pubOf(f.ka)), Signature: signDomain(t, f.ka, release.KeysetSchema, f.ks)}
			sig := []byte(s.Signature)
			sig[3] ^= 1
			s.Signature = string(sig)
			return canon(t, s), f.kpin()
		}, release.CodeSignature},
		{"signed under the release domain", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			return canon(t, release.SignedKeyset{Keyset: f.ks, AuthorityPub: b64(pubOf(f.ka)), Signature: signDomain(t, f.ka, release.ReleaseSchema, f.ks)}), f.kpin()
		}, release.CodeSignature},
		{"signed under the evidence-approval domain", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			return canon(t, release.SignedKeyset{Keyset: f.ks, AuthorityPub: b64(pubOf(f.ka)), Signature: signDomain(t, f.ka, "odys.evidence-approval.v1", f.ks)}), f.kpin()
		}, release.CodeSignature},
		{"keyset edited after signing", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			sig := signDomain(t, f.ka, release.KeysetSchema, f.ks)
			f.ks.Keys = append(f.ks.Keys, keyEntry(testKey("intruder"), "odys-test-intruder"))
			return canon(t, release.SignedKeyset{Keyset: f.ks, AuthorityPub: b64(pubOf(f.ka)), Signature: sig}), f.kpin()
		}, release.CodeSignature},
		{"non-canonical base64 signature", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			sig := strings.TrimRight(signDomain(t, f.ka, release.KeysetSchema, f.ks), "=")
			return canon(t, release.SignedKeyset{Keyset: f.ks, AuthorityPub: b64(pubOf(f.ka)), Signature: sig}), f.kpin()
		}, release.CodeSignature},
		{"another deployment", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			f.ks.DeploymentID = "odys-test-deploy-b"
			return raw(f, t), f.kpin()
		}, release.CodeDeploymentMismatch},
		{"sequence rolled back", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			f.ks.Sequence = 1
			return raw(f, t), f.kpin()
		}, release.CodeKeysetRollback},
		{"keyset expired", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			f.ks.IssuedAt, f.ks.ExpiresAt = ts(now.Add(-48*time.Hour)), ts(now.Add(-time.Hour))
			return raw(f, t), f.kpin()
		}, release.CodeKeysetExpired},
		{"keyset issued in the future", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			f.ks.IssuedAt = ts(now.Add(time.Hour))
			return raw(f, t), f.kpin()
		}, release.CodeKeysetExpired},
		{"key purpose OPERATOR", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			f.ks.Keys[0].Purpose = "OPERATOR"
			return raw(f, t), f.kpin()
		}, release.CodeWrongPurpose},
		{"key id not derived from the key", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			f.ks.Keys[0].KeyID = "0000000000000000"
			return raw(f, t), f.kpin()
		}, release.CodeMalformed},
		{"authority key listed as a RELEASE key", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			f.ks.Keys = append(f.ks.Keys, keyEntry(f.ka, "odys-test-release-authority"))
			return raw(f, t), f.kpin()
		}, release.CodeWrongPurpose},
		{"public key listed twice", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			f.ks.Keys = append(f.ks.Keys, f.ks.Keys[0])
			return raw(f, t), f.kpin()
		}, release.CodeDuplicateKey},
		{"revoked key without revoked_at", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			f.ks.Keys[0].Status = release.StatusRevoked
			return raw(f, t), f.kpin()
		}, release.CodeMalformed},
		{"unknown status", func(t *testing.T, f *fixture) ([]byte, release.KeysetPin) {
			f.ks.Keys[0].Status = "SUSPENDED"
			return raw(f, t), f.kpin()
		}, release.CodeMalformed},
	}
	for _, c := range cases {
		f := newFixture(t)
		r, p := c.mut(t, f)
		_, err := release.VerifyKeyset(r, p, release.PolicyForTests, now)
		wantCode(t, c.name, err, c.code)
	}
	f := newFixture(t)
	_, err := release.VerifyKeyset(f.keysetRaw(t), f.kpin(), release.Policy{}, now)
	wantCode(t, "zero policy", err, release.CodePolicy)
	_, err = release.VerifyKeyset(f.keysetRaw(t), f.kpin(), release.PolicyForTests, time.Time{})
	wantCode(t, "no clock", err, release.CodeNoClock)
	_, err = release.VerifyKeyset(f.keysetRaw(t), release.KeysetPin{DeploymentID: deployment}, release.PolicyForTests, now)
	wantCode(t, "no pinned authority", err, release.CodePolicy)
}

// TestTestAuthorityNeverProduction: TEST authority cannot produce production
// trust. Production() is the only run-time policy; it refuses TEST
// keysets and the TEST operator namespace, and relabelling breaks the
// Keyset Authority's signature.
func TestTestAuthorityNeverProduction(t *testing.T) {
	f := newFixture(t)
	_, err := release.VerifyKeyset(f.keysetRaw(t), f.kpin(), release.Production(), now)
	wantCode(t, "TEST keyset under Production", err, release.CodeTestAuthority)

	// relabelled to PRODUCTION after signing: the signature no longer holds
	sig := signDomain(t, f.ka, release.KeysetSchema, f.ks)
	f.ks.Environment = release.EnvProduction
	relabelled := canon(t, release.SignedKeyset{Keyset: f.ks, AuthorityPub: b64(pubOf(f.ka)), Signature: sig})
	_, err = release.VerifyKeyset(relabelled, f.kpin(), release.Production(), now)
	wantCode(t, "relabelled keyset", err, release.CodeSignature)

	// even re-signed as PRODUCTION, a TEST-namespace operator is refused
	_, err = release.VerifyKeyset(f.keysetRaw(t), f.kpin(), release.Production(), now)
	wantCode(t, "TEST operator in a PRODUCTION keyset", err, release.CodeTestAuthority)

	// and the TEST policy refuses PRODUCTION material (symmetry)
	_, err = release.VerifyKeyset(f.keysetRaw(t), f.kpin(), release.PolicyForTests, now)
	wantCode(t, "PRODUCTION keyset under the TEST policy", err, release.CodeTestAuthority)

	// a release verified against a TEST keyset can never be checked under
	// Production
	g := newFixture(t)
	_, err = release.VerifyRelease(g.releaseRaw(t), g.keyset(t), g.pin(), release.Production(), now)
	wantCode(t, "TEST keyset reused under Production", err, release.CodePolicy)
}

// TestReleaseRefusals: each signer, signature, validity, kind and pin
// defect is refused with its own code.
func TestReleaseRefusals(t *testing.T) {
	cases := []struct {
		name string
		mut  func(t *testing.T, f *fixture) []byte
		pin  func(f *fixture) release.Pin
		code release.Code
	}{
		{"signer not in the keyset", func(t *testing.T, f *fixture) []byte {
			other := testKey("unlisted")
			f.rel.KeyID = release.KeyIDOf(pubOf(other))
			return canon(t, release.SignedRelease{Release: f.rel, Signature: signDomain(t, other, release.ReleaseSchema, f.rel)})
		}, nil, release.CodeUnknownSigner},
		{"signed by the keyset authority", func(t *testing.T, f *fixture) []byte {
			f.rel.KeyID = release.KeyIDOf(pubOf(f.ka))
			return canon(t, release.SignedRelease{Release: f.rel, Signature: signDomain(t, f.ka, release.ReleaseSchema, f.rel)})
		}, nil, release.CodeUnknownSigner},
		{"revoked key", func(t *testing.T, f *fixture) []byte {
			f.ks.Keys[0].Status, f.ks.Keys[0].RevokedAt = release.StatusRevoked, ts(now.Add(-time.Minute))
			return f.releaseRaw(t)
		}, nil, release.CodeRevoked},
		{"key expired now", func(t *testing.T, f *fixture) []byte {
			f.ks.Keys[0].NotAfter = ts(now.Add(-time.Minute))
			f.rel.Validity.IssuedAt, f.rel.Validity.NotBefore = ts(now.Add(-2*time.Hour)), ts(now.Add(-2*time.Hour))
			return f.releaseRaw(t)
		}, nil, release.CodeKeyExpired},
		{"backdated before the key existed", func(t *testing.T, f *fixture) []byte {
			f.rel.Validity.IssuedAt, f.rel.Validity.NotBefore = ts(now.Add(-48*time.Hour)), ts(now.Add(-48*time.Hour))
			return f.releaseRaw(t)
		}, nil, release.CodeKeyNotYetValid},
		{"signature bit flip", func(t *testing.T, f *fixture) []byte {
			s := release.SignedRelease{Release: f.rel, Signature: signDomain(t, f.rk, release.ReleaseSchema, f.rel)}
			b := []byte(s.Signature)
			b[5] ^= 2
			s.Signature = string(b)
			return canon(t, s)
		}, nil, release.CodeSignature},
		{"signed under the keyset domain", func(t *testing.T, f *fixture) []byte {
			return canon(t, release.SignedRelease{Release: f.rel, Signature: signDomain(t, f.rk, release.KeysetSchema, f.rel)})
		}, nil, release.CodeSignature},
		{"re-sealed after signing", func(t *testing.T, f *fixture) []byte {
			sig := signDomain(t, f.rk, release.ReleaseSchema, f.rel)
			f.rel.Bundle.BrainSeal = hexOf("tampered brain partition")
			return canon(t, release.SignedRelease{Release: f.rel, Signature: sig})
		}, nil, release.CodeSignature},
		{"relabelled synthetic bundle", func(t *testing.T, f *fixture) []byte {
			f.rel.Bundle.BundleKind = "SYNTHETIC_TEST"
			return f.releaseRaw(t)
		}, nil, release.CodeKind},
		{"expired", func(t *testing.T, f *fixture) []byte {
			f.rel.Validity = release.Validity{IssuedAt: ts(now.Add(-3 * time.Hour)), NotBefore: ts(now.Add(-3 * time.Hour)), ExpiresAt: ts(now.Add(-time.Hour))}
			return f.releaseRaw(t)
		}, nil, release.CodeReleaseExpired},
		{"not yet valid", func(t *testing.T, f *fixture) []byte {
			f.rel.Validity.NotBefore = ts(now.Add(time.Hour))
			return f.releaseRaw(t)
		}, nil, release.CodeReleaseNotYetValid},
		{"issued in the future", func(t *testing.T, f *fixture) []byte {
			f.rel.Validity.IssuedAt, f.rel.Validity.NotBefore = ts(now.Add(time.Hour)), ts(now.Add(time.Hour))
			return f.releaseRaw(t)
		}, nil, release.CodeReleaseNotYetValid},
		{"inverted window", func(t *testing.T, f *fixture) []byte {
			f.rel.Validity.ExpiresAt = f.rel.Validity.NotBefore
			return f.releaseRaw(t)
		}, nil, release.CodeMalformed},
		{"supersedes itself", func(t *testing.T, f *fixture) []byte {
			f.rel.Supersedes = f.rel.ReleaseID
			return f.releaseRaw(t)
		}, nil, release.CodeMalformed},
		{"another deployment", nil, func(f *fixture) release.Pin {
			p := f.pin()
			p.DeploymentID = "odys-test-deploy-b"
			return p
		}, release.CodeDeploymentMismatch},
		{"not the pinned release id", nil, func(f *fixture) release.Pin {
			p := f.pin()
			p.ReleaseID = "rel-test-0002"
			return p
		}, release.CodeReleasePin},
		{"not the pinned bundle", nil, func(f *fixture) release.Pin {
			p := f.pin()
			p.BundleID = hexOf("bundle B")
			return p
		}, release.CodeBundlePin},
		{"older sequence (rollback)", nil, func(f *fixture) release.Pin {
			p := f.pin()
			p.Sequence = 8
			return p
		}, release.CodeSequencePin},
		{"below the minimum sequence", nil, func(f *fixture) release.Pin {
			p := f.pin()
			p.MinSequence = 8
			return p
		}, release.CodeSequenceBelowMinimum},
		{"origins not the deployment's", nil, func(f *fixture) release.Pin {
			p := f.pin()
			p.Origins.Evaluator = "https://other.odys.test"
			return p
		}, release.CodeOrigin},
		{"origins share a credential host", func(t *testing.T, f *fixture) []byte {
			f.rel.Origins = release.Origins{Brain: "https://odys.test", Evaluator: "https://odys.test:8443"}
			return f.releaseRaw(t)
		}, nil, release.CodeOrigin},
	}
	for _, c := range cases {
		f := newFixture(t)
		raw := f.releaseRaw(t)
		if c.mut != nil {
			raw = c.mut(t, f)
		}
		pin := f.pin()
		if c.pin != nil {
			pin = c.pin(f)
		}
		ks, err := release.VerifyKeyset(f.keysetRaw(t), f.kpin(), release.PolicyForTests, now)
		if err != nil {
			t.Fatalf("%s: keyset: %v", c.name, err)
		}
		_, err = release.VerifyRelease(raw, ks, pin, release.PolicyForTests, now)
		wantCode(t, c.name, err, c.code)
	}
}

// TestValidSignedSwap is the critical case: two independently valid,
// correctly signed releases, A and B, for the same deployment and key. A
// deployment pinned to A refuses B, whether B carries its own identity or
// impersonates A's release id and sequence; and A's verified release refuses
// B's bundle bytes.
func TestValidSignedSwap(t *testing.T) {
	a := newFixture(t)
	b := newFixture(t)
	b.descriptor = []byte(`{"schema":"odys.bundle.v1","bundle":"B"}`)
	sum := sha256Hex(b.descriptor)
	b.rel.ReleaseID, b.rel.Sequence, b.rel.Supersedes = "rel-test-0002", 8, a.rel.ReleaseID
	b.rel.Bundle = release.BundleBinding{BundleID: sum, BundleKind: release.KindSealedExport, BrainSeal: hexOf("brain-seal-b"), EvaluatorSeal: hexOf("evaluator-seal-b")}
	b.bind.ReleaseID, b.bind.CaseID, b.bind.Nonce = b.rel.ReleaseID, "canary-case-91d2", hexOf("nonce-b")
	b.commit(t)
	if _, err := release.VerifyRelease(b.releaseRaw(t), b.keyset(t), b.pin(), release.PolicyForTests, now); err != nil {
		t.Fatalf("B is valid under its own pin: %v", err)
	}
	ks := a.keyset(t)
	_, err := release.VerifyRelease(b.releaseRaw(t), ks, a.pin(), release.PolicyForTests, now)
	wantCode(t, "B under A's pin", err, release.CodeReleasePin)

	// B impersonating A's release id and sequence still names B's bundle
	b.rel.ReleaseID, b.rel.Sequence, b.rel.Supersedes = a.rel.ReleaseID, a.rel.Sequence, ""
	_, err = release.VerifyRelease(b.releaseRaw(t), ks, a.pin(), release.PolicyForTests, now)
	wantCode(t, "B impersonating A's id", err, release.CodeBundlePin)

	// the bundle actually opened must be A's, byte for byte
	va, err := release.VerifyRelease(a.releaseRaw(t), ks, a.pin(), release.PolicyForTests, now)
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, "A's release, B's descriptor", va.BindBundle(b.descriptor, release.KindSealedExport, a.rel.Bundle.BrainSeal, a.rel.Bundle.EvaluatorSeal), release.CodeSeal)
	wantCode(t, "re-sealed brain partition", va.BindBundle(a.descriptor, release.KindSealedExport, hexOf("x"), a.rel.Bundle.EvaluatorSeal), release.CodeSeal)
	wantCode(t, "re-sealed evaluator partition", va.BindBundle(a.descriptor, release.KindSealedExport, a.rel.Bundle.BrainSeal, hexOf("x")), release.CodeSeal)
	wantCode(t, "relabelled descriptor kind", va.BindBundle(a.descriptor, "SYNTHETIC_TEST", a.rel.Bundle.BrainSeal, a.rel.Bundle.EvaluatorSeal), release.CodeKind)
	wantCode(t, "other web assets", va.BindWebAssets(hexOf("injected")), release.CodeWebAssets)
	var zero release.VerifiedRelease
	wantCode(t, "unverified release", zero.BindBundle(a.descriptor, release.KindSealedExport, a.rel.Bundle.BrainSeal, a.rel.Bundle.EvaluatorSeal), release.CodePolicy)
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)

	return hexString(s[:])
}

// TestTimeBounds: key validity is checked at issuance and at verification
// time, inverted windows are refused, and every lifetime is bounded by the
// provisional engineering limits (operational values await decision D-4).
func TestTimeBounds(t *testing.T) {
	cases := []struct {
		name string
		mut  func(f *fixture)
		code release.Code
	}{
		{"key not yet valid now (issued at its future start)", func(f *fixture) {
			start := now.Add(time.Hour)
			f.ks.Keys[0].NotBefore = ts(start)
			f.rel.Validity = release.Validity{IssuedAt: ts(start), NotBefore: ts(start), ExpiresAt: ts(start.Add(24 * time.Hour))}
		}, release.CodeKeyNotYetValid},
		{"inverted key window", func(f *fixture) { f.ks.Keys[0].NotAfter = f.ks.Keys[0].NotBefore }, release.CodeMalformed},
		{"key lifetime beyond the bound", func(f *fixture) { f.ks.Keys[0].NotAfter = ts(now.Add(4 * 365 * 24 * time.Hour)) }, release.CodeLifetime},
		{"inverted keyset window", func(f *fixture) { f.ks.ExpiresAt = f.ks.IssuedAt }, release.CodeMalformed},
		{"keyset lifetime beyond the bound", func(f *fixture) { f.ks.ExpiresAt = ts(now.Add(401 * 24 * time.Hour)) }, release.CodeLifetime},
		{"release lifetime beyond the bound", func(f *fixture) { f.rel.Validity.ExpiresAt = ts(now.Add(31 * 24 * time.Hour)) }, release.CodeLifetime},
	}
	for _, c := range cases {
		f := newFixture(t)
		c.mut(f)
		ks, err := release.VerifyKeyset(f.keysetRaw(t), f.kpin(), release.PolicyForTests, now)
		if err == nil {
			_, err = release.VerifyRelease(f.releaseRaw(t), ks, f.pin(), release.PolicyForTests, now)
		}
		wantCode(t, c.name, err, c.code)
	}
}

// TestVerifiedObjectsImmutable: what a verifier returns cannot be edited
// into something it did not verify, and a value it did not produce is
// refused.
func TestVerifiedObjectsImmutable(t *testing.T) {
	f := newFixture(t)
	ks := f.keyset(t)
	copied := ks.Keyset()
	copied.Keys[0].Status, copied.Keys[0].RevokedAt = release.StatusRevoked, ts(now)
	copied.DeploymentID = "odys-test-deploy-b"
	if ks.Keyset().Keys[0].Status != release.StatusActive || ks.Keyset().DeploymentID != deployment {
		t.Fatal("editing the returned keyset changed the verified keyset")
	}
	if _, err := release.VerifyRelease(f.releaseRaw(t), ks, f.pin(), release.PolicyForTests, now); err != nil {
		t.Fatalf("release refused after editing a copy: %v", err)
	}
	_, err := release.VerifyRelease(f.releaseRaw(t), &release.VerifiedKeyset{}, f.pin(), release.PolicyForTests, now)
	wantCode(t, "unverified keyset", err, release.CodePolicy)
	_, err = release.VerifyRelease(f.releaseRaw(t), nil, f.pin(), release.PolicyForTests, now)
	wantCode(t, "no keyset", err, release.CodePolicy)
	v, err := f.verify(t)
	if err != nil {
		t.Fatal(err)
	}
	r := v.Release()
	r.Bundle.BundleID = hexOf("other")
	if v.Release().Bundle.BundleID != f.rel.Bundle.BundleID {
		t.Fatal("editing the returned release changed the verified release")
	}
}
