package approval_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
)

// Every key here is a generated TEST key in a test temp directory.

var t0 = time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)

func record() approval.Approval {
	h := strings.Repeat("a", 64)

	return approval.Approval{Schema: approval.Schema, ApprovalID: "test-approval-1", Operator: "TEST OPERATOR",
		Statement: "TEST: synthetic verification only", CaseID: "synthetic-case-01", EvidenceRootAuthorizationSHA256: h,
		CaseResultSHA256: h, Slots: []approval.SlotBinding{{Slot: "P000001", StageSHA256SumsSHA256: h, ArchiveSHA256: h},
			{Slot: "P000002", StageSHA256SumsSHA256: h, ArchiveSHA256: strings.Repeat("b", 64)}},
		ConsumedSources: []approval.SourceDigest{{Path: "case/episodes/P000001/SHA256SUMS", SHA256: h},
			{Path: "case/evaluator-private/P000002/q01/Q01-VERDICT.json", SHA256: h}},
		Destination: "/nonexistent/bundle", Policy: approval.Policy{AllowedKind: approval.KindSealedExport,
			ClassificationSHA256: h, OracleArenaRevision: "614ed667c29a4ca94f823b64965d1bf25f6b3009"},
		IssuedAt: t0.Format(time.RFC3339), ExpiresAt: t0.Add(time.Hour).Format(time.RFC3339)}
}

type keypair struct {
	sk     approval.SigningKey
	anchor approval.AnchorKey
}

func newKey(t *testing.T, purpose string, notAfter time.Time) keypair {
	t.Helper()
	sk, ak, err := approval.GenerateKey("TEST OPERATOR", purpose, notAfter)
	if err != nil {
		t.Fatal(err)
	}

	return keypair{sk, ak}
}

