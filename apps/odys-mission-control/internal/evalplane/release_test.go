//go:build odys_testpolicy

package evalplane_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// This test needs a verified release to carry a binding, so it signs one
// with disposable TEST keys and verifies it under the TEST policy, which
// exists only in this tagged build. No trust directory or root is needed:
// evalplane.OpenAt never touches trustconfig.

func testKey(label string) ed25519.PrivateKey {
	s := sha256.Sum256([]byte("odys-test-seed:" + label))

	return ed25519.NewKeyFromSeed(s[:])
}

func ts(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func shaHex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

func sign(t *testing.T, k ed25519.PrivateKey, domain string, v any) string {
	t.Helper()
	c, err := release.Canonical(v)
	if err != nil {
		t.Fatal(err)
	}

	return b64(ed25519.Sign(k, append([]byte(domain+"\x00"), c...)))
}

// binding is the fixture's binding with a fresh nonce.
func binding(f evalbind.Facts) evalbind.Binding {
	var nonce [32]byte
	_, _ = rand.Read(nonce[:])

	return evalbind.Binding{Schema: evalbind.Schema, ReleaseID: "rel-test-0001", DeploymentID: "odys-test-deploy-a", Nonce: hex.EncodeToString(nonce[:]),
		CaseID: f.CaseID, EpisodeIDs: append([]string(nil), f.EpisodeIDs...), ProvenanceSHA256: f.ProvenanceSHA256,
		ApprovalSHA256: f.ApprovalSHA256, ApprovalID: f.ApprovalID, ApprovalKeyID: f.ApprovalKeyID,
		ApprovalAnchorSHA256: f.ApprovalAnchorSHA256, ClassificationSHA256: f.ClassificationSHA256, Oracle: f.Oracle}
}

// verified signs a TEST release committing to b, verifies it under the TEST
// policy and returns the verified binding, as trustconfig + evalbind.Verify
// would produce it.
func verified(t *testing.T, fx testkit.Sealed, b evalbind.Binding) *evalbind.VerifiedBinding {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	ka, rk := testKey("evalplane-ka"), testKey("evalplane-rk")
	pub := func(k ed25519.PrivateKey) ed25519.PublicKey { return k.Public().(ed25519.PublicKey) }
	ks := release.Keyset{Schema: release.KeysetSchema, DeploymentID: b.DeploymentID, Environment: release.EnvTest, Sequence: 1,
		IssuedAt: ts(now.Add(-time.Hour)), ExpiresAt: ts(now.Add(24 * time.Hour)),
		Keys: []release.Key{{KeyID: release.KeyIDOf(pub(rk)), Purpose: release.PurposeRelease, Operator: "odys-test-ra", PublicKey: b64(pub(rk)),
			NotBefore: ts(now.Add(-24 * time.Hour)), NotAfter: ts(now.Add(48 * time.Hour)), Status: release.StatusActive}}}
	ksRaw, _ := release.Canonical(release.SignedKeyset{Keyset: ks, AuthorityPub: b64(pub(ka)), Signature: sign(t, ka, release.KeysetSchema, ks)})
	vks, err := release.VerifyKeyset(ksRaw, release.KeysetPin{DeploymentID: b.DeploymentID, AuthorityFingerprints: []string{release.Fingerprint(pub(ka))}, MinSequence: 1},
		release.TestOnlyPolicy(), now)
	if err != nil {
		t.Fatal(err)
	}
	c, err := evalbind.Commitment(b)
	if err != nil {
		t.Fatal(err)
	}
	origins := release.Origins{Brain: "https://brain.odys.test", Evaluator: "https://eval.odys.test"}
	r := release.Release{Schema: release.ReleaseSchema, ReleaseID: b.ReleaseID, DeploymentID: b.DeploymentID, Sequence: 1,
		Bundle:  release.BundleBinding{BundleID: fx.BundleID, BundleKind: release.KindSealedExport, BrainSeal: fx.Descriptor.Partitions.Brain, EvaluatorSeal: fx.Descriptor.Partitions.Evaluator},
		Origins: origins, WebAssetsSHA256: shaHex([]byte("web")), EvaluatorBindingSHA256: c,
		Validity: release.Validity{IssuedAt: ts(now.Add(-time.Hour)), NotBefore: ts(now.Add(-time.Hour)), ExpiresAt: ts(now.Add(24 * time.Hour))},
		KeyID:    release.KeyIDOf(pub(rk))}
	rRaw, _ := release.Canonical(release.SignedRelease{Release: r, Signature: sign(t, rk, release.ReleaseSchema, r)})
	vr, err := release.VerifyRelease(rRaw, vks, release.Pin{DeploymentID: b.DeploymentID, ReleaseID: b.ReleaseID, BundleID: fx.BundleID, Sequence: 1, MinSequence: 1, Origins: origins},
		release.TestOnlyPolicy(), now)
	if err != nil {
		t.Fatal(err)
	}
	bRaw, _ := release.Canonical(b)
	vb, err := evalbind.Verify(bRaw, vr)
	if err != nil {
		t.Fatal(err)
	}

	return vb
}

// TestOpenAtCrossChecks: the evaluator plane opened with a release binding
// requires the bundle's own records to match it, the approval purpose of
// the deployment's environment, and the export-time anchor to be the pinned
// one.
func TestOpenAtCrossChecks(t *testing.T) {
	fx := testkit.SealedFixture(t, filepath.Join(t.TempDir(), "sealed"))
	anchor, sha, err := approval.ParseAnchor(fx.AnchorBytes, fx.AnchorSHA256)
	if err != nil {
		t.Fatal(err)
	}
	open := func(o evalplane.Options) (*evalplane.Store, error) {
		root, err := os.OpenRoot(fx.Dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		d, id, _, err := bundle.ReadDescriptorAt(root)
		if err != nil {
			t.Fatal(err)
		}

		return evalplane.OpenAt(root, d, id, o)
	}
	base := evalplane.Options{TrustAnchor: anchor, TrustAnchorSHA256: sha, RequiredApprovalPurpose: approval.PurposeTest}
	b := binding(fx.Facts)
	o := base
	o.Binding = verified(t, fx, b)
	s, err := open(o)
	if err != nil {
		t.Fatalf("matching binding refused: %v", err)
	}
	facts, err := s.Facts()
	if err != nil || facts.CaseID != fx.Facts.CaseID || facts.ProvenanceSHA256 != fx.Facts.ProvenanceSHA256 ||
		facts.Oracle != fx.Facts.Oracle || facts.ApprovalAnchorSHA256 != sha {
		t.Fatalf("facts %+v, %v", facts, err)
	}
	if err := evalbind.Check(b, facts); err != nil {
		t.Fatalf("facts do not match the binding they were opened with: %v", err)
	}
	o.RequiredApprovalPurpose = approval.PurposeOperator
	if _, err := open(o); err == nil || !strings.Contains(err.Error(), "OPERATOR approval") {
		t.Fatalf("TEST approval under an OPERATOR requirement: %v", err)
	}
	o.RequiredApprovalPurpose = ""
	if _, err := open(o); err == nil {
		t.Fatal("default purpose (OPERATOR) accepted a TEST approval for a SEALED_EXPORT")
	}
	for name, edit := range map[string]func(*evalbind.Binding){
		"case":        func(b *evalbind.Binding) { b.CaseID = "other-case" },
		"episodes":    func(b *evalbind.Binding) { b.EpisodeIDs = b.EpisodeIDs[:1] },
		"provenance":  func(b *evalbind.Binding) { b.ProvenanceSHA256 = strings.Repeat("0", 64) },
		"approval":    func(b *evalbind.Binding) { b.ApprovalSHA256 = strings.Repeat("0", 64) },
		"anchor":      func(b *evalbind.Binding) { b.ApprovalAnchorSHA256 = strings.Repeat("0", 64) },
		"oracle tree": func(b *evalbind.Binding) { b.Oracle.ArenaTree = strings.Repeat("0", 40) },
		"parity":      func(b *evalbind.Binding) { b.Oracle.ParityResultSHA256 = strings.Repeat("0", 64) },
	} {
		c := binding(fx.Facts)
		edit(&c)
		o := base
		o.Binding = verified(t, fx, c)
		if _, err := open(o); !errors.Is(err, bundle.ErrInvalid) {
			t.Errorf("binding %s differs: %v, want ErrInvalid", name, err)
		}
	}
	// the export-time anchor must be the pinned one (fail closed)
	o = base
	o.Binding = verified(t, fx, b)
	o.TrustAnchorSHA256 = strings.Repeat("0", 64)
	if _, err := open(o); err == nil || !strings.Contains(err.Error(), "anchor") {
		t.Fatalf("export-time anchor differing from the pinned one accepted: %v", err)
	}
	// without a binding (synthetic mode) the approval is still an attestation
	o = base
	o.AllowSynthetic = true
	if _, err := open(o); err != nil {
		t.Fatalf("no binding: %v", err)
	}
}
