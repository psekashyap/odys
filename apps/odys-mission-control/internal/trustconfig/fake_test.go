package trustconfig

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io/fs"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
)

// The fake filesystem simulates root-owned metadata, which an unprivileged
// test cannot create on disk. Genuine root-owned /etc/odys custody is NOT
// tested here (see TestRealDescriptors for what the real openat path
// proves).

type fnode struct {
	m        meta
	symlink  bool
	data     []byte
	children map[string]*fnode
	opened   bool // set when openFile opened it: role checks assert on it
}

func fdirNode(perm fs.FileMode) *fnode {
	return &fnode{m: meta{mode: fs.ModeDir | perm, nlink: 2}, children: map[string]*fnode{}}
}

func ffileNode(perm fs.FileMode, gid uint32, data []byte) *fnode {
	return &fnode{m: meta{mode: perm, gid: gid, nlink: 1, size: int64(len(data))}, data: data}
}

type fakeFS struct{ top *fnode }

func (f fakeFS) root() (dir, error) { return fdir{f.top}, nil }

type fdir struct{ n *fnode }

func (d fdir) stat() (meta, error) { return d.n.m, nil }

func (d fdir) child(name string) (*fnode, error) {
	c, ok := d.n.children[name]
	switch {
	case !ok:
		return nil, errors.New("does not exist")
	case c.symlink:
		return nil, errors.New("is a symlink (never followed)")
	}

	return c, nil
}

func (d fdir) lstat(name string) (meta, error) {
	c, ok := d.n.children[name]
	if !ok {
		return meta{}, errors.New("does not exist")
	}
	if c.symlink {
		return meta{mode: fs.ModeSymlink | 0o777, nlink: 1}, nil
	}

	return c.m, nil
}

func (d fdir) openDir(name string) (dir, error) {
	c, err := d.child(name)
	if err != nil {
		return nil, err
	}
	if !c.m.mode.IsDir() {
		return nil, errors.New("is not a directory")
	}

	return fdir{c}, nil
}

func (d fdir) openFile(name string) (file, error) {
	c, err := d.child(name)
	if err != nil {
		return nil, err
	}
	c.opened = true

	return ffile{c}, nil
}

func (d fdir) names() ([]string, error) {
	out := make([]string, 0, len(d.n.children))
	for k := range d.n.children {
		out = append(out, k)
	}
	sort.Strings(out)

	return out, nil
}

func (fdir) close() error { return nil }

type ffile struct{ n *fnode }

func (f ffile) stat() (meta, error) { return f.n.m, nil }

func (f ffile) readAll(max int64) ([]byte, error) {
	if int64(len(f.n.data)) > max {
		return nil, errors.New("larger than the size limit")
	}

	return append([]byte(nil), f.n.data...), nil
}

func (ffile) close() error { return nil }

// ---- TEST authority fixtures (disposable keys derived in memory) ----

var now = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

const (
	trustDir  = "/etc/odys"
	evalGID   = 990
	brainUID  = 991
	brainGID  = 992
	deployID  = "odys-test-deploy-a"
	releaseA  = "rel-test-0001"
	bindingGr = evalGID
)

var (
	brainID = ServerIdentity{UID: brainUID, GIDs: []uint32{brainGID}}
	evalID  = ServerIdentity{UID: 993, GIDs: []uint32{evalGID}}
)

func testKey(label string) ed25519.PrivateKey {
	s := sha256.Sum256([]byte("odys-test-seed:" + label))

	return ed25519.NewKeyFromSeed(s[:])
}

