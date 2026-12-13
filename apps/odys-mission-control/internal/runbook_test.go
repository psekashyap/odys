package internal_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/localtls"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

const fakeToken = "fake-token-for-a-permission-test"

// TestDemoRunbookTokenIsPrivate keeps the demonstration runbook's
// evaluator-token handling private and fail-closed. It pins the runbook's
// token block and check line, then runs them verbatim (with a stub dev.sh
// printing a fake token, from a permissive umask 022) against fresh and
// hostile states. A fresh state yields an owner-only 0700 directory and a
// 0600 token, and the check passes. Every hostile state is refused before
// a token is written, and leaves what was there untouched:
//   - an existing token, a pre-existing 0644 file, or a symlink (to a file
//     or dangling) at the token path;
//   - an existing directory with the wrong mode, a symlinked directory, a
//     directory owned by another user;
//   - a state directory writable by others.
//
// The check line passes repeatedly on a private token and stops once the
// token is readable by others.
//
// Every prerequisite is required. The tools are part of any gate host, and
// the foreign-owner case needs root, which the gate (scripts/verify.sh, which
// sets ODYS_REQUIRE_ORACLE=1) always has: there it fails rather than skips.
func TestDemoRunbookTokenIsPrivate(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(testkit.ModuleRoot(), "docs", "DEMO-RUNBOOK.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	block := between(t, doc, "# --- evaluator token (fail-closed): begin\n", "# --- evaluator token: end\n")
	check := strings.SplitN(between(t, doc, "# --- token check (repeat before every demonstration)\n", "```"), "\n", 2)[0]
	for _, must := range []string{"set -eu -o noclobber", "umask 077", `mkdir -m 0700 "$d"`, `[ ! -e "$f" ] && [ ! -L "$f" ]`,
		`scripts/dev.sh token > "$f"`, `find "$ODYS_STATE" -maxdepth 0 -perm /022`} {
		if !strings.Contains(block, must) {
			t.Errorf("the token block must contain %q", must)
		}
	}
	if n := strings.Count(doc, "dev.sh token >"); n != 1 {
		t.Errorf("the runbook must write the token exactly once, inside the fail-closed block (%d writes)", n)
	}
	fenced := false
	for _, l := range strings.Split(doc, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fenced = !fenced
		}
		// commands only: the prose may name chmod to forbid it
		if fenced && strings.Contains(l, "chmod") && (strings.Contains(l, "demo-token") || strings.Contains(l, "private")) {
			t.Errorf("the runbook relaxes or repairs token permissions: %s", l)
		}
	}
	if !strings.Contains(check, "STOP: demo token is not private") || !strings.Contains(check, "700 $(id -u) 600 $(id -u)") {
		t.Fatalf("the permission check line is missing or changed: %q", check)
	}
	for _, tool := range []string{"bash", "stat", "find", "mkdir", "ln"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is required to execute the runbook lines: %v", tool, err)
		}
	}

	work := t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	stub := "#!/bin/sh\n[ \"$1\" = token ] && echo " + fakeToken + "\n"
	if err := os.WriteFile(filepath.Join(work, "scripts", "dev.sh"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	// run executes runbook text in bash from umask 022 against state
	run := func(state, script string) (string, error) {
		cmd := exec.Command("bash", "-c", "umask 022; "+script)
		cmd.Dir = work
		cmd.Env = append(os.Environ(), "ODYS_STATE="+state)
		out, err := cmd.CombinedOutput()

		return string(out), err
	}
	// newState is a fresh state directory owned by the caller, mode 0755
	newState := func() string {
		s := filepath.Join(t.TempDir(), "odys-dev")
		if err := os.Mkdir(s, 0o755); err != nil {
			t.Fatal(err)
		}

		return s
	}
	mode := func(p string) (os.FileMode, string) {
		fi, err := os.Lstat(p)
		if err != nil {
			return 0, ""
		}
		b, _ := os.ReadFile(p)

		return fi.Mode(), string(b)
	}

	t.Run("fresh state: 0700 directory, 0600 token, check passes", func(t *testing.T) {
		s := newState()
		if out, err := run(s, block); err != nil {
			t.Fatalf("token block failed: %v\n%s", err, out)
		}
		d, f := filepath.Join(s, "private"), filepath.Join(s, "private", "demo-token")
		for p, want := range map[string]os.FileMode{d: os.ModeDir | 0o700, f: 0o600} {
			if m, _ := mode(p); m != want {
				t.Errorf("%s: mode %v, want %v", p, m, want)
			}
			if out, _ := exec.Command("stat", "-c", "%u", p).Output(); strings.TrimSpace(string(out)) != fmt.Sprint(os.Getuid()) {
				t.Errorf("%s: owner %s, want %d", p, out, os.Getuid())
			}
		}
		if _, body := mode(f); strings.TrimSpace(body) != fakeToken {
			t.Errorf("token content %q", body)
		}
		for i := 0; i < 2; i++ { // repeatable
			if out, err := run(s, check); err != nil || out != "" {
				t.Fatalf("check on a private token: %v %q", err, out)
			}
		}
		if err := os.Chmod(f, 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := run(s, check); err == nil || !strings.Contains(out, "STOP") {
			t.Fatalf("check accepted a token readable by others: %v %q", err, out)
		}
	})

	// refused runs the block on a prepared state and asserts it stopped,
	// wrote no token, and left the token path exactly as prepared
	refused := func(name string, prepare func(s string), why string) {
		t.Run(name, func(t *testing.T) {
			s := newState()
			prepare(s)
			f := filepath.Join(s, "private", "demo-token")
			m0, b0 := mode(f)
			out, err := run(s, block)
			if err == nil || !strings.Contains(out, "STOP") || !strings.Contains(out, why) {
				t.Fatalf("not refused (%v): %q", err, out)
			}
			if m1, b1 := mode(f); m1 != m0 || b1 != b0 || strings.Contains(b1, fakeToken) {
				t.Fatalf("token path changed: %v %q -> %v %q", m0, b0, m1, b1)
			}
		})
	}
	private := func(s string) string {
		d := filepath.Join(s, "private")
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(d, 0o700)

		return d
	}
	write := func(p string, perm os.FileMode) {
		if err := os.WriteFile(p, []byte("previous content\n"), perm); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(p, perm)
	}
	refused("existing token", func(s string) { write(filepath.Join(private(s), "demo-token"), 0o600) }, "already exists")
	refused("pre-existing mode-0644 file", func(s string) { write(filepath.Join(private(s), "demo-token"), 0o644) }, "already exists")
	refused("symlink to another file", func(s string) {
		victim := filepath.Join(s, "victim")
		write(victim, 0o644)
		if err := os.Symlink(victim, filepath.Join(private(s), "demo-token")); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, b := mode(victim); b != "previous content\n" {
				t.Errorf("symlink target written: %q", b)
			}
		})
	}, "already exists")
	refused("dangling symlink", func(s string) {
		target := filepath.Join(s, "not-yet")
		if err := os.Symlink(target, filepath.Join(private(s), "demo-token")); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := os.Lstat(target); err == nil {
				t.Error("dangling symlink target created")
			}
		})
	}, "already exists")
	refused("existing directory with mode 0755", func(s string) {
		d := private(s)
		_ = os.Chmod(d, 0o755)
		t.Cleanup(func() {
			if m, _ := mode(d); m.Perm() != 0o755 {
				t.Errorf("directory repaired to %v instead of refused", m)
			}
		})
	}, "mode 700")
	refused("symlinked directory", func(s string) {
		elsewhere := filepath.Join(s, "elsewhere")
		if err := os.Mkdir(elsewhere, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(s, "private")); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := os.Lstat(filepath.Join(elsewhere, "demo-token")); err == nil {
				t.Error("token written through a symlinked directory")
			}
		})
	}, "mode 700")
	refused("state directory writable by others", func(s string) { _ = os.Chmod(s, 0o777) }, "not writable by others")

	t.Run("directory owned by another user", func(t *testing.T) {
		if os.Getuid() != 0 {
			if os.Getenv("ODYS_REQUIRE_ORACLE") == "1" {
				t.Fatal("the gate runs as root; this case must execute")
			}
			t.Skip("SKIPPED: changing a directory's owner needs root; the gate runs this case")
		}
		s := newState()
		d := private(s)
		if err := os.Chown(d, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		out, err := run(s, block)
		if err == nil || !strings.Contains(out, "mode 700") {
			t.Fatalf("foreign-owned directory accepted (%v): %q", err, out)
		}
		if _, err := os.Lstat(filepath.Join(d, "demo-token")); err == nil {
			t.Fatal("token written into a foreign-owned directory")
		}
	})
}

