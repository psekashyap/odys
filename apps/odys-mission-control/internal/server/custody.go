package server

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// Policy is the numeric OS trust model of a SEALED_EXPORT deployment
// (scripts/isolate-bundle.sh, docs/SECURITY-MODEL.md). Enforcement uses
// these numbers only: bundle trees and their parents are owned by OwnerUID,
// brain/ is readable through BrainReadGID and evaluator/ through EvalGID,
// and each server runs as its own unprivileged uid.
type Policy struct {
	OwnerUID     int
	BrainUID     int
	EvalUID      int
	BrainReadGID int
	EvalGID      int
}

// Account names isolate-bundle.sh creates; used only to resolve a Policy
// when none is configured.
const (
	BrainUser      = "odys-brain"
	EvalUser       = "odys-eval"
	BrainReadGroup = "odys-brainread"
	EvalGroup      = "odys-eval"
)

func (p Policy) valid() error {
	if p.BrainUID <= 0 || p.EvalUID <= 0 || p.BrainUID == p.EvalUID || p.BrainReadGID <= 0 || p.EvalGID <= 0 || p.BrainReadGID == p.EvalGID ||
		p.OwnerUID < 0 || p.OwnerUID == p.BrainUID || p.OwnerUID == p.EvalUID {
		return errors.New("isolation policy: the Brain and evaluator uids and groups must be distinct, unprivileged and apart from the owner")
	}

	return nil
}

// ParsePolicy reads --isolation-policy:
// "owner=0,brain-uid=N,eval-uid=N,brainread-gid=N,eval-gid=N".
func ParsePolicy(s string) (Policy, error) {
	p := Policy{OwnerUID: -1, BrainUID: -1, EvalUID: -1, BrainReadGID: -1, EvalGID: -1}
	fields := map[string]*int{"owner": &p.OwnerUID, "brain-uid": &p.BrainUID, "eval-uid": &p.EvalUID, "brainread-gid": &p.BrainReadGID, "eval-gid": &p.EvalGID}
	for _, kv := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		n, err := strconv.Atoi(v)
		f, known := fields[k]
		if !ok || err != nil || !known || *f != -1 || n < 0 {
			return Policy{}, fmt.Errorf("isolation policy: bad entry %q", kv)
		}
		*f = n
	}
	for k, f := range fields {
		if *f == -1 {
			return Policy{}, fmt.Errorf("isolation policy: %s is missing", k)
		}
	}

	return p, p.valid()
}

// ResolvePolicy derives the numeric policy from the standard account names
// through the system account database (os/user: NSS when built with cgo).
func ResolvePolicy() (Policy, error) {
	uid := func(n string) (int, error) {
		u, err := user.Lookup(n)
		if err != nil {
			return 0, err
		}

		return strconv.Atoi(u.Uid)
	}
	gid := func(n string) (int, error) {
		g, err := user.LookupGroup(n)
		if err != nil {
			return 0, err
		}

		return strconv.Atoi(g.Gid)
	}
	var p Policy
	var err error
	if p.BrainUID, err = uid(BrainUser); err != nil {
		return p, err
	}
	if p.EvalUID, err = uid(EvalUser); err != nil {
		return p, err
	}
	if p.BrainReadGID, err = gid(BrainReadGroup); err != nil {
		return p, err
	}
	if p.EvalGID, err = gid(EvalGroup); err != nil {
		return p, err
	}

	return p, p.valid()
}

// process is the kernel's view of the checking process (/proc/self/status).
type process struct {
	uids   [4]int // real, effective, saved, filesystem
	gids   [4]int
	groups []int // supplementary groups
	capEff uint64
	capPrm uint64
	capAmb uint64
}

func (p process) euid() int { return p.uids[1] }

// allGroups is the effective gid plus the supplementary groups.
func (p process) allGroups() []int { return append([]int{p.gids[1]}, p.groups...) }

