// Package trustconfig loads a deployment's root of trust: the root-owned
// operator configuration (odys.deployment.v1), the keyset and the pinned
// release it names. Nothing is taken from a bundle or a command line
// beyond the configuration directory's absolute path and the server's
// role.
//
// Custody is checked on open descriptors: the path is walked from "/" one
// component at a time with openat(2) and O_NOFOLLOW, every inventory entry
// is checked with fstatat(2) without following symlinks, and every file a
// role reads is fstat-ed through the descriptor it is then read from.
// Nothing writable by anyone but root, no symlink, no hard link and no
// unexpected entry is accepted.
//
// What this proves, and what it does not: a loaded Authority reflects the
// configuration at load time. Pins and monotonic sequences stop an
// attacker who cannot modify the trusted operator configuration; they do
// not stop a compromise, or a rollback, of that configuration by its
// administrator (root). No server uses this package yet (R-3).
package trustconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
)

// DeploymentSchema is the operator configuration's schema.
const DeploymentSchema = "odys.deployment.v1"

// evaluatorBindingDomain is the evaluator binding's commitment domain
// (evalbind.Schema; equality is tested). It is a schema name only: this
// package, which the Brain server may use, never decodes a binding.
const evaluatorBindingDomain = "odys.bundle-release.evaluator.v1"

// The trust directory's fixed inventory.
const (
	FileDeployment     = "deployment.json"
	FileKeyset         = "keyset.json"
	FileApprovalAnchor = "approval-anchor.json"
	DirReleases        = "releases"
)

// Refusal codes added by this package (release.Refusal is the error type).
const (
	CodeCustody   release.Code = "custody"
	CodeInventory release.Code = "inventory"
	CodeKeysetPin release.Code = "keyset_pin"
	CodeClock     release.Code = "clock_floor"
	CodeConfig    release.Code = "config"
	CodeRole      release.Code = "role"
)

// trustedOwner owns every directory and file of the trust path.
const trustedOwner = 0

// Role is the server a load is for. The Brain role never opens the
// evaluator-only files (the evidence-approval anchor and evaluator
// bindings); it checks their custody by fstatat only.
type Role int

// Roles.
const (
	RoleBrain Role = iota + 1
	RoleEvaluator
)

// Deployment is the root administrator's configuration. It pins, outside
// any bundle: the deployment, its public origins, the Keyset Authority
// fingerprints and keyset digest, the evidence-approval anchor digest, and
// the exact release, bundle and sequence to serve.
type Deployment struct {
	Schema               string          `json:"schema"`
	DeploymentID         string          `json:"deployment_id"`
	Environment          string          `json:"environment"`
	Origins              release.Origins `json:"origins"`
	Keyset               KeysetPin       `json:"keyset"`
	ApprovalAnchorSHA256 string          `json:"approval_anchor_sha256"`
	Expected             Expected        `json:"expected"`
	MinReleaseSequence   uint64          `json:"min_release_sequence"`
	ClockFloor           string          `json:"clock_floor"`
}

// KeysetPin pins the keyset file and its authority.
type KeysetPin struct {
	SHA256                string   `json:"sha256"`
	MinSequence           uint64   `json:"min_sequence"`
	AuthorityFingerprints []string `json:"authority_fingerprints"`
}

// Expected is the exact release the deployment serves.
type Expected struct {
	ReleaseID string `json:"release_id"`
	BundleID  string `json:"bundle_id"`
	Sequence  uint64 `json:"sequence"`
}

// ServerIdentity is the account a server runs as: every file it reads
// must be readable by it, and nothing on the trust path may be owned or
// writable by it.
type ServerIdentity struct {
	UID  uint32
	GIDs []uint32
}

// Authority is a loaded, verified root of trust. Its state is private:
// accessors return copies or immutable verified objects, and nothing can
// substitute another deployment pin, keyset or release after loading.
type Authority struct {
	dep  Deployment
	ks   *release.VerifiedKeyset
	rel  *release.VerifiedRelease
	role Role
	id   ServerIdentity
	dir  string
	fs   fsys
}

// Deployment is a copy of the verified configuration.
func (a *Authority) Deployment() Deployment {
	d := a.dep
	d.Keyset.AuthorityFingerprints = append([]string(nil), a.dep.Keyset.AuthorityFingerprints...)

	return d
}

// Keyset is the verified keyset.
func (a *Authority) Keyset() *release.VerifiedKeyset { return a.ks }

// Release is the verified, pinned release.
func (a *Authority) Release() *release.VerifiedRelease { return a.rel }

// Load verifies the trust directory trustDir (absolute) for a server of
// role running as id, under policy p, at now. It refuses absent,
// corrupted, substituted, stale or ambiguous authority.
func Load(trustDir string, role Role, id ServerIdentity, p release.Policy, now time.Time) (*Authority, error) {
	return load(defaultFS(), trustDir, role, id, p, now)
}

