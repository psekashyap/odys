// Package release verifies odys.bundle-release.v1: an offline, signed
// statement by the Release Authority that one exact final bundle may be
// served by one deployment, within a validity window.
//
// Trust never comes from the bundle or from a key's own claims. The chain
// is: the root administrator pins, outside the bundle, the deployment id,
// the fingerprints of the Keyset Authority keys and the exact release,
// bundle and sequence it expects; the Keyset Authority signs the keyset
// that grants RELEASE purpose to release keys; a release key signs the
// release. A release binds the sha256 of the exact BUNDLE.json bytes, both
// partition seals, the public origins, the web-assets digest and a hiding
// commitment to the evaluator-only binding (package evalbind), which the
// Brain server never sees.
//
// This package verifies only. It has no signing function, imports no
// evaluator code, and is not yet enforced by any server.
package release

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// ReleaseSchema is the release record's schema and signature domain.
const ReleaseSchema = "odys.bundle-release.v1"

// KindSealedExport is the only bundle kind a release can authorize:
// synthetic bundles are never released.
const KindSealedExport = "SEALED_EXPORT"

// Release is the Brain-visible signed record.
type Release struct {
	Schema                 string        `json:"schema"`
	ReleaseID              string        `json:"release_id"`
	DeploymentID           string        `json:"deployment_id"`
	Sequence               uint64        `json:"sequence"`
	Supersedes             string        `json:"supersedes"`
	Bundle                 BundleBinding `json:"bundle"`
	Origins                Origins       `json:"origins"`
	WebAssetsSHA256        string        `json:"web_assets_sha256"`
	EvaluatorBindingSHA256 string        `json:"evaluator_binding_sha256"`
	Validity               Validity      `json:"validity"`
	KeyID                  string        `json:"key_id"`
}

// BundleBinding names the exact final bundle.
type BundleBinding struct {
	BundleID      string `json:"bundle_id"`
	BundleKind    string `json:"bundle_kind"`
	BrainSeal     string `json:"brain_seal"`
	EvaluatorSeal string `json:"evaluator_seal"`
}

// Validity is the release's window.
type Validity struct {
	IssuedAt  string `json:"issued_at"`
	NotBefore string `json:"not_before"`
	ExpiresAt string `json:"expires_at"`
}

// SignedRelease is the release file: the release and the Ed25519 signature
// of its key over ReleaseSchema + "\x00" + Canonical(release).
type SignedRelease struct {
	Release   Release `json:"release"`
	Signature string  `json:"signature"`
}

// Pin is what the deployment expects, taken only from operator-controlled
// configuration, never from the release or the bundle.
type Pin struct {
	DeploymentID string
	ReleaseID    string
	BundleID     string
	Sequence     uint64
	MinSequence  uint64
	Origins      Origins
}

// VerifiedRelease is a release that passed VerifyRelease. Its fields are
// unexported so that only this package can produce one.
type VerifiedRelease struct {
	rel     Release
	sha256  string
	key     Key
	expires time.Time
}

// Release is the verified release content.
func (v *VerifiedRelease) Release() Release { return v.rel }

// SHA256 is the sha256 of the release file bytes that were verified.
func (v *VerifiedRelease) SHA256() string { return v.sha256 }

// Key is the RELEASE key that signed it.
func (v *VerifiedRelease) Key() Key { return v.key }

// ExpiresAt is the end of the release's validity: a server must stop
// serving at that instant.
func (v *VerifiedRelease) ExpiresAt() time.Time { return v.expires }

// Verified reports whether v came from VerifyRelease.
func (v *VerifiedRelease) Verified() bool { return v != nil && v.sha256 != "" }

