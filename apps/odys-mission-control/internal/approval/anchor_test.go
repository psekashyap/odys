package approval_test

import (
	"bytes"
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

func shaHex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

// TestParseAnchor: the bytes-based parser does what LoadAnchor does for
// content (pin, schema, keys) and nothing path-based.
func TestParseAnchor(t *testing.T) {
	_, ak, err := approval.GenerateKey("TEST OPERATOR", approval.PurposeTest, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := approval.MarshalAnchor(ak)
	if err != nil {
		t.Fatal(err)
	}
	pin := shaHex(raw)
	a, got, err := approval.ParseAnchor(raw, pin)
	if err != nil || got != pin || len(a.Keys) != 1 || a.Keys[0].KeyID != ak.KeyID {
		t.Fatalf("ParseAnchor: %v %s", err, got)
	}
	// whitespace is free (MarshalAnchor indents); the key set must read one way only
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatal(err)
	}
	if _, _, err := approval.ParseAnchor(compact.Bytes(), shaHex(compact.Bytes())); err != nil {
		t.Fatalf("compact anchor refused: %v", err)
	}
	dup := bytes.Replace(compact.Bytes(), []byte(`"keys":[`), []byte(`"keys":[],"keys":[`), 1)
	cased := bytes.Replace(compact.Bytes(), []byte(`"schema"`), []byte(`"Schema"`), 1)
	reordered := bytes.Replace(bytes.Replace(compact.Bytes(), []byte(`{"schema":"odys.trust-anchor.v1",`), []byte(`{`), 1), []byte(`]}`), []byte(`],"schema":"odys.trust-anchor.v1"}`), 1)
	for name, c := range map[string]struct {
		raw []byte
		pin string
	}{
		"wrong pin":                             {raw, shaHex([]byte("other"))},
		"no pin":                                {raw, ""},
		"short pin":                             {raw, "abc"},
		"empty":                                 {nil, shaHex(nil)},
		"not an anchor":                         {[]byte(`{"schema":"odys.trust-anchor.v1","keys":[]}`), shaHex([]byte(`{"schema":"odys.trust-anchor.v1","keys":[]}`))},
		"duplicate keys array (last would win)": {dup, shaHex(dup)},
		"case-variant key":                      {cased, shaHex(cased)},
		"reordered keys":                        {reordered, shaHex(reordered)},
		"garbage":                               {[]byte("not json"), shaHex([]byte("not json"))},
	} {
		if _, _, err := approval.ParseAnchor(c.raw, c.pin); !errors.Is(err, approval.ErrAnchor) {
			t.Errorf("%s: %v, want ErrAnchor", name, err)
		}
	}
	// LoadAnchor is ParseAnchor plus the path checks
	p := filepath.Join(t.TempDir(), "anchor.json")
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, got, err := approval.LoadAnchor(p, nil, pin); err != nil || got != pin {
		t.Fatalf("LoadAnchor: %v", err)
	}
	if err := os.Chmod(p, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, _, err := approval.LoadAnchor(p, nil, pin); !errors.Is(err, approval.ErrAnchor) {
		t.Fatalf("group-writable anchor accepted: %v", err)
	}
}

// TestPurposeForEnvironment: OPERATOR under PRODUCTION, TEST under TEST,
// nothing else.
func TestPurposeForEnvironment(t *testing.T) {
	for env, want := range map[string]string{"PRODUCTION": approval.PurposeOperator, "TEST": approval.PurposeTest} {
		if got, err := approval.PurposeForEnvironment(env); err != nil || got != want {
			t.Errorf("%s: %s %v", env, got, err)
		}
	}
	for _, env := range []string{"", "production", "STAGING"} {
		if _, err := approval.PurposeForEnvironment(env); err == nil {
			t.Errorf("%q accepted", env)
		}
	}
}

// TestVerifyAttestation: an approval is re-verified at serve time as an
// export-time attestation: a zero clock is refused, an approval issued in
// the future is refused, and a long-expired approval still verifies (its
// window bounded the export, not serving).
func TestVerifyAttestation(t *testing.T) {
	sk, ak, err := approval.GenerateKey("TEST OPERATOR", approval.PurposeTest, time.Now().Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	kp := filepath.Join(t.TempDir(), "key.json")
	kb, _ := approval.MarshalSigningKey(sk)
	if err := os.WriteFile(kp, kb, 0o600); err != nil {
		t.Fatal(err)
	}
	_, priv, err := approval.LoadSigningKey(kp)
	if err != nil {
		t.Fatal(err)
	}
	ab, _ := approval.MarshalAnchor(ak)
	an, _, err := approval.ParseAnchor(ab, shaHex(ab))
	if err != nil {
		t.Fatal(err)
	}
	issued := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Second)
	a := approval.Approval{Schema: approval.Schema, ApprovalID: "test-approval-001", KeyID: ak.KeyID, Operator: "TEST OPERATOR",
		Statement: "TEST FIXTURE", CaseID: "synthetic-case-01", EvidenceRootAuthorizationSHA256: shaHex([]byte("r")),
		CaseResultSHA256: shaHex([]byte("c")), Slots: []approval.SlotBinding{{Slot: "P000001", StageSHA256SumsSHA256: shaHex([]byte("1")), ArchiveSHA256: shaHex([]byte("a1"))},
			{Slot: "P000002", StageSHA256SumsSHA256: shaHex([]byte("2")), ArchiveSHA256: shaHex([]byte("a2"))}},
		ConsumedSources: []approval.SourceDigest{{Path: "x", SHA256: shaHex([]byte("x"))}}, Destination: "/tmp/out",
		Policy:   approval.Policy{AllowedKind: approval.KindSealedExport, ClassificationSHA256: shaHex([]byte("cls")), OracleArenaRevision: strings.Repeat("6", 40)},
		IssuedAt: issued.Format(time.RFC3339), ExpiresAt: issued.Add(24 * time.Hour).Format(time.RFC3339)}
	raw, err := approval.Sign(a, priv)
	if err != nil {
		t.Fatal(err)
	}
	// expired weeks ago as an export authorization: still a valid attestation
	if _, err := an.VerifyAttestation(raw, time.Now()); err != nil {
		t.Fatalf("attestation of a past export refused: %v", err)
	}
	if _, err := an.Verify(raw, time.Now()); err == nil {
		t.Fatal("Verify at now accepted an expired approval (the exporter's check); the attestation path must be the one that differs")
	}
	if _, err := an.VerifyAttestation(raw, time.Time{}); err == nil || !strings.Contains(err.Error(), "current time") {
		t.Fatalf("zero clock: %v, want an explicit refusal", err)
	}
	// issued in the future of the verifier's clock
	if _, err := an.VerifyAttestation(raw, issued.Add(-time.Hour)); err == nil || !strings.Contains(err.Error(), "future") {
		t.Fatalf("future-issued approval: %v", err)
	}
	// a key that had expired at issue is refused on either path
	late := a
	late.IssuedAt, late.ExpiresAt = time.Now().Add(72*time.Hour).Format(time.RFC3339), time.Now().Add(96*time.Hour).Format(time.RFC3339)
	raw2, _ := approval.Sign(late, priv)
	if _, err := an.VerifyAttestation(raw2, time.Now().Add(80*time.Hour)); !errors.Is(err, approval.ErrUntrustedKey) {
		t.Fatalf("key expired at issue: %v", err)
	}
	// tampered bytes
	if _, err := an.VerifyAttestation([]byte(strings.Replace(string(raw), "TEST OPERATOR", "TEST OPERATOX", 1)), time.Now()); err == nil {
		t.Fatal("tampered approval verified")
	}
}
