package release

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// KeysetSchema is the release-key set signed by the Keyset Authority.
const KeysetSchema = "odys.release-keyset.v1"

// Key purposes and statuses. RELEASE is the only purpose a keyset can
// grant; purpose is never read from a key file or a bundle.
const (
	PurposeRelease = "RELEASE"
	StatusActive   = "ACTIVE"
	StatusRevoked  = "REVOKED"
)

// Keyset lists the RELEASE keys of one deployment. Revoked keys stay listed
// (status REVOKED) so a revocation is never lost by omission.
type Keyset struct {
	Schema       string `json:"schema"`
	DeploymentID string `json:"deployment_id"`
	Environment  string `json:"environment"`
	Sequence     uint64 `json:"sequence"`
	IssuedAt     string `json:"issued_at"`
	ExpiresAt    string `json:"expires_at"`
	Keys         []Key  `json:"keys"`
}

// Key is one RELEASE key.
type Key struct {
	KeyID     string `json:"key_id"`
	Purpose   string `json:"purpose"`
	Operator  string `json:"operator"`
	PublicKey string `json:"ed25519_pub"`
	NotBefore string `json:"not_before"`
	NotAfter  string `json:"not_after"`
	Status    string `json:"status"`
	RevokedAt string `json:"revoked_at"`
}

// SignedKeyset is the keyset file: the keyset, the Keyset Authority's public
// key and its Ed25519 signature over KeysetSchema + "\x00" + Canonical(keyset).
type SignedKeyset struct {
	Keyset       Keyset `json:"keyset"`
	AuthorityPub string `json:"authority_pub"`
	Signature    string `json:"signature"`
}

// KeysetPin is what the root administrator installs independently of the
// keyset file: the deployment, the fingerprints (sha256 of the raw 32-byte
// public key) of the Keyset Authority keys it trusts, and the lowest keyset
// sequence it still accepts.
type KeysetPin struct {
	DeploymentID          string
	AuthorityFingerprints []string
	MinSequence           uint64
}

// KeyIDOf is the first 16 hex of sha256(public key).
func KeyIDOf(pub ed25519.PublicKey) string {
	s := sha256.Sum256(pub)

	return hex.EncodeToString(s[:8])
}

// Fingerprint is the full sha256 of a raw Ed25519 public key.
func Fingerprint(pub ed25519.PublicKey) string {
	s := sha256.Sum256(pub)

	return hex.EncodeToString(s[:])
}

// VerifiedKeyset is a keyset that passed VerifyKeyset. Its fields are
// unexported so that only this package can produce one.
type VerifiedKeyset struct {
	ks          Keyset
	environment string
	sha256      string
	authority   string
	keys        map[string]verifiedKey
}

type verifiedKey struct {
	key       Key
	pub       ed25519.PublicKey
	notBefore time.Time
	notAfter  time.Time
	revoked   bool
}

// Keyset is a copy of the verified keyset content; changing it changes
// nothing that was verified.
func (v *VerifiedKeyset) Keyset() Keyset {
	ks := v.ks
	ks.Keys = append([]Key(nil), v.ks.Keys...)

	return ks
}

// Verified reports whether v came from VerifyKeyset.
func (v *VerifiedKeyset) Verified() bool { return v != nil && v.sha256 != "" }

// SHA256 is the sha256 of the keyset file bytes that were verified.
func (v *VerifiedKeyset) SHA256() string { return v.sha256 }

// AuthorityFingerprint is the fingerprint of the Keyset Authority key that
// signed it.
func (v *VerifiedKeyset) AuthorityFingerprint() string { return v.authority }