func parseStatus(text string) (process, error) {
	var p process
	seen := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(text))
	ids := func(v string, n int) ([]int, error) {
		f := strings.Fields(v)
		if n > 0 && len(f) != n {
			return nil, fmt.Errorf("want %d ids, got %q", n, v)
		}
		out := make([]int, len(f))
		for i, s := range f {
			x, err := strconv.Atoi(s)
			if err != nil {
				return nil, err
			}
			out[i] = x
		}

		return out, nil
	}
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		var err error
		switch k {
		case "Uid", "Gid":
			var x []int
			if x, err = ids(v, 4); err == nil {
				if k == "Uid" {
					copy(p.uids[:], x)
				} else {
					copy(p.gids[:], x)
				}
			}
		case "Groups":
			p.groups, err = ids(v, 0)
		case "CapEff":
			p.capEff, err = strconv.ParseUint(v, 16, 64)
		case "CapPrm":
			p.capPrm, err = strconv.ParseUint(v, 16, 64)
		case "CapAmb":
			p.capAmb, err = strconv.ParseUint(v, 16, 64)
		default:
			continue
		}
		if err != nil {
			return p, fmt.Errorf("/proc/self/status %s: %v", k, err)
		}
		seen[k] = true
	}
	for _, k := range []string{"Uid", "Gid", "Groups", "CapEff", "CapPrm", "CapAmb"} {
		if !seen[k] {
			return p, fmt.Errorf("/proc/self/status lacks %s", k)
		}
	}

	return p, nil
}

func currentProcess() (process, error) {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return process{}, fmt.Errorf("kernel credentials unavailable: %v", err)
	}

	return parseStatus(string(b))
}

// checkCredentials requires a process whose real, effective, saved and
// filesystem ids are all uid, with no capability at all, and whose groups
// (effective gid and supplementary) include every group in need and
// nothing outside allowed.
func checkCredentials(pr process, uid int, need, allowed []int) error {
	for i, u := range pr.uids {
		if u != uid {
			return fmt.Errorf("kernel uid %d of 4 (real/effective/saved/fs) is %d, not %d", i+1, u, uid)
		}
	}
	if pr.uids[1] == 0 {
		return errors.New("running as root bypasses file permissions")
	}
	if pr.gids[0] != pr.gids[1] || pr.gids[1] != pr.gids[2] || pr.gids[2] != pr.gids[3] {
		return fmt.Errorf("kernel gids differ (%v)", pr.gids)
	}
	if pr.capEff != 0 || pr.capPrm != 0 || pr.capAmb != 0 {
		return fmt.Errorf("the process holds capabilities (effective %x, permitted %x, ambient %x); file permissions could be bypassed", pr.capEff, pr.capPrm, pr.capAmb)
	}
	for _, g := range pr.allGroups() {
		if !slices.Contains(allowed, g) {
			return fmt.Errorf("the process holds group %d, which the isolation policy does not allow", g)
		}
	}
	for _, g := range need {
		if !slices.Contains(pr.allGroups(), g) {
			return fmt.Errorf("the process lacks group %d", g)
		}
	}

	return nil
}

// accounts is the system account database as the checks see it.
type accounts interface {
	// groupsOf is the system's group list for uid (os/user, NSS-backed).
	groupsOf(uid int) ([]int, error)
	// holders lists the local principals holding gid (as primary group or
	// listed member); an additional, local-files check only.
	holders(gid int) ([]int, error)
}

type systemAccounts struct{ etc string }

func (s systemAccounts) groupsOf(uid int) ([]int, error) {
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return nil, err
	}
	ids, err := u.GroupIds()
	if err != nil {
		return nil, err
	}
	out := make([]int, 0, len(ids))
	for _, g := range ids {
		n, err := strconv.Atoi(g)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}

	return out, nil
}