// VerifyRelease verifies a release file against a verified keyset and the
// deployment's pin. A correctly signed release for another bundle, another
// release id, another sequence or another deployment is refused exactly
// like a forged one.
func VerifyRelease(raw []byte, ks *VerifiedKeyset, pin Pin, p Policy, now time.Time) (*VerifiedRelease, error) {
	if err := p.check(now); err != nil {
		return nil, err
	}
	if !ks.Verified() || ks.environment != p.environment {
		return nil, Refuse(CodePolicy, "the keyset was not verified under this policy")
	}
	if !IsID(pin.DeploymentID) || !IsID(pin.ReleaseID) || !IsSHA256(pin.BundleID) || pin.Sequence == 0 {
		return nil, Refuse(CodePolicy, "incomplete deployment pin")
	}
	var s SignedRelease
	if err := DecodeCanonical(raw, &s); err != nil {
		return nil, err
	}
	r := s.Release
	if r.Schema != ReleaseSchema {
		return nil, Refuse(CodeSchema, "release schema %q", r.Schema)
	}
	if err := r.formats(); err != nil {
		return nil, err
	}
	vk, ok := ks.keys[r.KeyID]
	if !ok {
		return nil, Refuse(CodeUnknownSigner, "key %s is not in the keyset", r.KeyID)
	}
	issued, _ := ParseTime(r.Validity.IssuedAt)
	notBefore, _ := ParseTime(r.Validity.NotBefore)
	expires, _ := ParseTime(r.Validity.ExpiresAt)
	switch {
	case vk.key.Purpose != PurposeRelease:
		return nil, Refuse(CodeWrongPurpose, "key %s has purpose %q", r.KeyID, vk.key.Purpose)
	case vk.revoked:
		return nil, Refuse(CodeRevoked, "key %s was revoked at %s", r.KeyID, vk.key.RevokedAt)
	case issued.Before(vk.notBefore):
		return nil, Refuse(CodeKeyNotYetValid, "release issued before key %s became valid", r.KeyID)
	case issued.After(vk.notAfter):
		return nil, Refuse(CodeKeyExpired, "release issued after key %s expired", r.KeyID)
	case now.Add(clockSkew).Before(vk.notBefore):
		return nil, Refuse(CodeKeyNotYetValid, "key %s is not valid yet", r.KeyID)
	case now.After(vk.notAfter):
		return nil, Refuse(CodeKeyExpired, "key %s expired at %s", r.KeyID, vk.key.NotAfter)
	}
	sig, ok := decodeB64(s.Signature, ed25519.SignatureSize)
	if !ok {
		return nil, Refuse(CodeSignature, "signature is not a canonical base64 Ed25519 signature")
	}
	canon, err := Canonical(r)
	if err != nil {
		return nil, err
	}
	if !ed25519.Verify(vk.pub, append([]byte(ReleaseSchema+"\x00"), canon...), sig) {
		return nil, Refuse(CodeSignature, "release signature does not verify with key %s", r.KeyID)
	}
	switch {
	case r.DeploymentID != pin.DeploymentID || r.DeploymentID != ks.ks.DeploymentID:
		return nil, Refuse(CodeDeploymentMismatch, "release is for deployment %q", r.DeploymentID)
	case r.ReleaseID != pin.ReleaseID:
		return nil, Refuse(CodeReleasePin, "release %q is not the pinned release %q", r.ReleaseID, pin.ReleaseID)
	case r.Bundle.BundleID != pin.BundleID:
		return nil, Refuse(CodeBundlePin, "release names bundle %s, not the pinned %s", r.Bundle.BundleID[:16], pin.BundleID[:16])
	case r.Sequence != pin.Sequence:
		return nil, Refuse(CodeSequencePin, "release sequence %d is not the pinned %d", r.Sequence, pin.Sequence)
	case r.Sequence < pin.MinSequence:
		return nil, Refuse(CodeSequenceBelowMinimum, "release sequence %d is below the minimum %d", r.Sequence, pin.MinSequence)
	case now.Add(clockSkew).Before(issued):
		return nil, Refuse(CodeReleaseNotYetValid, "release issued in the future (%s)", r.Validity.IssuedAt)
	case now.Add(clockSkew).Before(notBefore):
		return nil, Refuse(CodeReleaseNotYetValid, "release valid from %s", r.Validity.NotBefore)
	case now.After(expires):
		return nil, Refuse(CodeReleaseExpired, "release expired at %s", r.Validity.ExpiresAt)
	case r.Bundle.BundleKind != KindSealedExport:
		return nil, Refuse(CodeKind, "bundle kind %q cannot be released", r.Bundle.BundleKind)
	}
	if err := r.Origins.Check(); err != nil {
		return nil, err
	}
	if r.Origins != pin.Origins {
		return nil, Refuse(CodeOrigin, "release origins differ from the deployment's")
	}
	sum := sha256.Sum256(raw)

	return &VerifiedRelease{rel: r, sha256: hex.EncodeToString(sum[:]), key: vk.key, expires: expires}, nil
}