func load(f fsys, trustDir string, role Role, id ServerIdentity, p release.Policy, now time.Time) (*Authority, error) {
	switch {
	case role != RoleBrain && role != RoleEvaluator:
		return nil, release.Refuse(CodeRole, "unknown server role")
	case id.UID == trustedOwner:
		return nil, release.Refuse(CodeConfig, "a server never runs as root")
	}
	td, err := walk(f, trustDir, id)
	if err != nil {
		return nil, err
	}
	defer td.close()
	if err := checkInventory(td, id); err != nil {
		return nil, err
	}
	raw, err := readChecked(td, FileDeployment, id)
	if err != nil {
		return nil, err
	}
	var d Deployment
	if err := release.DecodeCanonical(raw, &d); err != nil {
		return nil, err
	}
	if err := d.check(now); err != nil {
		return nil, err
	}
	ksRaw, err := readChecked(td, FileKeyset, id)
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(ksRaw); hex.EncodeToString(sum[:]) != d.Keyset.SHA256 {
		return nil, release.Refuse(CodeKeysetPin, "keyset.json is not the keyset the deployment pins")
	}
	ks, err := release.VerifyKeyset(ksRaw, release.KeysetPin{DeploymentID: d.DeploymentID,
		AuthorityFingerprints: d.Keyset.AuthorityFingerprints, MinSequence: d.Keyset.MinSequence}, p, now)
	if err != nil {
		return nil, err
	}
	if ks.Keyset().Environment != d.Environment {
		return nil, release.Refuse(release.CodeTestAuthority, "deployment environment %q, keyset environment %q", d.Environment, ks.Keyset().Environment)
	}
	rd, err := openCheckedDir(td, DirReleases, id)
	if err != nil {
		return nil, err
	}
	defer rd.close()
	relRaw, err := readChecked(rd, d.Expected.ReleaseID+".json", id)
	if err != nil {
		return nil, err
	}
	rel, err := release.VerifyRelease(relRaw, ks, release.Pin{DeploymentID: d.DeploymentID, ReleaseID: d.Expected.ReleaseID,
		BundleID: d.Expected.BundleID, Sequence: d.Expected.Sequence, MinSequence: d.MinReleaseSequence, Origins: d.Origins}, p, now)
	if err != nil {
		return nil, err
	}
	a := &Authority{dep: d, ks: ks, rel: rel, role: role, id: ServerIdentity{UID: id.UID, GIDs: append([]uint32(nil), id.GIDs...)}, dir: trustDir, fs: f}
	a.dep.Keyset.AuthorityFingerprints = append([]string(nil), d.Keyset.AuthorityFingerprints...)

	return a, nil
}

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (d Deployment) check(now time.Time) error {
	bad := func(f string) error { return release.Refuse(CodeConfig, "deployment.json field %s", f) }
	switch {
	case d.Schema != DeploymentSchema:
		return release.Refuse(release.CodeSchema, "deployment schema %q", d.Schema)
	case !release.IsID(d.DeploymentID):
		return bad("deployment_id")
	case d.Environment != release.EnvProduction && d.Environment != release.EnvTest:
		return bad("environment")
	case !hex64.MatchString(d.Keyset.SHA256):
		return bad("keyset.sha256")
	case d.Keyset.MinSequence == 0:
		return bad("keyset.min_sequence")
	case len(d.Keyset.AuthorityFingerprints) == 0:
		return bad("keyset.authority_fingerprints")
	case !hex64.MatchString(d.ApprovalAnchorSHA256):
		return bad("approval_anchor_sha256")
	case !release.IsID(d.Expected.ReleaseID):
		return bad("expected.release_id")
	case !hex64.MatchString(d.Expected.BundleID):
		return bad("expected.bundle_id")
	case d.Expected.Sequence == 0 || d.MinReleaseSequence == 0:
		return bad("expected.sequence / min_release_sequence")
	case d.Expected.Sequence < d.MinReleaseSequence:
		return release.Refuse(release.CodeSequenceBelowMinimum, "the pinned release sequence %d is below the deployment minimum %d", d.Expected.Sequence, d.MinReleaseSequence)
	}
	seen := map[string]bool{}
	for _, f := range d.Keyset.AuthorityFingerprints {
		if !hex64.MatchString(f) || seen[f] {
			return bad("keyset.authority_fingerprints (sha256, unique)")
		}
		seen[f] = true
	}
	if err := d.Origins.Check(); err != nil {
		return err
	}
	floor, ok := release.ParseTime(d.ClockFloor)
	if !ok {
		return bad("clock_floor")
	}
	if now.Before(floor) {
		return release.Refuse(CodeClock, "the clock (%s) is before the deployment's clock floor %s", now.UTC().Format(time.RFC3339), d.ClockFloor)
	}

	return nil
}