// between returns the text of doc after start and before the next end.
func between(t *testing.T, doc, start, end string) string {
	t.Helper()
	i := strings.Index(doc, start)
	if i < 0 {
		t.Fatalf("runbook marker missing: %q", start)
	}
	rest := doc[i+len(start):]
	j := strings.Index(rest, end)
	if j < 0 {
		t.Fatalf("runbook marker missing: %q", end)
	}

	return rest[:j]
}

// TestDocsNameExistingTests: every `Test…` token the documents name
// is a function of this module (a trailing * means a prefix). A renamed or
// removed test can no longer leave a stale reference behind.
func TestDocsNameExistingTests(t *testing.T) {
	root := testkit.ModuleRoot()
	funcs := map[string]bool{}
	fn := regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]+)\(`)
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == "dist" || d.Name() == ".git") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, m := range fn.FindAllSubmatch(b, -1) {
			funcs[string(m[1])] = true
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(funcs) < 100 {
		t.Fatalf("only %d test functions found under %s", len(funcs), root)
	}
	docs, err := filepath.Glob(filepath.Join(root, "docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	docs = append(docs, filepath.Join(root, "README.md"))
	token := regexp.MustCompile(`Test[A-Z][A-Za-z0-9_]*\*?`)
	checked := 0
	for _, doc := range docs {
		b, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		for _, tok := range token.FindAllString(string(b), -1) {
			checked++
			if strings.HasSuffix(tok, "*") {
				prefix := strings.TrimSuffix(tok, "*")
				found := false
				for f := range funcs {
					if strings.HasPrefix(f, prefix) {
						found = true

						break
					}
				}
				if !found {
					t.Errorf("%s names %s, but no test function starts with %s", filepath.Base(doc), tok, prefix)
				}
			} else if !funcs[tok] {
				t.Errorf("%s names %s, which is not a function of this module", filepath.Base(doc), tok)
			}
		}
	}
	if checked < 50 {
		t.Fatalf("only %d test references found in the documents", checked)
	}
}

// TestReplayRunbookFingerprintCheckIsExecutable: the runbook's
// trusted-anchor check is executed as written against a real disposable
// authority imported into a fresh NSS store. It passes for the issued
// authority's digest and stops for any other. The test skips when certutil
// (the NSS tools, package libnss3-tools) is not installed; openssl, sha256sum
// and bash are required and their absence fails the test.
func TestReplayRunbookFingerprintCheckIsExecutable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(testkit.ModuleRoot(), "docs", "REPLAY-RUNBOOK.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	block := between(t, doc, "# --- trusted-anchor check: begin", "# --- trusted-anchor check: end\n")
	block = block[strings.Index(block, "\n")+1:] // drop the rest of the marker line
	for _, must := range []string{`certutil -L -d "sql:$NSSDB" -n odys-local-test-ca -a`, "openssl x509 -outform DER", "sha256sum",
		`[ "$got" = "$CA_SHA256" ]`, "STOP: trusted anchor is not the issued authority"} {
		if !strings.Contains(block, must) {
			t.Errorf("the check block must contain %q", must)
		}
	}
	if !strings.Contains(doc, `CA_SHA256="$(awk '/^ca-sha256 /{print $2}' "$PRIV/tls-issue.txt")"`) {
		t.Error("the runbook must capture CA_SHA256 from the issue output")
	}
	if strings.Contains(doc, `sql:$HOME/.pki/nssdb`) {
		t.Error("the runbook must never touch the user-wide NSS store")
	}
	if _, err := exec.LookPath("certutil"); err != nil {
		t.Skip("certutil is not installed (package libnss3-tools); the runbook check calls it")
	}
	for _, tool := range []string{"openssl", "sha256sum", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is required to execute the runbook check: %v", tool, err)
		}
	}
	issued, err := localtls.Issue(localtls.IssueOptions{Hosts: []string{"eval.odys.test"}, Validity: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	nssdb := filepath.Join(dir, "home", ".pki", "nssdb")
	if err := os.MkdirAll(nssdb, 0o700); err != nil {
		t.Fatal(err)
	}
	caPEM := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caPEM, issued.CAPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-N", "-d", "sql:" + nssdb, "--empty-password"}, {"-A", "-d", "sql:" + nssdb, "-t", "C,,", "-n", "odys-local-test-ca", "-i", caPEM}} {
		if out, err := exec.Command("certutil", args...).CombinedOutput(); err != nil {
			t.Fatalf("certutil %v: %v %s", args, err, out)
		}
	}
	run := func(sha string) (string, error) {
		cmd := exec.Command("bash", "-c", block)
		cmd.Env = append(os.Environ(), "NSSDB="+nssdb, "CA_SHA256="+sha)
		out, err := cmd.CombinedOutput()

		return string(out), err
	}
	if out, err := run(issued.Fingerprint); err != nil {
		t.Fatalf("the check refused the issued authority: %v %s", err, out)
	}
	other, err := localtls.Issue(localtls.IssueOptions{Hosts: []string{"eval.odys.test"}, Validity: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := run(other.Fingerprint); err == nil || !strings.Contains(out, "STOP: trusted anchor is not the issued authority") {
		t.Fatalf("the check accepted a foreign digest: %v %s", err, out)
	}
	if out, err := run(""); err == nil {
		t.Fatalf("the check accepted an empty digest: %s", out)
	}
}

// TestReplayRunbookPreflightIsReadOnly: the Day 9 preflight
// block reads only. It calls no writing command and none of the
// supervisor's own subcommands, never sudo, and it fails closed: an
// unanswering user bus is a STOP, and a pgrep that fails (rather than finds
// nothing) is a STOP. It is executed here with stub commands so the
// fail-closed branches are exercised without any Day 9 host.
func TestReplayRunbookPreflightIsReadOnly(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(testkit.ModuleRoot(), "docs", "REPLAY-RUNBOOK.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	block := between(t, doc, "# --- Day 9 read-only preflight: begin", "# --- Day 9 read-only preflight: end\n")
	block = block[strings.Index(block, "\n")+1:]
	// the block is indented inside a list item; strip the three-space indent
	var lines []string
	for _, l := range strings.Split(block, "\n") {
		lines = append(lines, strings.TrimPrefix(l, "   "))
	}
	block = strings.Join(lines, "\n")
	for _, forbidden := range []string{"arena_factory.py check", "--writer-lock", "systemctl --user start", "systemctl --user stop", "systemctl --user restart"} {
		if strings.Contains(block, forbidden) {
			t.Errorf("the preflight block must not contain %q", forbidden)
		}
	}
	writer := regexp.MustCompile(`(?m)(^|[\s;&|(` + "`" + `])(sudo|rm|mv|cp|chmod|chown|touch|tee|truncate|rsync|kill|dd|shred|ln|mkdir|install)(\s|$)`)
	if m := writer.FindString(block); m != "" {
		t.Errorf("the preflight block runs a writing or privileged command: %q", strings.TrimSpace(m))
	}
	for _, l := range strings.Split(block, "\n") {
		if strings.Contains(l, ">") && !strings.Contains(l, ">&2") && !strings.Contains(l, "2>&1") && !strings.Contains(l, "<<") && !strings.Contains(l, "'>'") {
			t.Errorf("the preflight block redirects output to a file: %q", l)
		}
	}
	for _, must := range []string{"python3 -I", "pgrep -af", `systemctl --user list-units 'lr-*' 'arena-factory-*'`, "supervisor_pid", "CASE_START", "CASE-RESULT.json", "RUN.lock", "systemd user bus unavailable"} {
		if !strings.Contains(block, must) {
			t.Errorf("the preflight block must contain %q", must)
		}
	}
	for _, tool := range []string{"bash", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is required: %v", tool, err)
		}
	}
	// stub commands: systemctl and pgrep behave as the scenario says; everything else is the real tool
	run := func(t *testing.T, systemctl, pgrep string, factory func(root string)) (string, error) {
		t.Helper()
		root := t.TempDir()
		bin := filepath.Join(root, "bin")
		if err := os.Mkdir(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{"systemctl": systemctl, "pgrep": pgrep} {
			if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		home := filepath.Join(root, "home")
		fdir := filepath.Join(home, "day9-ops", "nine-family-v1", "LOCAL-RESEARCH-V1", "factory")
		if err := os.MkdirAll(filepath.Join(fdir, "campaigns", "camp", "cases", "case-1"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(fdir, "campaigns", "batches", "batch"), 0o755); err != nil {
			t.Fatal(err)
		}
		write := func(rel, content string) {
			if err := os.WriteFile(filepath.Join(fdir, rel), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		write("campaigns/camp/STATE.json", `{"phase":"COMPLETE","supervisor_pid":null}`)
		write("campaigns/batches/batch/BATCH-STATE.json", `{"phase":"COMPLETE","supervisor_pid":null}`)
		write("campaigns/camp/EVENTS.jsonl", `{"kind":"CASE_START","case":"case-1"}`+"\n"+`{"kind":"CASE_FINALIZED","case":"case-1"}`+"\n")
		write("campaigns/camp/cases/case-1/CASE-RESULT.json", `{}`)
		if factory != nil {
			factory(fdir)
		}
		before := treeDigest(t, root)
		cmd := exec.Command("bash", "-c", block)
		cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + home, "CAMPAIGN=camp", "BATCH=batch", "CASE=case-1"}
		out, err := cmd.CombinedOutput()
		if after := treeDigest(t, root); after != before {
			t.Errorf("the preflight changed the tree it read:\n%s\n%s", before, after)
		}

		return string(out), err
	}
	idle := "echo 'lr-x.service loaded inactive dead'"
	none := "exit 1"
	if out, err := run(t, idle, none, nil); err != nil || !strings.Contains(out, "factory at rest") {
		t.Errorf("at rest: %v %s", err, out)
	}
	for name, tc := range map[string]struct {
		systemctl, pgrep string
		factory          func(string)
		want             string
	}{
		"user bus unavailable": {"echo 'Failed to connect to bus' >&2; exit 1", none, nil, "systemd user bus unavailable"},
		"unit active":          {"echo 'lr-case-1-d9-run.service loaded active running'", none, nil, "not inactive"},
		"controller process":   {idle, "echo '123 arena-factory-production d9-run'; exit 0", nil, "controller processes present"},
		"pgrep failed":         {idle, "exit 2", nil, "pgrep failed"},
		"supervising": {idle, none, func(f string) {
			_ = os.WriteFile(filepath.Join(f, "campaigns", "camp", "STATE.json"), []byte(`{"phase":"SUPERVISING","supervisor_pid":4242}`), 0o644)
		}, "not at rest"},
		"running after a supervisor death": {idle, none, func(f string) {
			_ = os.WriteFile(filepath.Join(f, "campaigns", "camp", "STATE.json"), []byte(`{"phase":"RUNNING","supervisor_pid":null}`), 0o644)
		}, "not at rest"},
		"pending case": {idle, none, func(f string) {
			_ = os.Remove(filepath.Join(f, "campaigns", "camp", "cases", "case-1", "CASE-RESULT.json"))
		}, "pending"},
		"missing state file": {idle, none, func(f string) {
			_ = os.Remove(filepath.Join(f, "campaigns", "batches", "batch", "BATCH-STATE.json"))
		}, "not at rest"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := run(t, tc.systemctl, tc.pgrep, tc.factory)
			if err == nil || !strings.Contains(out, "STOP: ") || !strings.Contains(out, tc.want) {
				t.Errorf("%v %s, want a STOP mentioning %q", err, out, tc.want)
			}
		})
	}
}

// treeDigest lists every path under root with its type, size, mode and
// mtime, the way the factory's own tree digest does.
func treeDigest(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s %v %d %o %d\n", p, d.Type(), fi.Size(), fi.Mode(), fi.ModTime().UnixNano())

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return b.String()
}