func (k keypair) sign(t *testing.T, a approval.Approval) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "key.json")
	b, _ := approval.MarshalSigningKey(k.sk)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	_, priv, err := approval.LoadSigningKey(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := approval.Sign(a, priv)
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func pin(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

func anchorOf(t *testing.T, keys ...approval.AnchorKey) *approval.Anchor {
	t.Helper()
	path := filepath.Join(t.TempDir(), "anchor.json")
	b, _ := approval.MarshalAnchor(keys...)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	an, _, err := approval.LoadAnchor(path, nil, pin(b))
	if err != nil {
		t.Fatal(err)
	}

	return an
}

func TestSignVerifyRoundTrip(t *testing.T) {
	k := newKey(t, approval.PurposeTest, t0.AddDate(1, 0, 0))
	raw := k.sign(t, record())
	v, err := anchorOf(t, k.anchor).Verify(raw, t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if v.Key.Purpose != approval.PurposeTest || v.Approval.KeyID != k.anchor.KeyID || len(v.SHA256) != 64 {
		t.Fatalf("verified %+v", v)
	}
}

func TestRefusals(t *testing.T) {
	k := newKey(t, approval.PurposeTest, t0.AddDate(1, 0, 0))
	other := newKey(t, approval.PurposeTest, t0.AddDate(1, 0, 0))
	an := anchorOf(t, k.anchor)
	good := k.sign(t, record())
	now := t0.Add(time.Minute)

	reorder := func() []byte { // same fields, signed bytes reordered
		var s approval.Signed
		_ = json.Unmarshal(good, &s)
		var m map[string]any
		_ = json.Unmarshal(s.Approval, &m)
		re, _ := json.Marshal(m) // map keys sort alphabetically
		s.Approval = re
		b, _ := json.Marshal(s)

		return b
	}
	tamper := func(old, new string) []byte { return bytes.Replace(good, []byte(old), []byte(new), 1) }
	expiredKey := newKey(t, approval.PurposeTest, t0.Add(-time.Hour))
	late := record()
	late.IssuedAt, late.ExpiresAt = t0.Add(-48*time.Hour).Format(time.RFC3339), t0.Add(-47*time.Hour).Format(time.RFC3339)
	future := record()
	future.IssuedAt, future.ExpiresAt = t0.Add(time.Hour).Format(time.RFC3339), t0.Add(2*time.Hour).Format(time.RFC3339)
	long := record()
	long.ExpiresAt = t0.Add(31 * 24 * time.Hour).Format(time.RFC3339)

	cases := []struct {
		name string
		raw  []byte
		an   *approval.Anchor
		want error
	}{
		{"flipped byte in a bound digest", tamper(strings.Repeat("b", 64), "c"+strings.Repeat("b", 63)), an, approval.ErrInvalid},
		{"changed case id", tamper("synthetic-case-01", "synthetic-case-02"), an, approval.ErrInvalid},
		{"non-canonical field order", reorder(), an, approval.ErrInvalid},
		{"unknown field", tamper(`"approval_id"`, `"x":1,"approval_id"`), an, approval.ErrInvalid},
		{"trailing data", append(append([]byte{}, good...), []byte("{}")...), an, approval.ErrInvalid},
		{"missing signature", stripSig(good), an, approval.ErrInvalid},
		{"consumed source digest altered", tamper("case/episodes/P000001/SHA256SUMS", "case/episodes/P000001/SHA256SUMX"), an, approval.ErrInvalid},
		{"signed by a key outside the anchor", other.sign(t, record()), an, approval.ErrUntrustedKey},
		{"key from another anchor entry id", good, anchorOf(t, other.anchor), approval.ErrUntrustedKey},
		{"key expired before issue", expiredKey.sign(t, record()), anchorOf(t, expiredKey.anchor), approval.ErrUntrustedKey},
		{"approval expired", k.sign(t, late), an, approval.ErrInvalid},
		{"issued in the future", k.sign(t, future), an, approval.ErrInvalid},
	}
	for _, c := range cases {
		if _, err := c.an.Verify(c.raw, now); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
	_, priv, _ := ed25519.GenerateKey(nil)
	if _, err := approval.Sign(long, priv); !errors.Is(err, approval.ErrInvalid) {
		t.Errorf("31-day approval accepted for signing: %v", err)
	}
}

func stripSig(b []byte) []byte {
	var s approval.Signed
	_ = json.Unmarshal(b, &s)
	s.Signature = ""
	out, _ := json.Marshal(s)

	return out
}

// TestAnchorPin: the anchor must be the one pinned in operator
// configuration; replacing the anchor (alone, or together with an approval
// signed by the replacement's key) is refused.
func TestAnchorPin(t *testing.T) {
	legit := newKey(t, approval.PurposeTest, t0.AddDate(1, 0, 0))
	lb, _ := approval.MarshalAnchor(legit.anchor)
	pinned := pin(lb)
	attacker := newKey(t, approval.PurposeTest, t0.AddDate(1, 0, 0))
	ab, _ := approval.MarshalAnchor(attacker.anchor)
	swapped := filepath.Join(t.TempDir(), "anchor.json")
	_ = os.WriteFile(swapped, ab, 0o644)
	if _, _, err := approval.LoadAnchor(swapped, nil, pinned); !errors.Is(err, approval.ErrAnchor) || !strings.Contains(err.Error(), "pinned") {
		t.Fatalf("substituted anchor accepted: %v", err)
	}
	for _, p := range []string{"", "abc", strings.Repeat("g", 64)} {
		if _, _, err := approval.LoadAnchor(swapped, nil, p); !errors.Is(err, approval.ErrAnchor) {
			t.Errorf("pin %q accepted: %v", p, err)
		}
	}
	// a legitimate anchor still refuses an approval signed by another key
	ok := filepath.Join(t.TempDir(), "anchor.json")
	_ = os.WriteFile(ok, lb, 0o644)
	an, _, err := approval.LoadAnchor(ok, nil, pinned)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := an.Verify(attacker.sign(t, record()), t0.Add(time.Minute)); !errors.Is(err, approval.ErrUntrustedKey) {
		t.Fatalf("approval by a key outside the pinned anchor: %v", err)
	}
}

func TestConsumedManifestRules(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	h := strings.Repeat("a", 64)
	for name, list := range map[string][]approval.SourceDigest{
		"empty":      nil,
		"unsorted":   {{Path: "b", SHA256: h}, {Path: "a", SHA256: h}},
		"duplicate":  {{Path: "a", SHA256: h}, {Path: "a", SHA256: h}},
		"absolute":   {{Path: "/etc/passwd", SHA256: h}},
		"traversal":  {{Path: "../x", SHA256: h}},
		"bad digest": {{Path: "a", SHA256: "x"}},
	} {
		r := record()
		r.ConsumedSources = list
		if _, err := approval.Sign(r, priv); !errors.Is(err, approval.ErrInvalid) {
			t.Errorf("%s consumed list signed: %v", name, err)
		}
	}
	r := record()
	act := approval.Actual{CaseID: r.CaseID, EvidenceRootAuthorizationSHA256: r.EvidenceRootAuthorizationSHA256,
		CaseResultSHA256: r.CaseResultSHA256, Slots: r.Slots, Destination: r.Destination, ClassificationSHA256: r.Policy.ClassificationSHA256,
		ConsumedSources: []approval.SourceDigest{{Path: "case/episodes/P000001/SHA256SUMS", SHA256: h},
			{Path: "case/evaluator-private/P000002/q01/Q01-VERDICT.json", SHA256: strings.Repeat("c", 64)},
			{Path: "case/extra.json", SHA256: h}}}
	err := r.Check(act)
	if !errors.Is(err, approval.ErrMismatch) || !strings.Contains(err.Error(), "changed: case/evaluator-private/P000002/q01/Q01-VERDICT.json") ||
		!strings.Contains(err.Error(), "not approved: case/extra.json") {
		t.Fatalf("consumed-source substitution not named: %v", err)
	}
}

func TestCheckNamesEveryMismatch(t *testing.T) {
	a := record()
	act := approval.Actual{CaseID: a.CaseID, EvidenceRootAuthorizationSHA256: a.EvidenceRootAuthorizationSHA256,
		CaseResultSHA256: a.CaseResultSHA256, Slots: append([]approval.SlotBinding(nil), a.Slots...), Destination: a.Destination,
		ClassificationSHA256: a.Policy.ClassificationSHA256, ConsumedSources: a.ConsumedSources}
	if err := a.Check(act); err != nil {
		t.Fatal(err)
	}
	act.Slots[1].ArchiveSHA256 = strings.Repeat("c", 64)
	act.Destination = "/elsewhere"
	err := a.Check(act)
	if !errors.Is(err, approval.ErrMismatch) || !strings.Contains(err.Error(), "slots[P000002]") || !strings.Contains(err.Error(), "destination") {
		t.Fatalf("mismatch not named: %v", err)
	}
}

func TestAnchorCustody(t *testing.T) {
	k := newKey(t, approval.PurposeTest, t0.AddDate(1, 0, 0))
	evidence := t.TempDir()
	b, _ := approval.MarshalAnchor(k.anchor)
	inside := filepath.Join(evidence, "anchor.json")
	if err := os.WriteFile(inside, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := approval.LoadAnchor(inside, []string{evidence}, pin(b)); !errors.Is(err, approval.ErrAnchor) {
		t.Fatalf("anchor inside the evidence copy accepted: %v", err)
	}
	loose := filepath.Join(t.TempDir(), "anchor.json")
	if err := os.WriteFile(loose, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o664); err != nil {
		t.Fatal(err)
	}
	if _, _, err := approval.LoadAnchor(loose, nil, pin(b)); !errors.Is(err, approval.ErrAnchor) {
		t.Fatalf("group-writable anchor accepted: %v", err)
	}
	link := filepath.Join(t.TempDir(), "link.json")
	if err := os.Symlink(inside, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := approval.LoadAnchor(link, nil, pin(b)); !errors.Is(err, approval.ErrAnchor) {
		t.Fatalf("symlinked anchor accepted: %v", err)
	}
	// a key whose id is not its own, or a duplicate, is refused
	bad := k.anchor
	bad.KeyID = strings.Repeat("0", 16)
	for name, keys := range map[string][]approval.AnchorKey{"foreign key id": {bad}, "duplicate": {k.anchor, k.anchor}} {
		p := filepath.Join(t.TempDir(), "anchor.json")
		b, _ := approval.MarshalAnchor(keys...)
		_ = os.WriteFile(p, b, 0o644)
		if _, _, err := approval.LoadAnchor(p, nil, pin(b)); !errors.Is(err, approval.ErrAnchor) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
	// a private key file readable by others is refused
	kp := filepath.Join(t.TempDir(), "key.json")
	kb, _ := approval.MarshalSigningKey(k.sk)
	_ = os.WriteFile(kp, kb, 0o644)
	if _, _, err := approval.LoadSigningKey(kp); err == nil {
		t.Error("world-readable signing key accepted")
	}
}
