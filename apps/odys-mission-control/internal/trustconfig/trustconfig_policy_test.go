//go:build odys_testpolicy

package trustconfig

import (
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
)

// These tests need a deployment that verifies, so they use the TEST policy,
// which exists only under the odys_testpolicy build tag (scripts/verify.sh
// runs them in their own step). Everything is TEST authority.

func testPolicy() release.Policy { return release.TestOnlyPolicy() }

// TestLoadTestDeployment: a complete TEST deployment loads for both roles.
// The Brain role never opens the evaluator-only files; the evaluator role
// reads them only through ReadPinned, digest-checked.
func TestLoadTestDeployment(t *testing.T) {
	d := newDeployment(t)
	tree := d.tree(t)
	a, err := load(tree, trustDir, RoleBrain, brainID, testPolicy(), now)
	if err != nil {
		t.Fatalf("valid TEST deployment refused for the Brain role: %v", err)
	}
	r := a.Release().Release()
	if r.ReleaseID != releaseA || r.Bundle.BundleID != d.dep.Expected.BundleID {
		t.Fatalf("loaded release %s / %s", r.ReleaseID, r.Bundle.BundleID)
	}
	if err := a.Release().BindBundle(d.descriptor, release.KindSealedExport, r.Bundle.BrainSeal, r.Bundle.EvaluatorSeal); err != nil {
		t.Fatal(err)
	}
	if tree.at("/etc/odys/approval-anchor.json").opened || tree.at("/etc/odys/releases/"+releaseA+".eval.json").opened {
		t.Fatal("the Brain role opened an evaluator-only file")
	}
	_, err = a.ReadPinned(PinnedEvaluatorBinding)
	wantCode(t, "Brain role reads the evaluator binding", err, CodeRole)
	_, err = a.ReadPinned(PinnedApprovalAnchor)
	wantCode(t, "Brain role reads the approval anchor", err, CodeRole)

	ev, err := load(tree, trustDir, RoleEvaluator, evalID, testPolicy(), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ev.ReadPinned(PinnedApprovalAnchor); err != nil {
		t.Fatalf("anchor: %v", err)
	}
	raw, err := ev.ReadPinned(PinnedEvaluatorBinding)
	if err != nil {
		t.Fatalf("binding: %v", err)
	}
	if _, err := evalbind.Verify(raw, ev.Release()); err != nil {
		t.Fatalf("binding refused: %v", err)
	}
	_, err = ev.ReadPinned(Pinned(99))
	wantCode(t, "unknown pinned kind", err, CodeInventory)
	tree.at("/etc/odys/approval-anchor.json").data = []byte(`{"schema":"odys.trust-anchor.v1","keys":["attacker"]}`)
	_, err = ev.ReadPinned(PinnedApprovalAnchor)
	wantCode(t, "substituted approval anchor", err, CodeConfig)
	if evaluatorBindingDomain != evalbind.Schema {
		t.Fatal("binding domain differs from evalbind.Schema")
	}
}

// TestAuthorityImmutable: the loaded authority hands out copies, so its pin
// cannot be edited after loading.
func TestAuthorityImmutable(t *testing.T) {
	d := newDeployment(t)
	a, err := load(d.tree(t), trustDir, RoleBrain, brainID, testPolicy(), now)
	if err != nil {
		t.Fatal(err)
	}
	dep := a.Deployment()
	dep.Expected.BundleID, dep.Keyset.AuthorityFingerprints[0] = hexOf("attacker bundle"), hexOf("attacker authority")
	if got := a.Deployment(); got.Expected.BundleID != d.dep.Expected.BundleID || got.Keyset.AuthorityFingerprints[0] != d.dep.Keyset.AuthorityFingerprints[0] {
		t.Fatal("editing the returned deployment changed the loaded authority")
	}
}

// TestValidSignedSwapRefused: B is a second, valid, correctly signed release
// (another bundle, same key and deployment). However B is placed, a
// deployment pinned to A never serves it.
func TestValidSignedSwapRefused(t *testing.T) {
	d := newDeployment(t)
	b := d.rel
	b.ReleaseID, b.Sequence, b.Supersedes = "rel-test-0002", 8, releaseA
	b.Bundle.BundleID, b.Bundle.BrainSeal = hexOf("bundle B"), hexOf("brain seal B")
	bRaw := d.releaseRaw(t, b)

	tree := d.tree(t)
	tree.at("/etc/odys/releases").children["rel-test-0002.json"] = ffileNode(0o644, 0, bRaw)
	a, err := load(tree, trustDir, RoleBrain, brainID, testPolicy(), now)
	if err != nil || a.Release().Release().ReleaseID != releaseA {
		t.Fatalf("pinned A not loaded beside B: %v", err)
	}
	tree = d.tree(t)
	tree.at("/etc/odys/releases/" + releaseA + ".json").data = bRaw
	_, err = load(tree, trustDir, RoleBrain, brainID, testPolicy(), now)
	wantCode(t, "B under A's file name", err, release.CodeReleasePin)
	b.ReleaseID, b.Sequence, b.Supersedes = releaseA, 7, ""
	tree = d.tree(t)
	tree.at("/etc/odys/releases/" + releaseA + ".json").data = d.releaseRaw(t, b)
	_, err = load(tree, trustDir, RoleBrain, brainID, testPolicy(), now)
	wantCode(t, "B impersonating A", err, release.CodeBundlePin)
	tree = d.tree(t)
	delete(tree.at("/etc/odys/releases").children, releaseA+".json")
	tree.at("/etc/odys/releases").children["rel-test-0002.json"] = ffileNode(0o644, 0, bRaw)
	_, err = load(tree, trustDir, RoleBrain, brainID, testPolicy(), now)
	wantCode(t, "pinned release absent", err, CodeCustody)
}

// TestStaleAuthorityRefused: rollback of the release or the keyset, a
// revoked or expired key, an expired release, an unpinned authority.
func TestStaleAuthorityRefused(t *testing.T) {
	cases := []struct {
		name string
		edit func(t *testing.T, d *deploymentFixture) fakeFS
		at   time.Time
		code release.Code
	}{
		{"older release under the pinned name", func(t *testing.T, d *deploymentFixture) fakeFS {
			old := d.rel
			old.ReleaseID, old.Sequence = "rel-test-0000", 6
			tree := d.tree(t)
			tree.at("/etc/odys/releases/" + releaseA + ".json").data = d.releaseRaw(t, old)
			return tree
		}, now, release.CodeReleasePin},
		{"older keyset pinned, below the minimum", func(t *testing.T, d *deploymentFixture) fakeFS {
			d.keyset.Sequence = 2
			return d.tree(t)
		}, now, release.CodeKeysetRollback},
		{"release key revoked", func(t *testing.T, d *deploymentFixture) fakeFS {
			d.keyset.Keys[0].Status, d.keyset.Keys[0].RevokedAt = release.StatusRevoked, ts(now.Add(-time.Minute))
			return d.tree(t)
		}, now, release.CodeRevoked},
		{"release expired", func(t *testing.T, d *deploymentFixture) fakeFS { return d.tree(t) }, now.Add(8 * 24 * time.Hour), release.CodeReleaseExpired},
		{"keyset expired", func(t *testing.T, d *deploymentFixture) fakeFS { return d.tree(t) }, now.Add(31 * 24 * time.Hour), release.CodeKeysetExpired},
		{"keyset authority not pinned", func(t *testing.T, d *deploymentFixture) fakeFS {
			d.dep.Keyset.AuthorityFingerprints = []string{hexOf("another authority")}
			return d.tree(t)
		}, now, release.CodeUnknownSigner},
		{"another deployment's keyset", func(t *testing.T, d *deploymentFixture) fakeFS {
			d.keyset.DeploymentID = "odys-test-deploy-b"
			return d.tree(t)
		}, now, release.CodeDeploymentMismatch},
		{"TEST keyset behind a PRODUCTION-labelled deployment", func(t *testing.T, d *deploymentFixture) fakeFS {
			d.dep.Environment = release.EnvProduction
			return d.tree(t)
		}, now, release.CodeTestAuthority},
	}
	for _, c := range cases {
		d := newDeployment(t)
		tree := c.edit(t, d)
		_, err := load(tree, trustDir, RoleBrain, brainID, testPolicy(), c.at)
		wantCode(t, c.name, err, c.code)
	}
}

// TestApprovalTransplantRefused (independent review C-1): the evaluator
// binding of another release, installed under the pinned release's name,
// is refused by ReadPinned's digest check, and by evalbind.Verify.
func TestApprovalTransplantRefused(t *testing.T) {
	d := newDeployment(t)
	other := d.bind
	other.ReleaseID, other.CaseID = "rel-test-0002", "canary-case-91d2"
	tree := d.tree(t)
	tree.at("/etc/odys/releases/" + releaseA + ".eval.json").data = canon(t, other)
	ev, err := load(tree, trustDir, RoleEvaluator, evalID, testPolicy(), now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = ev.ReadPinned(PinnedEvaluatorBinding)
	wantCode(t, "transplanted binding (ReadPinned)", err, release.CodeBinding)
	_, err = evalbind.Verify(canon(t, other), ev.Release())
	wantCode(t, "transplanted binding (evalbind)", err, release.CodeBinding)
}