// walk opens trustDir one component at a time from "/", refusing a
// symlink, a non-directory, and any directory that is not root-owned, is
// writable by group or others (no sticky exception), or that the server
// cannot traverse.
func walk(f fsys, trustDir string, id ServerIdentity) (dir, error) {
	if !path.IsAbs(trustDir) || path.Clean(trustDir) != trustDir || trustDir == "/" {
		return nil, release.Refuse(CodeCustody, "%q: the trust directory must be an absolute, clean path below /", trustDir)
	}
	cur, err := f.root()
	if err != nil {
		return nil, release.Refuse(CodeCustody, "/: %v", err)
	}
	if err := checkDir(cur, "/", id); err != nil {
		cur.close()
		return nil, err
	}
	at := ""
	for _, c := range strings.Split(strings.TrimPrefix(trustDir, "/"), "/") {
		at += "/" + c
		next, err := cur.openDir(c)
		cur.close()
		if err != nil {
			return nil, release.Refuse(CodeCustody, "%s: %v", at, err)
		}
		if err := checkDir(next, at, id); err != nil {
			next.close()
			return nil, err
		}
		cur = next
	}

	return cur, nil
}

func checkDir(d dir, at string, id ServerIdentity) error {
	m, err := d.stat()
	if err != nil {
		return release.Refuse(CodeCustody, "%s: %v", at, err)
	}
	switch {
	case !m.mode.IsDir():
		return release.Refuse(CodeCustody, "%s: not a directory", at)
	case m.uid != trustedOwner:
		return release.Refuse(CodeCustody, "%s: owned by uid %d, not root", at, m.uid)
	case m.mode.Perm()&0o022 != 0:
		return release.Refuse(CodeCustody, "%s: writable by group or others (mode %04o)", at, m.mode.Perm())
	case !permits(m, id, 0o1):
		return release.Refuse(CodeCustody, "%s: the server account cannot traverse it", at)
	}

	return nil
}

// permits reports whether id has the permission bit (1 = x, 4 = r) on m
// as group member or other (never as owner: the owner is root).
func permits(m meta, id ServerIdentity, bit fs.FileMode) bool {
	if m.mode.Perm()&bit != 0 {
		return true
	}
	if m.mode.Perm()&(bit<<3) != 0 {
		for _, g := range id.GIDs {
			if g == m.gid {
				return true
			}
		}
	}

	return false
}

var (
	releaseName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{7,63}\.json$`)
	bindingName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{7,63}\.eval\.json$`)
)

// checkInventory refuses an ambiguous or badly held trust directory: only
// the fixed names may exist, each required entry must, releases/ holds
// only release and evaluator-binding files, and every file's custody is
// checked by fstatat without opening it, so no role needs read access to
// files it does not use.
func checkInventory(td dir, id ServerIdentity) error {
	names, err := td.names()
	if err != nil {
		return release.Refuse(CodeInventory, "trust directory: %v", err)
	}
	want := map[string]bool{FileDeployment: true, FileKeyset: true, FileApprovalAnchor: true, DirReleases: true}
	for _, n := range names {
		if !want[n] {
			return release.Refuse(CodeInventory, "unexpected entry %q in the trust directory", n)
		}
		delete(want, n)
	}
	if len(want) > 0 {
		missing := make([]string, 0, len(want))
		for n := range want {
			missing = append(missing, n)
		}
		sort.Strings(missing)
		return release.Refuse(CodeInventory, "missing: %s", strings.Join(missing, ", "))
	}
	for _, n := range []string{FileDeployment, FileKeyset, FileApprovalAnchor} {
		if err := checkEntry(td, n, id); err != nil {
			return err
		}
	}
	rd, err := openCheckedDir(td, DirReleases, id)
	if err != nil {
		return err
	}
	defer rd.close()
	rnames, err := rd.names()
	if err != nil {
		return release.Refuse(CodeInventory, "releases/: %v", err)
	}
	for _, n := range rnames {
		if !releaseName.MatchString(n) && !bindingName.MatchString(n) {
			return release.Refuse(CodeInventory, "unexpected entry %q in releases/", n)
		}
		if err := checkEntry(rd, n, id); err != nil {
			return err
		}
	}

	return nil
}

