package main

import (
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// D6-LOG-01: the Day-6 kind inotify capacity authority is established and
// verified by scripts/day6/kind-inotify-authority.sh. These tests run the
// real script against fake docker/sudo/sysctl that model one kernel value
// shared by the host and every kind node.

var d6InotifyScript = filepath.Join("..", "..", "..", "scripts", "day6", "kind-inotify-authority.sh")

// The authority is the derivation, not a convenient number.
func TestD6InotifyAuthorityIsTheDerivation(t *testing.T) {
	const baseline, perPod, perFollow, safePods = 100, 2, 1, 198
	raw := baseline + perPod*safePods + perFollow*safePods
	withMargin := int(math.Ceil(float64(raw) * 1.25))
	authority := 1 << int(math.Ceil(math.Log2(float64(withMargin))))
	if raw != 694 || withMargin != 868 || authority != 1024 {
		t.Fatalf("raw=%d margin=%d authority=%d", raw, withMargin, authority)
	}
	src, err := os.ReadFile(d6InotifyScript)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "readonly AUTHORITY=1024\n") || !strings.Contains(string(src), `readonly KEY="fs.inotify.max_user_instances"`) {
		t.Fatal("the script does not declare the derived authority for fs.inotify.max_user_instances")
	}
}

// d6InotifyRig is a fake host: one kernel value (a file), docker listing
// the given nodes, and a call log.
type d6InotifyRig struct {
	dir, calls, kernel string
}

func newD6InotifyRig(t *testing.T, initial string, nodes []string, stuckNode string) d6InotifyRig {
	t.Helper()
	dir := t.TempDir()
	r := d6InotifyRig{dir: dir, calls: filepath.Join(dir, "calls"), kernel: filepath.Join(dir, "kernel")}
	if err := os.WriteFile(r.kernel, []byte(initial+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/usr/bin/env bash\necho \""+name+" $*\" >> "+r.calls+"\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fake("sysctl", `if [ "$1" = "-n" ]; then cat `+r.kernel+`; exit 0; fi
if [ "$1" = "-w" ]; then echo "${2#*=}" > `+r.kernel+`; exit 0; fi
exit 9`)
	fake("sudo", `"$@"`)
	fake("docker", `case "$1" in
ps) printf '%s\n' `+strings.Join(nodes, " ")+`;;
exec) node="$2"; shift 2
  if [ "$node" = "`+stuckNode+`" ]; then
    [ "$1" = "cat" ] && echo 512; exit 0
  fi
  if [ "$1" = "cat" ]; then cat `+r.kernel+`; exit 0; fi
  if [ "$1" = "sysctl" ]; then echo "${3#*=}" > `+r.kernel+`; exit 0; fi;;
esac`)

	return r
}

func (r d6InotifyRig) run(t *testing.T) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", d6InotifyScript)
	cmd.Env = append(os.Environ(), "PATH="+r.dir+":/usr/bin:/bin")
	out, err := cmd.CombinedOutput()

	return string(out), err
}

func (r d6InotifyRig) callLog(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(r.calls)

	return string(b)
}

var d6Nodes = []string{"arena-day6-control-plane", "arena-day6-worker", "arena-day6-worker2"}

func TestD6InotifyScriptEstablishesTheAuthorityEverywhere(t *testing.T) {
	r := newD6InotifyRig(t, "512", d6Nodes, "")
	out, err := r.run(t)
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	for _, want := range []string{"host fs.inotify.max_user_instances=1024 (was 512)", "INOTIFY_AUTHORITY=1024 ESTABLISHED"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
	for _, n := range d6Nodes {
		if !strings.Contains(out, "node "+n+" fs.inotify.max_user_instances=1024") {
			t.Fatalf("node %s not verified:\n%s", n, out)
		}
	}
	calls := r.callLog(t)
	writes := 0
	for _, line := range strings.Split(calls, "\n") {
		if strings.HasPrefix(line, "sysctl -w") {
			writes++
		}
	}
	if writes != 1 || !strings.Contains(calls, "sudo sysctl -w fs.inotify.max_user_instances=1024") {
		t.Fatalf("want exactly one write of the authority:\n%s", calls)
	}
	for _, forbidden := range []string{"/etc/sysctl", "tee", "max_user_watches", "max_queued_events", "sysctl -p"} {
		if strings.Contains(calls, forbidden) {
			t.Fatalf("script touched %q:\n%s", forbidden, calls)
		}
	}
}

// Idempotent: already at the authority, nothing is written.
func TestD6InotifyScriptIsIdempotent(t *testing.T) {
	r := newD6InotifyRig(t, "1024", d6Nodes, "")
	if out, err := r.run(t); err != nil || !strings.Contains(out, "(was 1024)") {
		t.Fatalf("err=%v\n%s", err, out)
	}
	if strings.Contains(r.callLog(t), "sysctl -w") {
		t.Fatal("wrote a value that was already the authority")
	}
}

// Fail closed: a node that cannot be brought to the authority, or a
// cluster without its three nodes.
func TestD6InotifyScriptFailsClosed(t *testing.T) {
	stuck := newD6InotifyRig(t, "512", d6Nodes, "arena-day6-worker2")
	if out, err := stuck.run(t); err == nil || !strings.Contains(out, "node arena-day6-worker2 fs.inotify.max_user_instances=512, want 1024") {
		t.Fatalf("a node below the authority passed: err=%v\n%s", err, out)
	}
	missing := newD6InotifyRig(t, "512", d6Nodes[:2], "")
	if out, err := missing.run(t); err == nil || !strings.Contains(out, "has 2 running nodes, want 3") {
		t.Fatalf("a two-node cluster passed: err=%v\n%s", err, out)
	}
	if out, err := exec.Command("bash", d6InotifyScript, "extra").CombinedOutput(); err == nil {
		t.Fatalf("an argument was accepted:\n%s", out)
	}
}
