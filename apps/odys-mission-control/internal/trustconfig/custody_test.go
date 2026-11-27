package trustconfig

import (
	"io/fs"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
)

// These tests run under release.Production(), the only run-time policy.
// Every case is refused before or by the keyset check, so no TEST
// authority is ever accepted here; tests that need a verifying TEST
// deployment are in trustconfig_policy_test.go (build tag odys_testpolicy).

// TestCustodyRefusals: each custody defect of the trust path or of an
// inventory file is refused with code custody, inventory or config before
// any content is trusted.
func TestCustodyRefusals(t *testing.T) {
	cases := []struct {
		name string
		path string
		id   ServerIdentity
		edit func(fs fakeFS)
		code release.Code
	}{
		{"relative trust path", "etc/odys", brainID, nil, CodeCustody},
		{"unclean trust path", "/etc/../etc/odys", brainID, nil, CodeCustody},
		{"trailing slash", "/etc/odys/", brainID, nil, CodeCustody},
		{"root as trust path", "/", brainID, nil, CodeCustody},
		{"server runs as root", trustDir, ServerIdentity{UID: 0}, nil, CodeConfig},
		{"trust directory absent", "/etc/odys-missing", brainID, nil, CodeCustody},
		{"symlinked ancestor", trustDir, brainID, func(f fakeFS) { f.at("/etc").symlink = true }, CodeCustody},
		{"symlinked trust directory", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys").symlink = true }, CodeCustody},
		{"ancestor owned by another user", trustDir, brainID, func(f fakeFS) { f.at("/etc").m.uid = 1000 }, CodeCustody},
		{"world-writable sticky ancestor (like /tmp)", trustDir, brainID, func(f fakeFS) {
			f.at("/etc").m.mode = fs.ModeDir | fs.ModeSticky | 0o777
		}, CodeCustody},
		{"group-writable trust directory", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys").m.mode = fs.ModeDir | 0o775 }, CodeCustody},
		{"trust directory owned by the server", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys").m.uid = brainUID }, CodeCustody},
		{"server cannot traverse", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys").m.mode = fs.ModeDir | 0o750 }, CodeCustody},
		{"unexpected entry", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys").children["deployment.json.bak"] = ffileNode(0o644, 0, []byte("x")) }, CodeInventory},
		{"second deployment file (ambiguous)", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys").children["deployment2.json"] = ffileNode(0o644, 0, []byte("x")) }, CodeInventory},
		{"deployment.json absent", trustDir, brainID, func(f fakeFS) { delete(f.at("/etc/odys").children, FileDeployment) }, CodeInventory},
		{"keyset.json absent", trustDir, brainID, func(f fakeFS) { delete(f.at("/etc/odys").children, FileKeyset) }, CodeInventory},
		{"approval anchor absent", trustDir, brainID, func(f fakeFS) { delete(f.at("/etc/odys").children, FileApprovalAnchor) }, CodeInventory},
		{"releases/ absent", trustDir, brainID, func(f fakeFS) { delete(f.at("/etc/odys").children, DirReleases) }, CodeInventory},
		{"releases/ is a symlink", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys/releases").symlink = true }, CodeCustody},
		{"unexpected file in releases/", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys/releases").children["notes.txt"] = ffileNode(0o644, 0, nil) }, CodeInventory},
		{"deployment.json is a symlink", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys/deployment.json").symlink = true }, CodeCustody},
		{"keyset.json owned by the server", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys/keyset.json").m.uid = brainUID }, CodeCustody},
		{"keyset.json owned by another user", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys/keyset.json").m.uid = 1000 }, CodeCustody},
		{"group-writable deployment.json", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys/deployment.json").m.mode = 0o664 }, CodeCustody},
		{"world-writable evaluator binding", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys/releases/" + releaseA + ".eval.json").m.mode = 0o646 }, CodeCustody},
		{"setuid file", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys/keyset.json").m.mode = fs.ModeSetuid | 0o644 }, CodeCustody},
		{"hard-linked file", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys/keyset.json").m.nlink = 2 }, CodeCustody},
		{"FIFO in place of a file", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys/keyset.json").m.mode = fs.ModeNamedPipe | 0o644 }, CodeCustody},
		{"directory in place of a file", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys").children[FileKeyset] = fdirNode(0o755) }, CodeCustody},
		{"oversized file", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys/keyset.json").m.size = release.MaxDocumentBytes + 1 }, CodeCustody},
		{"server cannot read deployment.json", trustDir, brainID, func(f fakeFS) { f.at("/etc/odys/deployment.json").m.mode = 0o600 }, CodeCustody},
	}
	for _, c := range cases {
		d := newDeployment(t)
		tree := d.tree(t)
		if c.edit != nil {
			c.edit(tree)
		}
		_, err := load(tree, c.path, RoleBrain, c.id, release.Production(), now)
		wantCode(t, c.name, err, c.code)
	}
}

// TestDeploymentConfigRefusals: a corrupted, ambiguous, stale or
// substituted configuration is refused.
func TestDeploymentConfigRefusals(t *testing.T) {
	cases := []struct {
		name string
		edit func(t *testing.T, d *deploymentFixture, f fakeFS)
		code release.Code
	}{
		{"corrupted deployment.json", func(t *testing.T, d *deploymentFixture, f fakeFS) {
			f.at("/etc/odys/deployment.json").data = []byte(`{"schema":`)
		}, release.CodeMalformed},
		{"duplicate key in deployment.json", func(t *testing.T, d *deploymentFixture, f fakeFS) {
			raw := string(canon(t, d.dep))
			f.at("/etc/odys/deployment.json").data = []byte(`{"schema":"x",` + raw[1:])
		}, release.CodeDuplicateKey},
		{"pretty-printed deployment.json", func(t *testing.T, d *deploymentFixture, f fakeFS) {
			f.at("/etc/odys/deployment.json").data = append(canon(t, d.dep), '\n')
		}, release.CodeNoncanonical},
		{"substituted keyset", func(t *testing.T, d *deploymentFixture, f fakeFS) {
			d.keyset.Sequence = 9
			f.at("/etc/odys/keyset.json").data = d.keysetRaw(t)
		}, CodeKeysetPin},
		{"clock before the floor (rolled back)", func(t *testing.T, d *deploymentFixture, f fakeFS) {
			d.dep.ClockFloor = ts(now.Add(time.Hour))
			f.at("/etc/odys/deployment.json").data = canon(t, d.dep)
		}, CodeClock},
		{"origins share a credential host", func(t *testing.T, d *deploymentFixture, f fakeFS) {
			d.dep.Origins = release.Origins{Brain: "https://odys.test", Evaluator: "https://odys.test:8443"}
			f.at("/etc/odys/deployment.json").data = canon(t, d.dep)
		}, release.CodeOrigin},
		{"http origin", func(t *testing.T, d *deploymentFixture, f fakeFS) {
			d.dep.Origins.Brain = "http://brain.odys.test"
			f.at("/etc/odys/deployment.json").data = canon(t, d.dep)
		}, release.CodeOrigin},
		{"pinned sequence below the minimum (stale pin)", func(t *testing.T, d *deploymentFixture, f fakeFS) {
			d.dep.MinReleaseSequence = 8
			f.at("/etc/odys/deployment.json").data = canon(t, d.dep)
		}, release.CodeSequenceBelowMinimum},
		{"no keyset authority pinned", func(t *testing.T, d *deploymentFixture, f fakeFS) {
			d.dep.Keyset.AuthorityFingerprints = []string{}
			f.at("/etc/odys/deployment.json").data = canon(t, d.dep)
		}, CodeConfig},
		{"duplicate authority fingerprint", func(t *testing.T, d *deploymentFixture, f fakeFS) {
			d.dep.Keyset.AuthorityFingerprints = append(d.dep.Keyset.AuthorityFingerprints, d.dep.Keyset.AuthorityFingerprints[0])
			f.at("/etc/odys/deployment.json").data = canon(t, d.dep)
		}, CodeConfig},
		{"unknown environment", func(t *testing.T, d *deploymentFixture, f fakeFS) {
			d.dep.Environment = "STAGING"
			f.at("/etc/odys/deployment.json").data = canon(t, d.dep)
		}, CodeConfig},
	}
	for _, c := range cases {
		d := newDeployment(t)
		tree := d.tree(t)
		c.edit(t, d, tree)
		_, err := load(tree, trustDir, RoleBrain, brainID, release.Production(), now)
		wantCode(t, c.name, err, c.code)
	}
}

// TestTestDeploymentRefusedInProduction: a TEST deployment, a TEST keyset,
// or a TEST keyset behind a deployment relabelled PRODUCTION never loads
// under the production policy.
func TestTestDeploymentRefusedInProduction(t *testing.T) {
	d := newDeployment(t)
	_, err := load(d.tree(t), trustDir, RoleBrain, brainID, release.Production(), now)
	wantCode(t, "TEST deployment under Production", err, release.CodeTestAuthority)

	d = newDeployment(t)
	d.dep.Environment = release.EnvProduction
	_, err = load(d.tree(t), trustDir, RoleBrain, brainID, release.Production(), now)
	wantCode(t, "deployment relabelled PRODUCTION over a TEST keyset", err, release.CodeTestAuthority)
}
