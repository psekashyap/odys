package server

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The custody model is tested with an injected numeric policy, kernel
// credentials and account database on throw-away trees; no host account is
// created or changed. Assigning file ownership needs root: without it the
// tree tests are SKIPPED, never passed. Real uid separation, real kernel
// credentials and capabilities are exercised by scripts/isolation-test.sh.

const (
	brainUID, evalUID      = 61001, 61002
	brainReadGID, evalGID  = 61010, 61002
	brainPrimary, intruder = 61001, 61003
	statusFmt              = "Name:\tx\nUid:\t%s\nGid:\t%s\nGroups:\t%s\nCapInh:\t0000000000000000\nCapPrm:\t%s\nCapEff:\t%s\nCapBnd:\t000001ffffffffff\nCapAmb:\t%s\n"
)

var pol = Policy{OwnerUID: 0, BrainUID: brainUID, EvalUID: evalUID, BrainReadGID: brainReadGID, EvalGID: evalGID}

func proc(uid int, gid int, groups ...int) process {
	return process{uids: [4]int{uid, uid, uid, uid}, gids: [4]int{gid, gid, gid, gid}, groups: groups}
}

var (
	evalProc  = proc(evalUID, evalGID, evalGID, brainReadGID)
	brainProc = proc(brainUID, brainPrimary, brainReadGID)
)

// fakeAccounts is an injected account database.
type fakeAccounts struct {
	groups  map[int][]int
	holding map[int][]int
}

func (f fakeAccounts) groupsOf(uid int) ([]int, error) {
	g, ok := f.groups[uid]
	if !ok {
		return nil, errors.New("unknown account")
	}

	return g, nil
}
func (f fakeAccounts) holders(gid int) ([]int, error) { return f.holding[gid], nil }

func goodAccounts() fakeAccounts {
	return fakeAccounts{
		groups:  map[int][]int{brainUID: {brainPrimary, brainReadGID}, evalUID: {evalGID, brainReadGID}},
		holding: map[int][]int{evalGID: {evalUID}, brainReadGID: {brainUID, evalUID}},
	}
}

func TestParseStatus(t *testing.T) {
	text := strings.NewReplacer().Replace("Name:\tx\nUid:\t61002\t61002\t61002\t61002\nGid:\t61002\t61002\t61002\t61002\nGroups:\t61002 61010 \nCapPrm:\t0000000000000000\nCapEff:\t0000000000000000\nCapAmb:\t0000000000000004\n")
	p, err := parseStatus(text)
	if err != nil {
		t.Fatal(err)
	}
	if p.euid() != evalUID || len(p.groups) != 2 || p.capAmb != 4 {
		t.Fatalf("parsed %+v", p)
	}
	if _, err := parseStatus("Uid:\t1\t1\t1\t1\n"); err == nil {
		t.Fatal("status without Gid/Groups/capabilities accepted")
	}
	if _, err := parseStatus(strings.Replace(text, "61002\t61002\t61002\t61002\nGid", "61002\t61002\nGid", 1)); err == nil {
		t.Fatal("truncated Uid line accepted")
	}
	// the running test process parses too
	if _, err := currentProcess(); err != nil {
		t.Fatal(err)
	}
}

func TestParsePolicy(t *testing.T) {
	p, err := ParsePolicy("owner=0,brain-uid=61001,eval-uid=61002,brainread-gid=61010,eval-gid=61002")
	if err != nil || p != pol {
		t.Fatalf("%+v %v", p, err)
	}
	for _, bad := range []string{"", "owner=0", "owner=0,brain-uid=61001,eval-uid=61001,brainread-gid=61010,eval-gid=61002",
		"owner=0,brain-uid=0,eval-uid=61002,brainread-gid=61010,eval-gid=61002", "owner=0,owner=0,brain-uid=1,eval-uid=2,brainread-gid=3,eval-gid=4",
		"owner=0,brain-uid=61001,eval-uid=61002,brainread-gid=61010,eval-gid=61010", "owner=x,brain-uid=1,eval-uid=2,brainread-gid=3,eval-gid=4",
		"owner=61001,brain-uid=61001,eval-uid=61002,brainread-gid=61010,eval-gid=61002", "owner=0,brain-uid=1,eval-uid=2,brainread-gid=3,eval-gid=4,x=5"} {
		if _, err := ParsePolicy(bad); err == nil {
			t.Errorf("policy %q accepted", bad)
		}
	}
}

