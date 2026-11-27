//go:build linux && (amd64 || arm64) && odys_testpolicy

package trustconfig

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
)

// TestRealLoadTestDeployment loads a complete TEST deployment from a
// disposable root-owned directory on the real filesystem, through Load's
// descriptor walk, for both roles; then shows that a validly signed
// release B written under the pinned name is refused.
func TestRealLoadTestDeployment(t *testing.T) {
	td := rootOwnedTrustDir(t)
	d := newDeployment(t)
	ks := d.keysetRaw(t)
	d.dep.Keyset.SHA256 = shaHex(ks)
	installReal(t, td,
		map[string][]byte{FileDeployment: canon(t, d.dep), FileKeyset: ks, FileApprovalAnchor: d.anchor},
		map[string][]byte{releaseA + ".json": d.releaseRaw(t, d.rel)},
		map[string][]byte{releaseA + ".eval.json": canon(t, d.bind)})

	brain := ServerIdentity{UID: 65534, GIDs: []uint32{65534}}
	a, err := Load(td, RoleBrain, brain, testPolicy(), now)
	if err != nil {
		t.Fatalf("real TEST deployment refused for the Brain role: %v", err)
	}
	if a.Release().Release().Bundle.BundleID != d.dep.Expected.BundleID {
		t.Fatal("wrong bundle")
	}
	ev, err := Load(td, RoleEvaluator, ServerIdentity{UID: 65534, GIDs: []uint32{evalGID}}, testPolicy(), now)
	if err != nil {
		t.Fatalf("real TEST deployment refused for the evaluator role: %v", err)
	}
	raw, err := ev.ReadPinned(PinnedEvaluatorBinding)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := evalbind.Verify(raw, ev.Release()); err != nil {
		t.Fatal(err)
	}
	b := d.rel
	b.ReleaseID, b.Sequence = "rel-test-0002", 8
	b.Bundle.BundleID = hexOf("bundle B")
	p := filepath.Join(td, DirReleases, releaseA+".json")
	mustOK(t, os.WriteFile(p, d.releaseRaw(t, b), 0o644))
	_, err = Load(td, RoleBrain, brain, testPolicy(), now)
	wantCode(t, "real: validly signed B under A's name", err, release.CodeReleasePin)
}
