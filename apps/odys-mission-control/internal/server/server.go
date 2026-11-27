// Package server holds what both ODYS server binaries share: the /meta
// route, the disabled operator surface and the OS-isolation self-test.
package server

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/resource"
)

// Kinds of server.
const (
	KindBrain     = "BRAIN"
	KindEvaluator = "EVALUATOR"
)

// OperatorContract is the schema of the disabled operator actions.
const OperatorContract = "odys.operator-action.v1"

// Meta is GET /api/v1/meta.
type Meta struct {
	APIVersion     string `json:"api_version"`
	ServerKind     string `json:"server_kind"`
	BundleID       string `json:"bundle_id,omitempty"`
	BundleKind     string `json:"bundle_kind,omitempty"`
	Synthetic      *bool  `json:"synthetic"`
	Authenticated  bool   `json:"authenticated"`
	Role           string `json:"role,omitempty"`
	SessionExpires string `json:"session_expires,omitempty"`
	OperatorState  string `json:"operator_actions"`
}

// WriteMeta answers /api/v1/meta. Meta is plain metadata, never data, so it
// is not wrapped in a data-state envelope.
func WriteMeta(w http.ResponseWriter, m Meta) {
	m.APIVersion = envelope.APIVersion
	m.OperatorState = "DISABLED"
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = jsonEncode(w, m)
}

// PolicyFlag registers --isolation-policy.
func PolicyFlag(fs *flag.FlagSet, s *string) {
	fs.StringVar(s, "isolation-policy", "", "numeric OS trust policy owner=0,brain-uid=N,eval-uid=N,brainread-gid=N,eval-gid=N "+
		"(default: resolved from the odys-brain/odys-eval/odys-brainread accounts)")
}

// LoadPolicy parses --isolation-policy, or resolves the standard accounts
// through the system account database when it is empty.
func LoadPolicy(s string) (Policy, error) {
	if s == "" {
		return ResolvePolicy()
	}

	return ParsePolicy(s)
}

// MemoryFlag registers --memory-limit.
func MemoryFlag(fs *flag.FlagSet, n *int64) {
	fs.Int64Var(n, "memory-limit", resource.DefaultBudget, "memory ceiling in bytes: Go soft limit and decode preflight budget")
}

// ApplyMemoryLimit applies --memory-limit.
func ApplyMemoryLimit(n int64) { resource.SetBudget(n) }

// RegisterOperator mounts the disabled operator surface: every method and
// role gets 501 with the contract reference.
func RegisterOperator(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/operator/", func(w http.ResponseWriter, _ *http.Request) {
		envelope.Write(w, http.StatusNotImplemented, envelope.NotImplemented(OperatorContract))
	})
}

// IsOperatorPath accepts POSTs to the operator surface so they reach the 501.
func IsOperatorPath(p string) bool { return strings.HasPrefix(p, "/api/v1/operator/") }

// ErrIsolation reports a Brain process that can read evaluator storage.
var ErrIsolation = errors.New("server: OS isolation self-test failed: this process can read the evaluator partition")

// ErrCustody reports evaluator storage readable beyond its owner and group.
var ErrCustody = errors.New("server: evaluator custody check failed")

// IsolationRequired reports whether a bundle kind makes OS-level isolation
// mandatory. A SEALED_EXPORT bundle may hold real evaluator-private
// evidence, so the Brain server cannot be started on it without isolation;
// no flag disables this.
func IsolationRequired(bundleKind string) bool { return bundleKind == "SEALED_EXPORT" }

// CheckBrainIsolation proves the calling process cannot traverse, list or
// stat inside <bundle>/evaluator, which must exist, and then checks the
// complete trust model (custody.go): the process runs as the Brain account
// without the evaluator group, the bundle and its parents are owned by a
// trusted account, brain/ belongs to the Brain read group, the evaluator
// group is held only by the evaluator account, and every path in
// unreadable (the evaluator session key) is denied by the kernel. It is run
// before any bundle content is read. Root (or any process the kernel lets
// bypass file permissions) can never pass: a permission-denied open is
// required, not merely a missing file.
func CheckBrainIsolation(bundleDir string, unreadable []string, policy string) error {
	if os.Geteuid() == 0 {
		return fmt.Errorf("%w (running as root bypasses file permissions)", ErrIsolation)
	}
	pol, err := LoadPolicy(policy)
	if err != nil {
		return fmt.Errorf("%w (%v)", ErrIsolation, err)
	}
	pr, err := currentProcess()
	if err != nil {
		return fmt.Errorf("%w (%v)", ErrIsolation, err)
	}
	if err := checkBrainIdentity(bundleDir, pol, pr, systemAccounts{etc: "/etc"}, unreadable); err != nil {
		return fmt.Errorf("%w (%v)", ErrIsolation, err)
	}
	ev := filepath.Join(bundleDir, "evaluator")
	info, err := os.Lstat(ev)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("%w (cannot confirm %s is a denied directory: %v)", ErrIsolation, ev, err)
	}
	f, err := os.Open(ev)
	if err == nil {
		_, rerr := f.Readdirnames(1)
		f.Close()
		if rerr == nil || !errors.Is(rerr, fs.ErrPermission) {
			return fmt.Errorf("%w (%s is listable)", ErrIsolation, ev)
		}
	} else if !errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("%w (%s: %v)", ErrIsolation, ev, err)
	}
	if _, err := os.Stat(filepath.Join(ev, "SHA256SUMS")); !errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("%w (%s/SHA256SUMS is reachable: %v)", ErrIsolation, ev, err)
	}

	return nil
}

// CheckEvaluatorCustody verifies the complete trust model before a
// SEALED_EXPORT bundle is served (custody.go): the process runs as the
// evaluator account (never root) holding exactly the evaluator and Brain
// read groups, the evaluator group is held by no other principal, the
// bundle, its parents and both partitions are owned by the trusted account
// with the right group and no access for others, and the session key is
// owned by this process with mode 0400/0600 under a parent nobody else can
// write.
func CheckEvaluatorCustody(bundleDir, keyFile, policy string) error {
	pol, err := LoadPolicy(policy)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCustody, err)
	}
	pr, err := currentProcess()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCustody, err)
	}
	if err := checkEvaluatorCustody(bundleDir, keyFile, pol, pr, systemAccounts{etc: "/etc"}); err != nil {
		return fmt.Errorf("%w: %v", ErrCustody, err)
	}

	return nil
}