// VerifyKeyset verifies a keyset file against an independently installed
// pin. The Keyset Authority key must be pinned by fingerprint, it signs the
// exact canonical keyset under its own domain, it can never also be a
// RELEASE key, and the sequence can never fall below the pinned minimum.
func VerifyKeyset(raw []byte, pin KeysetPin, p Policy, now time.Time) (*VerifiedKeyset, error) {
	if err := p.check(now); err != nil {
		return nil, err
	}
	if !IsID(pin.DeploymentID) || len(pin.AuthorityFingerprints) == 0 {
		return nil, Refuse(CodePolicy, "incomplete keyset pin")
	}
	pinned := map[string]bool{}
	for _, f := range pin.AuthorityFingerprints {
		if !IsSHA256(f) {
			return nil, Refuse(CodePolicy, "keyset pin fingerprint %q is not a sha256", f)
		}
		pinned[f] = true
	}
	var s SignedKeyset
	if err := DecodeCanonical(raw, &s); err != nil {
		return nil, err
	}
	ks := s.Keyset
	if ks.Schema != KeysetSchema {
		return nil, Refuse(CodeSchema, "keyset schema %q", ks.Schema)
	}
	authPub, ok := decodeB64(s.AuthorityPub, ed25519.PublicKeySize)
	if !ok {
		return nil, Refuse(CodeMalformed, "authority_pub is not a canonical base64 Ed25519 public key")
	}
	fp := Fingerprint(authPub)
	if !pinned[fp] {
		return nil, Refuse(CodeUnknownSigner, "keyset authority %s is not pinned by the deployment", fp[:16])
	}
	sig, ok := decodeB64(s.Signature, ed25519.SignatureSize)
	if !ok {
		return nil, Refuse(CodeSignature, "signature is not a canonical base64 Ed25519 signature")
	}
	canon, err := Canonical(ks)
	if err != nil {
		return nil, err
	}
	if !ed25519.Verify(authPub, append([]byte(KeysetSchema+"\x00"), canon...), sig) {
		return nil, Refuse(CodeSignature, "keyset signature does not verify with the pinned keyset authority")
	}
	if ks.DeploymentID != pin.DeploymentID {
		return nil, Refuse(CodeDeploymentMismatch, "keyset is for deployment %q, not %q", ks.DeploymentID, pin.DeploymentID)
	}
	if err := p.environmentOK(ks.Environment); err != nil {
		return nil, err
	}
	if ks.Sequence == 0 || ks.Sequence < pin.MinSequence {
		return nil, Refuse(CodeKeysetRollback, "keyset sequence %d is below the pinned minimum %d", ks.Sequence, pin.MinSequence)
	}
	issued, ok1 := ParseTime(ks.IssuedAt)
	expires, ok2 := ParseTime(ks.ExpiresAt)
	switch {
	case !ok1 || !ok2 || !issued.Before(expires):
		return nil, Refuse(CodeMalformed, "keyset validity window")
	case expires.Sub(issued) > maxKeysetLifetime:
		return nil, Refuse(CodeLifetime, "keyset valid for longer than %v", maxKeysetLifetime)
	case now.Add(clockSkew).Before(issued):
		return nil, Refuse(CodeKeysetExpired, "keyset issued in the future (%s)", ks.IssuedAt)
	case now.After(expires):
		return nil, Refuse(CodeKeysetExpired, "keyset expired at %s", ks.ExpiresAt)
	}
	v := &VerifiedKeyset{ks: ks, environment: ks.Environment, authority: fp, keys: map[string]verifiedKey{}}
	v.ks.Keys = append([]Key(nil), ks.Keys...)
	pubs := map[string]bool{fp: true}
	for i, k := range ks.Keys {
		vk, err := verifyKey(k, p)
		if err != nil {
			return nil, Refuse(CodeOf(err), "keys[%d]: %s", i, err.(*Refusal).Detail)
		}
		kf := Fingerprint(vk.pub)
		switch {
		case kf == fp:
			return nil, Refuse(CodeWrongPurpose, "keys[%d]: the keyset authority key cannot also be a RELEASE key", i)
		case pubs[kf]:
			return nil, Refuse(CodeDuplicateKey, "keys[%d]: public key listed twice", i)
		case v.keys[k.KeyID].pub != nil:
			return nil, Refuse(CodeDuplicateKey, "keys[%d]: key_id listed twice", i)
		}
		pubs[kf] = true
		v.keys[k.KeyID] = vk
	}
	sum := sha256.Sum256(raw)
	v.sha256 = hex.EncodeToString(sum[:])

	return v, nil
}

func verifyKey(k Key, p Policy) (verifiedKey, error) {
	pub, ok := decodeB64(k.PublicKey, ed25519.PublicKeySize)
	if !ok {
		return verifiedKey{}, Refuse(CodeMalformed, "ed25519_pub is not a canonical base64 Ed25519 public key")
	}
	if k.KeyID != KeyIDOf(pub) {
		return verifiedKey{}, Refuse(CodeMalformed, "key_id is not derived from the public key")
	}
	if k.Purpose != PurposeRelease {
		return verifiedKey{}, Refuse(CodeWrongPurpose, "purpose %q (only %s is granted)", k.Purpose, PurposeRelease)
	}
	if k.Operator == "" || len(k.Operator) > 128 {
		return verifiedKey{}, Refuse(CodeMalformed, "operator")
	}
	if err := p.operatorOK(k.Operator); err != nil {
		return verifiedKey{}, err
	}
	nb, ok1 := ParseTime(k.NotBefore)
	na, ok2 := ParseTime(k.NotAfter)
	if !ok1 || !ok2 || !nb.Before(na) {
		return verifiedKey{}, Refuse(CodeMalformed, "key validity window")
	}
	if na.Sub(nb) > maxKeyLifetime {
		return verifiedKey{}, Refuse(CodeLifetime, "key valid for longer than %v", maxKeyLifetime)
	}
	vk := verifiedKey{key: k, pub: pub, notBefore: nb, notAfter: na}
	switch k.Status {
	case StatusActive:
		if k.RevokedAt != "" {
			return verifiedKey{}, Refuse(CodeMalformed, "an ACTIVE key has revoked_at")
		}
	case StatusRevoked:
		if _, ok := ParseTime(k.RevokedAt); !ok {
			return verifiedKey{}, Refuse(CodeMalformed, "a REVOKED key needs revoked_at")
		}
		vk.revoked = true
	default:
		return verifiedKey{}, Refuse(CodeMalformed, "status %q", k.Status)
	}

	return vk, nil
}