func TestKernelCredentials(t *testing.T) {
	need, allowed := []int{evalGID, brainReadGID}, []int{evalGID, brainReadGID}
	if err := checkCredentials(evalProc, evalUID, need, allowed); err != nil {
		t.Fatal(err)
	}
	saved := evalProc
	saved.uids[2] = 0
	fsuid := evalProc
	fsuid.uids[3] = brainUID
	gids := evalProc
	gids.gids[2] = 0
	capEff, capPrm, capAmb := evalProc, evalProc, evalProc
	capEff.capEff, capPrm.capPrm, capAmb.capAmb = 1<<2, 1<<1, 1<<2 // CAP_DAC_READ_SEARCH, CAP_DAC_OVERRIDE
	for name, c := range map[string]struct {
		p    process
		want string
	}{
		"saved uid root":            {saved, "uid 3 of 4"},
		"fs uid of another account": {fsuid, "uid 4 of 4"},
		"root":                      {proc(0, 0, 0), "not 61002"},
		"gids differ":               {gids, "gids differ"},
		"effective capability":      {capEff, "capabilities"},
		"permitted capability":      {capPrm, "capabilities"},
		"ambient capability":        {capAmb, "capabilities"},
		"extra supplementary group": {proc(evalUID, evalGID, evalGID, brainReadGID, 100), "group 100"},
		"missing Brain read group":  {proc(evalUID, evalGID, evalGID), "lacks group"},
	} {
		if err := checkCredentials(c.p, evalUID, need, allowed); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAccountDatabase(t *testing.T) {
	if err := checkAccounts(pol, goodAccounts()); err != nil {
		t.Fatal(err)
	}
	brainInEval := goodAccounts()
	brainInEval.groups[brainUID] = []int{brainPrimary, brainReadGID, evalGID}
	evalMissing := goodAccounts()
	evalMissing.groups[evalUID] = []int{evalGID}
	intruderEval := goodAccounts()
	intruderEval.holding[evalGID] = []int{evalUID, intruder}
	intruderRead := goodAccounts()
	intruderRead.holding[brainReadGID] = []int{brainUID, evalUID, intruder}
	unknown := goodAccounts()
	delete(unknown.groups, brainUID)
	for name, a := range map[string]fakeAccounts{"Brain account in the evaluator group": brainInEval, "evaluator account missing a group": evalMissing,
		"intruder in the evaluator group": intruderEval, "intruder in the Brain read group": intruderRead, "Brain account unknown to the system": unknown} {
		if err := checkAccounts(pol, a); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func needRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("SKIPPED: assigning file ownership needs root; scripts/isolation-test.sh covers the model with real uids")
	}
}

type fixture struct{ bundle, key string }

func mk(t *testing.T) fixture {
	t.Helper()
	base := t.TempDir()
	b := filepath.Join(base, "bundle")
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	file := func(p string, uid, gid int, mode os.FileMode) {
		must(os.WriteFile(p, []byte("{}\n"), mode))
		must(os.Chown(p, uid, gid))
		must(os.Chmod(p, mode))
	}
	dir := func(p string, uid, gid int, mode os.FileMode) {
		must(os.Mkdir(p, mode))
		must(os.Chown(p, uid, gid))
		must(os.Chmod(p, mode))
	}
	dir(b, 0, 0, 0o755)
	file(filepath.Join(b, "BUNDLE.json"), 0, 0, 0o644)
	dir(filepath.Join(b, "brain"), 0, brainReadGID, 0o750)
	file(filepath.Join(b, "brain", "SHA256SUMS"), 0, brainReadGID, 0o640)
	dir(filepath.Join(b, "evaluator"), 0, evalGID, 0o750)
	dir(filepath.Join(b, "evaluator", "records"), 0, evalGID, 0o750)
	file(filepath.Join(b, "evaluator", "SHA256SUMS"), 0, evalGID, 0o640)
	file(filepath.Join(b, "evaluator", "records", "q01.json"), 0, evalGID, 0o640)
	dir(filepath.Join(base, "keys"), 0, 0, 0o755)
	k := filepath.Join(base, "keys", "session.key")
	file(k, evalUID, evalGID, 0o400)

	return fixture{b, k}
}

func TestEvaluatorCustodyTree(t *testing.T) {
	needRoot(t)
	f := mk(t)
	if err := checkEvaluatorCustody(f.bundle, f.key, pol, evalProc, goodAccounts()); err != nil {
		t.Fatalf("isolated fixture refused: %v", err)
	}
	cases := []struct {
		name   string
		break_ func(f fixture) error
		want   string
	}{
		{"evaluator file owned by another uid", func(f fixture) error {
			return os.Chown(filepath.Join(f.bundle, "evaluator", "records", "q01.json"), intruder, evalGID)
		}, "trusted owner"},
		{"evaluator file in the wrong group", func(f fixture) error {
			return os.Chown(filepath.Join(f.bundle, "evaluator", "SHA256SUMS"), 0, brainReadGID)
		}, "has group"},
		{"evaluator file group-writable", func(f fixture) error {
			return os.Chmod(filepath.Join(f.bundle, "evaluator", "SHA256SUMS"), 0o660)
		}, "group write"},
		{"evaluator file readable by others", func(f fixture) error {
			return os.Chmod(filepath.Join(f.bundle, "evaluator", "records", "q01.json"), 0o644)
		}, "others"},
		{"evaluator directory traversable by others", func(f fixture) error {
			return os.Chmod(filepath.Join(f.bundle, "evaluator", "records"), 0o751)
		}, "others"},
		{"setgid evaluator file", func(f fixture) error {
			return os.Chmod(filepath.Join(f.bundle, "evaluator", "SHA256SUMS"), 0o640|os.ModeSetgid)
		}, "setgid"},
		{"symlink in the evaluator partition", func(f fixture) error {
			return os.Symlink("/etc/passwd", filepath.Join(f.bundle, "evaluator", "records", "link.json"))
		}, "neither a regular file"},
		{"brain partition readable by others", func(f fixture) error {
			return os.Chmod(filepath.Join(f.bundle, "brain", "SHA256SUMS"), 0o644)
		}, "others"},
		{"group-writable parent directory", func(f fixture) error { return os.Chmod(filepath.Dir(f.bundle), 0o775) }, "writable by group or others"},
		{"parent owned by an untrusted account", func(f fixture) error { return os.Chown(filepath.Dir(f.bundle), intruder, 0) }, "owned by uid"},
		{"world-writable descriptor", func(f fixture) error { return os.Chmod(filepath.Join(f.bundle, "BUNDLE.json"), 0o666) }, "BUNDLE.json"},
		{"session key owned by another account", func(f fixture) error { return os.Chown(f.key, intruder, evalGID) }, "not owned"},
		{"session key readable by its group", func(f fixture) error { return os.Chmod(f.key, 0o440) }, "group or others"},
		{"session key directory writable by others", func(f fixture) error { return os.Chmod(filepath.Dir(f.key), 0o777) }, "writable by group or others"},
	}
	for _, c := range cases {
		f := mk(t)
		if err := c.break_(f); err != nil {
			t.Fatal(err)
		}
		if err := checkEvaluatorCustody(f.bundle, f.key, pol, evalProc, goodAccounts()); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error mentioning %q", c.name, err, c.want)
		}
	}
	// process and account failures are refused before any file is examined
	if err := checkEvaluatorCustody(f.bundle, f.key, pol, brainProc, goodAccounts()); err == nil {
		t.Error("the Brain account passed evaluator custody")
	}
	bad := goodAccounts()
	bad.holding[evalGID] = []int{evalUID, intruder}
	if err := checkEvaluatorCustody(f.bundle, f.key, pol, evalProc, bad); err == nil {
		t.Error("an intruder in the evaluator group passed custody")
	}
}

func TestBrainIdentity(t *testing.T) {
	needRoot(t)
	f := mk(t)
	if err := checkBrainIdentity(f.bundle, pol, brainProc, goodAccounts(), nil); err != nil {
		t.Fatalf("isolated fixture refused: %v", err)
	}
	withCap := brainProc
	withCap.capAmb = 1 << 2
	cases := []struct {
		name       string
		pr         process
		unreadable []string
		want       string
	}{
		{"running as root", proc(0, 0, 0), nil, "not 61001"},
		{"running as the evaluator account", evalProc, nil, "evaluator group"},
		{"holding the evaluator group", proc(brainUID, brainPrimary, brainReadGID, evalGID), nil, "evaluator group"},
		{"holding an unrelated group", proc(brainUID, brainPrimary, brainReadGID, 100), nil, "group 100"},
		{"holding CAP_DAC_READ_SEARCH", withCap, nil, "capabilities"},
		{"asserted-unreadable path that does not exist", brainProc, []string{filepath.Join(f.bundle, "missing.key")}, "expected permission denied"},
		{"asserted-unreadable path that is readable", brainProc, []string{f.key}, "readable by the Brain server"},
	}
	for _, c := range cases {
		err := checkBrainIdentity(f.bundle, pol, c.pr, goodAccounts(), c.unreadable)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error mentioning %q", c.name, err, c.want)
		}
	}
	if err := os.Chmod(filepath.Join(f.bundle, "brain", "SHA256SUMS"), 0o664); err != nil {
		t.Fatal(err)
	}
	if err := checkBrainIdentity(f.bundle, pol, brainProc, goodAccounts(), nil); err == nil {
		t.Error("group-writable brain partition accepted")
	}
}