func (r Release) formats() error {
	bad := func(f string) error { return Refuse(CodeMalformed, "field %s", f) }
	switch {
	case !IsID(r.ReleaseID):
		return bad("release_id")
	case !IsID(r.DeploymentID):
		return bad("deployment_id")
	case r.Sequence == 0:
		return bad("sequence")
	case r.Supersedes != "" && (!IsID(r.Supersedes) || r.Supersedes == r.ReleaseID):
		return bad("supersedes")
	case !IsSHA256(r.Bundle.BundleID):
		return bad("bundle.bundle_id")
	case !IsSHA256(r.Bundle.BrainSeal):
		return bad("bundle.brain_seal")
	case !IsSHA256(r.Bundle.EvaluatorSeal):
		return bad("bundle.evaluator_seal")
	case !IsSHA256(r.WebAssetsSHA256):
		return bad("web_assets_sha256")
	case !IsSHA256(r.EvaluatorBindingSHA256):
		return bad("evaluator_binding_sha256")
	case !keyIDPattern.MatchString(r.KeyID):
		return bad("key_id")
	}
	issued, ok1 := ParseTime(r.Validity.IssuedAt)
	notBefore, ok2 := ParseTime(r.Validity.NotBefore)
	expires, ok3 := ParseTime(r.Validity.ExpiresAt)
	if !ok1 || !ok2 || !ok3 || notBefore.Before(issued) || !notBefore.Before(expires) {
		return bad("validity (issued_at <= not_before < expires_at)")
	}
	if expires.Sub(issued) > maxReleaseLifetime {
		return Refuse(CodeLifetime, "release valid for longer than %v", maxReleaseLifetime)
	}

	return nil
}

// BindBundle checks that the bundle about to be served is the released
// one: sha256 of the exact BUNDLE.json bytes, its kind and both partition
// seals. The caller must pass the descriptor bytes it actually parsed and
// the values parsed from those same bytes.
func (v *VerifiedRelease) BindBundle(descriptor []byte, kind, brainSeal, evaluatorSeal string) error {
	if !v.Verified() {
		return Refuse(CodePolicy, "release not verified")
	}
	b := v.rel.Bundle
	sum := sha256.Sum256(descriptor)
	switch {
	case hex.EncodeToString(sum[:]) != b.BundleID:
		return Refuse(CodeSeal, "BUNDLE.json is not the released descriptor")
	case kind != b.BundleKind:
		return Refuse(CodeKind, "bundle kind %q is not the released %q", kind, b.BundleKind)
	case brainSeal != b.BrainSeal:
		return Refuse(CodeSeal, "brain partition seal is not the released seal")
	case evaluatorSeal != b.EvaluatorSeal:
		return Refuse(CodeSeal, "evaluator partition seal is not the released seal")
	}

	return nil
}

// BindWebAssets checks a web-assets digest (WebAssetsDigest) against the
// release.
func (v *VerifiedRelease) BindWebAssets(digest string) error {
	if !v.Verified() {
		return Refuse(CodePolicy, "release not verified")
	}
	if digest != v.rel.WebAssetsSHA256 {
		return Refuse(CodeWebAssets, "web assets are not the released assets")
	}

	return nil
}