// fileCustody refuses anything but a single-link regular file owned by
// root, writable by root only, without special bits, within the size
// bound.
func fileCustody(m meta, name string, id ServerIdentity) error {
	switch {
	case m.mode&fs.ModeSymlink != 0:
		return release.Refuse(CodeCustody, "%s: is a symlink (never followed)", name)
	case !m.mode.IsRegular():
		return release.Refuse(CodeCustody, "%s: not a regular file (%v)", name, m.mode.Type())
	case m.nlink != 1:
		return release.Refuse(CodeCustody, "%s: has %d hard links", name, m.nlink)
	case m.uid != trustedOwner || m.uid == id.UID:
		return release.Refuse(CodeCustody, "%s: owned by uid %d, not root", name, m.uid)
	case m.mode.Perm()&0o022 != 0:
		return release.Refuse(CodeCustody, "%s: writable by group or others (mode %04o)", name, m.mode.Perm())
	case m.mode&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0:
		return release.Refuse(CodeCustody, "%s: setuid, setgid or sticky bit", name)
	case m.size > release.MaxDocumentBytes:
		return release.Refuse(CodeCustody, "%s: larger than %d bytes", name, release.MaxDocumentBytes)
	}

	return nil
}

func checkEntry(d dir, name string, id ServerIdentity) error {
	m, err := d.lstat(name)
	if err != nil {
		return release.Refuse(CodeCustody, "%s: %v", name, err)
	}

	return fileCustody(m, name, id)
}

func openCheckedDir(parent dir, name string, id ServerIdentity) (dir, error) {
	d, err := parent.openDir(name)
	if err != nil {
		return nil, release.Refuse(CodeCustody, "%s: %v", name, err)
	}
	if err := checkDir(d, name, id); err != nil {
		d.close()
		return nil, err
	}

	return d, nil
}

// readChecked opens name without following symlinks or blocking, checks
// the open descriptor (custody, and readable by the server) and reads the
// content from that same descriptor.
func readChecked(d dir, name string, id ServerIdentity) ([]byte, error) {
	f, err := d.openFile(name)
	if err != nil {
		return nil, release.Refuse(CodeCustody, "%s: %v", name, err)
	}
	defer f.close()
	m, err := f.stat()
	if err != nil {
		return nil, release.Refuse(CodeCustody, "%s: %v", name, err)
	}
	if err := fileCustody(m, name, id); err != nil {
		return nil, err
	}
	if !permits(m, id, 0o4) {
		return nil, release.Refuse(CodeCustody, "%s: the server account cannot read it", name)
	}
	b, err := f.readAll(release.MaxDocumentBytes)
	if err != nil {
		return nil, release.Refuse(CodeCustody, "%s: %v", name, err)
	}

	return b, nil
}

// Pinned names the evaluator-only files ReadPinned can return. There is no
// path argument: each kind has one fixed name and one expected digest.
type Pinned int

// Pinned kinds.
const (
	// PinnedApprovalAnchor is approval-anchor.json; its sha256 must equal
	// the deployment's approval_anchor_sha256.
	PinnedApprovalAnchor Pinned = iota + 1
	// PinnedEvaluatorBinding is releases/<pinned release id>.eval.json;
	// sha256(domain + "\x00" + bytes) must equal the pinned release's
	// evaluator_binding_sha256 (the bytes are canonical; evalbind.Verify
	// then decodes them).
	PinnedEvaluatorBinding
)

// ReadPinned re-walks the trust path with fresh, verified directory
// handles and reads one evaluator-only file for the evaluator role,
// returning its bytes only if they match the expected digest. The Brain
// role can never read these files.
func (a *Authority) ReadPinned(kind Pinned) ([]byte, error) {
	if a.role != RoleEvaluator {
		return nil, release.Refuse(CodeRole, "evaluator-only files are not available to this role")
	}
	td, err := walk(a.fs, a.dir, a.id)
	if err != nil {
		return nil, err
	}
	defer td.close()
	switch kind {
	case PinnedApprovalAnchor:
		b, err := readChecked(td, FileApprovalAnchor, a.id)
		if err != nil {
			return nil, err
		}
		if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != a.dep.ApprovalAnchorSHA256 {
			return nil, release.Refuse(CodeConfig, "approval-anchor.json is not the anchor the deployment pins")
		}
		return b, nil
	case PinnedEvaluatorBinding:
		rd, err := openCheckedDir(td, DirReleases, a.id)
		if err != nil {
			return nil, err
		}
		defer rd.close()
		b, err := readChecked(rd, a.dep.Expected.ReleaseID+".eval.json", a.id)
		if err != nil {
			return nil, err
		}
		if sum := sha256.Sum256(append([]byte(evaluatorBindingDomain+"\x00"), b...)); hex.EncodeToString(sum[:]) != a.rel.Release().EvaluatorBindingSHA256 {
			return nil, release.Refuse(release.CodeBinding, "the evaluator binding is not the one the pinned release commits to")
		}
		return b, nil
	}

	return nil, release.Refuse(CodeInventory, "unknown pinned file kind")
}