func TestLocalHolders(t *testing.T) {
	d := t.TempDir()
	_ = os.WriteFile(filepath.Join(d, "passwd"), []byte("odys-eval:x:61002:61002::/:/x\nother:x:61003:61002::/:/x\nodys-brain:x:61001:61001::/:/x\n"), 0o644)
	_ = os.WriteFile(filepath.Join(d, "group"), []byte("odys-eval:x:61002:odys-eval\nodys-brainread:x:61010:odys-brain,odys-eval\n"), 0o644)
	h, err := systemAccounts{etc: d}.holders(evalGID)
	if err != nil || len(h) != 2 {
		t.Fatalf("holders of the evaluator group (primary group counts): %v %v", h, err)
	}
	_ = os.WriteFile(filepath.Join(d, "group"), []byte("odys-eval:x:61002:ghost\n"), 0o644)
	if _, err := (systemAccounts{etc: d}).holders(evalGID); err == nil {
		t.Fatal("a group member unknown to passwd was accepted")
	}
}

// TestProcessIdentityFromKernel: the identity is the kernel's view of this
// process: its effective uid and gid and its supplementary groups.
func TestProcessIdentityFromKernel(t *testing.T) {
	uid, gids, err := ProcessIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if int(uid) != os.Geteuid() || len(gids) == 0 || int(gids[0]) != os.Getegid() {
		t.Fatalf("identity %d %v, process euid %d egid %d", uid, gids, os.Geteuid(), os.Getegid())
	}
	sup, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range sup {
		found := false
		for _, h := range gids {
			found = found || int(h) == g
		}
		if !found {
			t.Fatalf("supplementary group %d missing from %v", g, gids)
		}
	}
}