func pubOf(k ed25519.PrivateKey) ed25519.PublicKey { return k.Public().(ed25519.PublicKey) }
func b64(b []byte) string                          { return base64.StdEncoding.EncodeToString(b) }
func ts(t time.Time) string                        { return t.UTC().Format("2006-01-02T15:04:05Z") }
func shaHex(b []byte) string                       { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func hexOf(label string) string                    { return shaHex([]byte(label)) }

func canon(t *testing.T, v any) []byte {
	t.Helper()
	b, err := release.Canonical(v)
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func sign(t *testing.T, k ed25519.PrivateKey, domain string, v any) string {
	t.Helper()

	return b64(ed25519.Sign(k, append([]byte(domain+"\x00"), canon(t, v)...)))
}

// deploymentFixture is one TEST deployment's whole trust directory.
type deploymentFixture struct {
	ka, rk     ed25519.PrivateKey
	keyset     release.Keyset
	rel        release.Release
	bind       evalbind.Binding
	dep        Deployment
	anchor     []byte
	descriptor []byte
}

func newDeployment(t *testing.T) *deploymentFixture {
	t.Helper()
	f := &deploymentFixture{ka: testKey("keyset-authority"), rk: testKey("release-key-1"),
		anchor: []byte(`{"schema":"odys.trust-anchor.v1","keys":[]}`), descriptor: []byte(`{"bundle":"A"}`)}
	f.keyset = release.Keyset{Schema: release.KeysetSchema, DeploymentID: deployID, Environment: release.EnvTest, Sequence: 4,
		IssuedAt: ts(now.Add(-time.Hour)), ExpiresAt: ts(now.Add(30 * 24 * time.Hour)),
		Keys: []release.Key{{KeyID: release.KeyIDOf(pubOf(f.rk)), Purpose: release.PurposeRelease, Operator: "odys-test-release-authority",
			PublicKey: b64(pubOf(f.rk)), NotBefore: ts(now.Add(-24 * time.Hour)), NotAfter: ts(now.Add(90 * 24 * time.Hour)), Status: release.StatusActive}}}
	f.bind = evalbind.Binding{Schema: evalbind.Schema, ReleaseID: releaseA, DeploymentID: deployID, Nonce: hexOf("nonce"), CaseID: "synthetic-case-01",
		EpisodeIDs: []string{"ep-0123456789abcdef0123"}, ProvenanceSHA256: hexOf("p"), ApprovalSHA256: hexOf("a"), ApprovalID: "approval-test-1",
		ApprovalKeyID: "0123456789abcdef", ApprovalAnchorSHA256: shaHex(f.anchor), ClassificationSHA256: hexOf("c"),
		Oracle: evalbind.Oracle{ArenaRevision: strings.Repeat("6", 40), ArenaTree: strings.Repeat("5", 40), OracleRecordSHA256: hexOf("o"),
			EpisodeInspectSHA256: hexOf("i"), EpisodeArchiveSHA256: hexOf("r"), ParityStatus: evalbind.ParityPass, ParityResultSHA256: hexOf("q")}}
	origins := release.Origins{Brain: "https://brain.odys.test", Evaluator: "https://eval.odys.test"}
	f.rel = release.Release{Schema: release.ReleaseSchema, ReleaseID: releaseA, DeploymentID: deployID, Sequence: 7,
		Bundle:  release.BundleBinding{BundleID: shaHex(f.descriptor), BundleKind: release.KindSealedExport, BrainSeal: hexOf("bs"), EvaluatorSeal: hexOf("es")},
		Origins: origins, WebAssetsSHA256: hexOf("web"),
		Validity: release.Validity{IssuedAt: ts(now.Add(-time.Hour)), NotBefore: ts(now.Add(-time.Hour)), ExpiresAt: ts(now.Add(7 * 24 * time.Hour))},
		KeyID:    release.KeyIDOf(pubOf(f.rk))}
	f.recommit(t)
	f.dep = Deployment{Schema: DeploymentSchema, DeploymentID: deployID, Environment: release.EnvTest, Origins: origins,
		Keyset:               KeysetPin{MinSequence: 3, AuthorityFingerprints: []string{release.Fingerprint(pubOf(f.ka))}},
		ApprovalAnchorSHA256: shaHex(f.anchor),
		Expected:             Expected{ReleaseID: releaseA, BundleID: f.rel.Bundle.BundleID, Sequence: 7},
		MinReleaseSequence:   5, ClockFloor: ts(now.Add(-30 * 24 * time.Hour))}

	return f
}

func (f *deploymentFixture) recommit(t *testing.T) {
	t.Helper()
	c, err := evalbind.Commitment(f.bind)
	if err != nil {
		t.Fatal(err)
	}
	f.rel.EvaluatorBindingSHA256 = c
}

func (f *deploymentFixture) keysetRaw(t *testing.T) []byte {
	return canon(t, release.SignedKeyset{Keyset: f.keyset, AuthorityPub: b64(pubOf(f.ka)), Signature: sign(t, f.ka, release.KeysetSchema, f.keyset)})
}

func (f *deploymentFixture) releaseRaw(t *testing.T, r release.Release) []byte {
	return canon(t, release.SignedRelease{Release: r, Signature: sign(t, f.rk, release.ReleaseSchema, r)})
}

// tree builds the root-owned filesystem holding the fixture's trust
// directory under /etc/odys, with the production modes: directories 0755,
// shared files 0644, the evaluator-only files (approval anchor, evaluator
// binding) 0640 root:odys-eval.
func (f *deploymentFixture) tree(t *testing.T) fakeFS {
	t.Helper()
	ks := f.keysetRaw(t)
	f.dep.Keyset.SHA256 = shaHex(ks)
	root, etc, odys, rels := fdirNode(0o755), fdirNode(0o755), fdirNode(0o755), fdirNode(0o755)
	root.children["etc"], etc.children["odys"], odys.children[DirReleases] = etc, odys, rels
	odys.children[FileDeployment] = ffileNode(0o644, 0, canon(t, f.dep))
	odys.children[FileKeyset] = ffileNode(0o644, 0, ks)
	odys.children[FileApprovalAnchor] = ffileNode(0o640, bindingGr, f.anchor)
	rels.children[releaseA+".json"] = ffileNode(0o644, 0, f.releaseRaw(t, f.rel))
	rels.children[releaseA+".eval.json"] = ffileNode(0o640, bindingGr, canon(t, f.bind))

	return fakeFS{top: root}
}

// at returns the node at a slash path below the root.
func (fs fakeFS) at(p string) *fnode {
	n := fs.top
	for _, c := range strings.Split(strings.Trim(p, "/"), "/") {
		if c != "" {
			n = n.children[c]
		}
	}

	return n
}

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