func (s systemAccounts) holders(gid int) ([]int, error) {
	users := map[string]int{}
	var out []int
	add := func(uid int) {
		if !slices.Contains(out, uid) {
			out = append(out, uid)
		}
	}
	scan := func(name string, f func([]string) error) error {
		fh, err := os.Open(filepath.Join(s.etc, name))
		if err != nil {
			return err
		}
		defer fh.Close()
		sc := bufio.NewScanner(fh)
		for sc.Scan() {
			if l := sc.Text(); l != "" && !strings.HasPrefix(l, "#") {
				if err := f(strings.Split(l, ":")); err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
			}
		}

		return sc.Err()
	}
	err := scan("passwd", func(f []string) error {
		if len(f) < 4 {
			return errors.New("malformed entry")
		}
		u, e1 := strconv.Atoi(f[2])
		g, e2 := strconv.Atoi(f[3])
		if e1 != nil || e2 != nil {
			return errors.New("malformed ids")
		}
		users[f[0]] = u
		if g == gid {
			add(u)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}
	err = scan("group", func(f []string) error {
		if len(f) < 4 {
			return errors.New("malformed entry")
		}
		g, err := strconv.Atoi(f[2])
		if err != nil || g != gid || f[3] == "" {
			return nil
		}
		for _, m := range strings.Split(f[3], ",") {
			u, ok := users[m]
			if !ok {
				return fmt.Errorf("group %d lists unknown member %q", gid, m)
			}
			add(u)
		}

		return nil
	})

	return out, err
}

// checkAccounts verifies group membership in the system account database:
// the evaluator group is held only by the evaluator account, the Brain read
// group only by the two server accounts, and the Brain account is never in
// the evaluator group (as the system resolves it).
func checkAccounts(pol Policy, acct accounts) error {
	bg, err := acct.groupsOf(pol.BrainUID)
	if err != nil {
		return fmt.Errorf("Brain account %d: %v", pol.BrainUID, err)
	}
	if slices.Contains(bg, pol.EvalGID) {
		return fmt.Errorf("the system places Brain account %d in evaluator group %d", pol.BrainUID, pol.EvalGID)
	}
	eg, err := acct.groupsOf(pol.EvalUID)
	if err != nil {
		return fmt.Errorf("evaluator account %d: %v", pol.EvalUID, err)
	}
	if !slices.Contains(eg, pol.EvalGID) || !slices.Contains(eg, pol.BrainReadGID) {
		return fmt.Errorf("evaluator account %d is not in groups %d and %d", pol.EvalUID, pol.EvalGID, pol.BrainReadGID)
	}
	for gid, allowed := range map[int][]int{pol.EvalGID: {pol.EvalUID}, pol.BrainReadGID: {pol.BrainUID, pol.EvalUID}} {
		hs, err := acct.holders(gid)
		if err != nil {
			return err
		}
		for _, h := range hs {
			if !slices.Contains(allowed, h) {
				return fmt.Errorf("group %d is held by uid %d, which is not an authorized principal", gid, h)
			}
		}
	}

	return nil
}

// owner returns uid and gid of an lstat result.
func owner(fi fs.FileInfo) (uid, gid int, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}

	return int(st.Uid), int(st.Gid), true
}

// checkTree requires every entry under dir to be a non-symlink regular file
// or directory owned by the trusted account with group gid, without
// special bits, and without any permission beyond owner write and group
// read/traverse (mask 0o027 clear).
func checkTree(dir string, trusted, gid int) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		m := fi.Mode()
		if !m.IsRegular() && !m.IsDir() {
			return fmt.Errorf("%s is neither a regular file nor a directory", p)
		}
		u, g, ok := owner(fi)
		switch {
		case !ok:
			return fmt.Errorf("%s: ownership unavailable", p)
		case u != trusted:
			return fmt.Errorf("%s is owned by uid %d, not the trusted owner uid %d", p, u, trusted)
		case g != gid:
			return fmt.Errorf("%s has group %d, not %d", p, g, gid)
		case m.Perm()&0o027 != 0:
			return fmt.Errorf("%s grants group write or any access to others (mode %v)", p, m.Perm())
		case m&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0:
			return fmt.Errorf("%s carries setuid, setgid or sticky bits", p)
		}

		return nil
	})
}

// checkParents requires dir and every ancestor to be a directory owned by
// root or the trusted account and not writable by group or others, unless
// it is a root-owned sticky directory (such as /tmp): nobody else can then
// rename or replace the path to the bundle or key.
func checkParents(dir string, trusted int) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if abs, err = filepath.EvalSymlinks(abs); err != nil {
		return err
	}
	for d := abs; ; d = filepath.Dir(d) {
		fi, err := os.Lstat(d)
		if err != nil {
			return err
		}
		u, _, ok := owner(fi)
		switch {
		case !ok || !fi.IsDir():
			return fmt.Errorf("%s is not a directory with known ownership", d)
		case u != 0 && u != trusted:
			return fmt.Errorf("parent %s is owned by uid %d (only root or the trusted owner may own the path)", d, u)
		case fi.Mode().Perm()&0o022 != 0 && !(fi.Mode()&fs.ModeSticky != 0 && u == 0):
			return fmt.Errorf("parent %s is writable by group or others (mode %v)", d, fi.Mode().Perm())
		}
		if filepath.Dir(d) == d {
			return nil
		}
	}
}

