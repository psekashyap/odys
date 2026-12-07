package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestOneApprovalsRootForGovernanceTheCLIAndTheUI: with no ODYS_APPROVALS_DIR, the root `odys ui` hands the brain
// server (`odys approvals-root`) is the root connector/approvals.py default_root() gives governance and the one
// `odys approve|deny` writes to (<local home>/connector/approvals). A request opened there by the connector is listed
// by the UI; an approval written through the UI's writer is what governance's check reads as approved; a denial
// written by the CLI is what the UI lists.
func TestOneApprovalsRootForGovernanceTheCLIAndTheUI(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	_, file, _, _ := runtime.Caller(0)
	repo, _ := filepath.Abs(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
	odys := filepath.Join(repo, "odys")
	if _, err := os.Stat(filepath.Join(repo, "factory", "connector", "approvals.py")); err != nil {
		t.Skip("the connector is not in this checkout")
	}
	home := t.TempDir()
	t.Setenv("HOME", home) // the CLI's defaults stay out of the real home
	t.Setenv("ODYS_LOCAL_HOME", filepath.Join(home, "local"))
	t.Setenv(approvalsRootEnv, "")
	os.Unsetenv(approvalsRootEnv)
	t.Setenv("XDG_STATE_HOME", "")

	out, err := exec.Command(odys, "approvals-root").Output()
	if err != nil {
		t.Fatalf("odys approvals-root: %v", err)
	}
	root := strings.TrimSpace(string(out))
	if root != filepath.Join(home, "local", "connector", "approvals") {
		t.Fatalf("the approvals root is %q", root)
	}
	approve, deny := strings.Repeat("a1", 32), strings.Repeat("d2", 32)
	python := func(script string, args ...string) string {
		t.Helper()
		b, err := exec.Command(py, append([]string{"-I", "-B", "-c", "import sys; sys.path.insert(0, sys.argv[1])\n" + script, repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("python: %v %s", err, b)
		}
		return strings.TrimSpace(string(b))
	}
	// the connector opens two requests in its default root (governance's, not a root named for the test)
	python(`import time
from factory.connector import approvals as ap
for h in sys.argv[2:]:
    ap.Approvals(ap.default_root()).request(h, {'decision_id': 'dec-' + h[:4], 'episode': 'ep1', 'incident': 'inc-1',
        'action': {'type': 'rollback', 'params': {}}, 'target': {'namespace': 'arena-ep1', 'workload': {'kind': 'deployment', 'name': 'checkout'}},
        'tier': 'HIGH', 'evidence_ref': None, 'summary': 'rollback'}, 600, time.time() - 5)
print(ap.default_root())`, approve, deny)

	// the brain server, configured as `odys ui` configures it, lists both
	lr, err := liveRemediation("", "", false, func(k string) string { return map[string]string{approvalsRootEnv: root}[k] })
	if err != nil {
		t.Fatal(err)
	}
	set, _, err := lr.Approvals()
	if err != nil || len(set.Pending) != 2 {
		t.Fatalf("the UI does not list the connector's requests: %+v %v", set, err)
	}

	// approve in the UI: the one writer, `odys approve`, into the same root ...
	w, err := newApprovalsCommand(odys, lr.ApprovalsRoot())
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(context.Background(), "approve", approve, "approved in the UI"); err != nil {
		t.Fatal(err)
	}
	// ... is what governance reads as approved
	if got := python(`import time
from factory.connector import approvals as ap
p, ev = ap.Approvals(ap.default_root()).check(sys.argv[2], time.time())
print('OK' if not p and ev['approver_kind'] == 'local_user' else 'PROBLEMS %s' % p)`, approve); got != "OK" {
		t.Fatalf("governance does not read the UI's approval: %s", got)
	}

	// deny with the CLI, in its own default root: the UI lists the denial and nothing pending
	cmd := exec.Command(odys, "deny", deny, "--reason", "denied with the CLI")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("odys deny: %v %s", err, b)
	}
	set, _, err = lr.Approvals()
	if err != nil || len(set.Pending) != 0 || len(set.Decided) != 2 {
		t.Fatalf("after the CLI's denial: %+v %v", set, err)
	}
	verdicts := map[string]string{}
	for _, d := range set.Decided {
		verdicts[d.DecisionHash] = d.Verdict + "/" + d.Reason
	}
	if verdicts[approve] != "APPROVED/approved in the UI" || verdicts[deny] != "DENIED/denied with the CLI" {
		t.Fatalf("decided %v", verdicts)
	}
}