// checkBundleRoot checks the bundle directory, its parents and the
// descriptor: none may be replaceable by anyone but root or the trusted
// owner.
func checkBundleRoot(bundleDir string, trusted int) error {
	if err := checkParents(bundleDir, trusted); err != nil {
		return err
	}
	d := filepath.Join(bundleDir, "BUNDLE.json")
	fi, err := os.Lstat(d)
	if err != nil {
		return err
	}
	u, _, ok := owner(fi)
	switch {
	case !fi.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file", d)
	case !ok || (u != 0 && u != trusted):
		return fmt.Errorf("%s is not owned by root or the trusted owner", d)
	case fi.Mode().Perm()&0o022 != 0:
		return fmt.Errorf("%s is writable by group or others (mode %v)", d, fi.Mode().Perm())
	}

	return nil
}

// checkEvaluatorCustody is CheckEvaluatorCustody against an explicit
// policy, process and account database (tests inject all three).
func checkEvaluatorCustody(bundleDir, keyFile string, pol Policy, pr process, acct accounts) error {
	if err := pol.valid(); err != nil {
		return err
	}
	if err := checkCredentials(pr, pol.EvalUID, []int{pol.EvalGID, pol.BrainReadGID}, []int{pol.EvalGID, pol.BrainReadGID}); err != nil {
		return fmt.Errorf("evaluator server: %v", err)
	}
	if err := checkAccounts(pol, acct); err != nil {
		return err
	}
	if err := checkBundleRoot(bundleDir, pol.OwnerUID); err != nil {
		return err
	}
	if err := checkTree(filepath.Join(bundleDir, "evaluator"), pol.OwnerUID, pol.EvalGID); err != nil {
		return err
	}
	if err := checkTree(filepath.Join(bundleDir, "brain"), pol.OwnerUID, pol.BrainReadGID); err != nil {
		return err
	}
	fi, err := os.Lstat(keyFile)
	if err != nil {
		return err
	}
	u, _, ok := owner(fi)
	switch {
	case !fi.Mode().IsRegular():
		return fmt.Errorf("session key %s is not a regular file", keyFile)
	case !ok || u != pr.euid():
		return fmt.Errorf("session key %s is not owned by the evaluator server's uid", keyFile)
	case fi.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("session key %s is accessible to group or others (mode %v)", keyFile, fi.Mode().Perm())
	}

	return checkParents(filepath.Dir(keyFile), pol.OwnerUID)
}

// checkBrainIdentity verifies the Brain server's kernel credentials, the
// account database and the bundle, and that every path in unreadable is
// denied to it by the kernel (a missing file is not proof of denial).
func checkBrainIdentity(bundleDir string, pol Policy, pr process, acct accounts, unreadable []string) error {
	if err := pol.valid(); err != nil {
		return err
	}
	if slices.Contains(pr.allGroups(), pol.EvalGID) {
		return fmt.Errorf("the Brain server holds the evaluator group %d", pol.EvalGID)
	}
	// its own primary group is allowed, as long as it is not a policy group
	allowed := []int{pol.BrainReadGID}
	if g := pr.gids[1]; g != pol.EvalGID {
		allowed = append(allowed, g)
	}
	if err := checkCredentials(pr, pol.BrainUID, []int{pol.BrainReadGID}, allowed); err != nil {
		return fmt.Errorf("Brain server: %v", err)
	}
	if err := checkAccounts(pol, acct); err != nil {
		return err
	}
	if err := checkBundleRoot(bundleDir, pol.OwnerUID); err != nil {
		return err
	}
	if err := checkTree(filepath.Join(bundleDir, "brain"), pol.OwnerUID, pol.BrainReadGID); err != nil {
		return err
	}
	for _, p := range unreadable {
		f, err := os.Open(p)
		if err == nil {
			f.Close()
			return fmt.Errorf("%s is readable by the Brain server", p)
		}
		if !errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("%s: expected permission denied, got %v", p, err)
		}
	}

	return nil
}

// ProcessIdentity is the running process's effective uid and all its groups
// (the effective gid, then the supplementary groups) as the kernel reports
// them (/proc/self/status). It is never taken from a flag or a caller. A
// process that cannot read its own credentials gets an error, not a guess.
func ProcessIdentity() (uint32, []uint32, error) {
	p, err := currentProcess()
	if err != nil {
		return 0, nil, err
	}
	conv := func(v int) (uint32, error) {
		if v < 0 || int64(v) > int64(^uint32(0)) {
			return 0, fmt.Errorf("kernel credential %d out of range", v)
		}
		return uint32(v), nil
	}
	uid, err := conv(p.euid())
	if err != nil {
		return 0, nil, err
	}
	var gids []uint32
	for _, g := range p.allGroups() {
		v, err := conv(g)
		if err != nil {
			return 0, nil, err
		}
		gids = append(gids, v)
	}

	return uid, gids, nil
}
