package brainplane

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var approvalsT0 = time.Date(2027, 1, 15, 8, 0, 0, 0, time.UTC)

// writeRequest writes an approval request as connector/approvals.py does
// (json.dumps(indent=1, sort_keys=True) + newline, 0444).
func writeRequest(t *testing.T, root, h string, round int, requested time.Time, ttl int) {
	t.Helper()
	rec := map[string]any{"schema": ApprovalRequestSchema, "decision_hash": h, "round": round, "requested_at": iso(requested),
		"expires_at": iso(requested.Add(time.Duration(ttl) * time.Second)), "ttl_s": ttl, "decision_id": "dec-0001", "episode": "ep1",
		"incident": "inc-1", "action": map[string]any{"type": "terminate_db_connections", "params": map[string]any{}},
		"target": map[string]any{"namespace": "arena-ep1", "dependency": "postgres-001"}, "tier": "HIGH", "evidence_ref": "ev-1",
		"summary": `terminate_db_connections on {"dependency": "postgres-001", "namespace": "arena-ep1"}`}
	b, _ := json.MarshalIndent(rec, "", " ")
	d := filepath.Join(root, h)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, fmt.Sprintf("REQUEST-%04d.json", round)), append(b, '\n'), 0o444); err != nil {
		t.Fatal(err)
	}
}

func hashOf(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// writeDecision writes a decision record as connector/approvals.py decide()
// does for `governance.py approve|deny` (approver_kind local_user, the OS
// user who ran it) or approve_high auto (campaign_configuration with its
// source); returns its sha256.
func writeDecision(t *testing.T, root, h string, round int, verdict, approver, kind, source string, decided, expires time.Time) string {
	t.Helper()
	req, err := os.ReadFile(filepath.Join(root, h, fmt.Sprintf("REQUEST-%04d.json", round)))
	if err != nil {
		t.Fatal(err)
	}
	rec := map[string]any{"schema": ApprovalSchema, "decision_hash": h, "round": round, "verdict": verdict, "approver": approver,
		"approver_kind": kind, "decided_at": iso(decided), "expires_at": iso(expires), "request_sha256": hashOf(string(req)), "reason": nil}
	if source != "" {
		rec["source"] = source
	}
	b, _ := json.MarshalIndent(rec, "", " ")
	b = append(b, '\n')
	if err := os.WriteFile(filepath.Join(root, h, fmt.Sprintf("DECISION-%04d.json", round)), b, 0o444); err != nil {
		t.Fatal(err)
	}

	return hashOf(string(b))
}

func newLive(t *testing.T, clock *time.Time) (*LiveRemediation, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := NewLiveRemediation(LiveRemediationConfig{ApprovalsDir: root, Now: func() time.Time { return *clock }})
	if err != nil {
		t.Fatal(err)
	}

	return l, root
}

func TestApprovalsAreListedBoundToTheDecisionHash(t *testing.T) {
	clock := approvalsT0.Add(10 * time.Second)
	l, root := newLive(t, &clock)
	h, other := hashOf("one"), hashOf("two")
	writeRequest(t, root, h, 1, approvalsT0, 600)
	writeRequest(t, root, other, 1, approvalsT0, 600)
	set, _, err := l.Approvals()
	if err != nil || len(set.Pending) != 2 || set.Pending[0].Action.Type != "terminate_db_connections" ||
		set.Pending[0].Target != "arena-ep1/dependency/postgres-001" || set.NoRequestsYet {
		t.Fatalf("pending: %+v %v", set, err)
	}
	sha := writeDecision(t, root, h, 1, "APPROVED", osUser(), "local_user", "", clock, approvalsT0.Add(600*time.Second))
	set, _, _ = l.Approvals()
	if len(set.Pending) != 1 || set.Pending[0].DecisionHash != other || len(set.Decided) != 1 || set.Decided[0].SHA256 != sha ||
		set.Decided[0].ApproverKind != "local_user" || set.Decided[0].Source != "" {
		t.Fatalf("listing after the decision: %+v", set)
	}
	clock = approvalsT0.Add(601 * time.Second)
	if set, _, _ = l.Approvals(); len(set.Pending) != 0 {
		t.Fatalf("an expired request is not pending: %+v", set.Pending)
	}
}

// Without approve/deny enabled for the session (EnableDecisions), Mission
// Control only reads approvals: a decision POST is refused and nothing is
// written. A decision is made by `./odys approve|deny <hash>` (governance.py),
// as the OS user who runs it.
func TestWithoutDecisionsMissionControlNeverWritesAnApproval(t *testing.T) {
	clock := approvalsT0.Add(10 * time.Second)
	s := &Store{}
	mux := http.NewServeMux()
	s.Register(mux)
	l, root := newLive(t, &clock)
	s.SetLiveRemediation(l)
	h := hashOf("one")
	writeRequest(t, root, h, 1, approvalsT0, 600)
	for _, v := range []string{"approve", "deny"} {
		r := httptest.NewRequest("POST", "/api/v1/brain/odys/approvals/"+h+"/"+v, strings.NewReader(`{}`))
		r.Host = "127.0.0.1:8740"
		r.Header.Set("Origin", "http://127.0.0.1:8740")
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		if rec.Code == http.StatusOK {
			t.Fatalf("POST %s answered 200: %s", v, rec.Body)
		}
	}
	if _, err := os.Stat(filepath.Join(root, h, "DECISION-0001.json")); !os.IsNotExist(err) {
		t.Fatal("Mission Control wrote a decision")
	}
	if set, _, _ := l.Approvals(); len(set.Pending) != 1 {
		t.Fatalf("the request is still pending: %+v", set)
	}
}

// Only a decision of the OS user this server runs as (local_user, from
// `./odys approve`) or of the campaign configuration with one of its three
// sources is listed as decided; a foreign approver, an unknown kind, or an
// auto-approval without its source is not.
func TestOnlyALocalUserOrACampaignConfigurationWithItsSourceDecides(t *testing.T) {
	clock := approvalsT0.Add(100 * time.Second)
	closes := approvalsT0.Add(600 * time.Second)
	for _, c := range []struct {
		name, approver, kind, source string
		listed                       bool
	}{
		{"the OS user", osUser(), "local_user", "", true},
		{"another user", osUser() + "-not", "local_user", "", false},
		{"a Mission Control session", osUser(), "mission_control_session", "", false},
		{"an unknown kind", osUser(), "human", "", false},
		{"auto from the flag", "campaign configuration", "campaign_configuration", "--approve-high flag", true},
		{"auto from the env (no longer a source)", "campaign configuration", "campaign_configuration", "ODYS_APPROVE_HIGH env", false},
		{"auto from the policy (never a source)", "campaign configuration", "campaign_configuration", "policy file", false},
		{"auto without its source", "campaign configuration", "campaign_configuration", "", false},
		{"auto from elsewhere", "campaign configuration", "campaign_configuration", "a web page", false},
		{"auto under another name", osUser(), "campaign_configuration", "--approve-high flag", false},
		{"a user with a source", osUser(), "local_user", "--approve-high flag", false},
	} {
		l, root := newLive(t, &clock)
		h := hashOf(c.name)
		writeRequest(t, root, h, 1, approvalsT0, 600)
		writeDecision(t, root, h, 1, "APPROVED", c.approver, c.kind, c.source, approvalsT0.Add(10*time.Second), closes)
		set, _, err := l.Approvals()
		if err != nil || (len(set.Decided) == 1) != c.listed {
			t.Fatalf("%s: listed %v, want %v (%v)", c.name, len(set.Decided) == 1, c.listed, err)
		}
		if c.listed && set.Decided[0].Source != c.source {
			t.Fatalf("%s: the source is carried: %+v", c.name, set.Decided[0])
		}
	}
}

// The approvals root and every record in it belong to the user this server
// runs as and nobody else can write them; otherwise the root is
// UNAVAILABLE, never an empty list. A root that does not exist yet is a
// fresh host: no requests yet.
func TestTheApprovalsRootIsPrivateOrUnavailable(t *testing.T) {
	clock := approvalsT0.Add(10 * time.Second)
	fresh := filepath.Join(t.TempDir(), "approvals")
	l, err := NewLiveRemediation(LiveRemediationConfig{ApprovalsDir: fresh, Now: func() time.Time { return clock }})
	if err != nil {
		t.Fatalf("a missing approvals root must not stop the server: %v", err)
	}
	set, _, err := l.Approvals()
	if err != nil || !set.NoRequestsYet || len(set.Pending) != 0 {
		t.Fatalf("a missing root is no requests yet: %+v %v", set, err)
	}
	if _, err := os.Stat(fresh); !os.IsNotExist(err) {
		t.Fatal("the server created the approvals root")
	}
	if _, err := NewLiveRemediation(LiveRemediationConfig{ApprovalsDir: "relative/approvals"}); err == nil {
		t.Fatal("a relative approvals root is refused")
	}
	for name, spoil := range map[string]func(root, h string){
		"a group-writable root":    func(root, _ string) { _ = os.Chmod(root, 0o770) },
		"a world-writable root":    func(root, _ string) { _ = os.Chmod(root, 0o707) },
		"a group-writable request": func(root, h string) { _ = os.Chmod(filepath.Join(root, h, "REQUEST-0001.json"), 0o464) },
		"a world-writable hash":    func(root, h string) { _ = os.Chmod(filepath.Join(root, h), 0o707) },
		"a root that is a symlink": func(root, _ string) {
			_ = os.Rename(root, root+".real")
			_ = os.Symlink(root+".real", root)
		},
		"another user's request": func(root, h string) {
			if os.Getuid() != 0 {
				_ = os.Chmod(filepath.Join(root, h, "REQUEST-0001.json"), 0o666) // not owned can only be made as root: write instead
				return
			}
			_ = os.Lchown(filepath.Join(root, h, "REQUEST-0001.json"), 4242, 4242)
		},
		"another user's root": func(root, _ string) {
			if os.Getuid() != 0 {
				_ = os.Chmod(root, 0o777)
				return
			}
			_ = os.Lchown(root, 4242, 4242)
		},
	} {
		l, root := newLive(t, &clock)
		h := hashOf(name)
		writeRequest(t, root, h, 1, approvalsT0, 600)
		spoil(root, h)
		if _, _, err := l.Approvals(); err != ErrApprovalsUnreadable {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := l.Live(""); err != ErrApprovalsUnreadable {
			t.Fatalf("%s (live): %v", name, err)
		}
	}
}

func TestATamperedOrForeignDecisionIsNotListedAsDecided(t *testing.T) {
	clock := approvalsT0.Add(10 * time.Second)
	l, root := newLive(t, &clock)
	h := hashOf("one")
	writeRequest(t, root, h, 1, approvalsT0, 600)
	b, _ := json.Marshal(map[string]any{"schema": ApprovalSchema, "decision_hash": h, "round": 1, "verdict": "APPROVED", "approver": "x",
		"approver_kind": "local_user", "decided_at": iso(clock), "expires_at": iso(clock.Add(time.Hour)), "request_sha256": strings.Repeat("0", 64)})
	_ = os.WriteFile(filepath.Join(root, h, "DECISION-0001.json"), b, 0o444)
	set, _, _ := l.Approvals()
	if len(set.Decided) != 0 || len(set.Pending) != 0 {
		t.Fatalf("a decision that does not bind its request is neither listed decided nor pending: %+v", set)
	}
}

func envOf(t *testing.T, b []byte) (string, map[string]any) {
	t.Helper()
	var e struct {
		State string         `json:"state"`
		Data  map[string]any `json:"data"`
		Error string         `json:"error"`
	}
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	if e.Error != "" {
		return "error:" + e.Error, nil
	}

	return e.State, e.Data
}

func TestTheConnectorJournalIsVerifiedAsTheEngineWritesIt(t *testing.T) {
	src := filepath.Join("testdata", "connector-journal", "AUDIT.jsonl")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "AUDIT.jsonl"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLiveRemediation(LiveRemediationConfig{ConnectorState: dir})
	if err != nil {
		t.Fatal(err)
	}
	set, err := l.Live("")
	if err != nil {
		t.Fatalf("the Engine's own journal (unicode, floats, control characters) must verify: %v", err)
	}
	if set.Journal.Entries != 5 || set.Journal.Head != "e752d9de5db3b0bae44fcde58cd4000ff30570aac8f33c99130243ec17311dd2" || set.Mode != "AUTO_RECOVER" {
		t.Fatalf("journal: %+v", set)
	}
	if len(set.Decisions) != 2 || set.Decisions[0].DecisionID != "dec-0002" || set.Decisions[0].Tier != "HIGH" ||
		set.Decisions[0].Reasons[0] != "APPROVAL" || set.Decisions[1].Action != "restart" || !set.Decisions[1].Executed ||
		!set.Decisions[1].ExecutionOK || set.Decisions[1].Target != "arena-ep1/deployment/checkout" {
		t.Fatalf("decisions: %+v", set.Decisions)
	}
	if one, _ := l.Live("ep1"); len(one.Decisions) != 1 || one.Decisions[0].Episode != "ep1" {
		t.Fatalf("episode filter: %+v", one.Decisions)
	}
	for name, mutate := range map[string]func([]byte) []byte{
		"a changed value": func(b []byte) []byte { return bytes.Replace(b, []byte(`"COMPLETED"`), []byte(`"COMPLETEd"`), 1) },
		"a dropped entry": func(b []byte) []byte { i := bytes.IndexByte(b, '\n'); return b[i+1:] },
		"a reordered entry": func(b []byte) []byte {
			ls := bytes.SplitAfter(b, []byte("\n"))
			ls[1], ls[2] = ls[2], ls[1]
			return bytes.Join(ls, nil)
		},
		"not JSON": func(b []byte) []byte { return append(append([]byte{}, b...), []byte("{\n")...) },
	} {
		if err := os.WriteFile(filepath.Join(dir, "AUDIT.jsonl"), mutate(append([]byte{}, raw...)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Live(""); err != ErrJournal {
			t.Errorf("%s: %v", name, err)
		}
	}
	s := &Store{}
	mux := http.NewServeMux()
	s.Register(mux)
	s.SetLiveRemediation(l)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/brain/odys/live-episode", nil))
	if !strings.Contains(rec.Body.String(), `"state":"UNAVAILABLE"`) || !strings.Contains(rec.Body.String(), "LIVE_JOURNAL_DOES_NOT_VERIFY") {
		t.Fatalf("a journal that does not verify serves no value: %s", rec.Body.String())
	}
	_ = os.WriteFile(filepath.Join(dir, "AUDIT.jsonl"), raw, 0o600)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/brain/odys/live-episode?episode=ep1", nil))
	if st, data := envOf(t, rec.Body.Bytes()); st != "LIVE" || data["episode"] != "ep1" {
		t.Fatalf("live episode: %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/brain/odys/live-episode?episode=a/b", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a bad episode filter: %d", rec.Code)
	}
}

// A decision `./odys approve` (governance.py, connector/approvals.py)
// writes is the one this server lists as decided, with the same sha256.
// Runs the repository's Python when it is there.
func TestADecisionTheConnectorWroteIsListedHere(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	_, file, _, _ := runtime.Caller(0)
	repo := filepath.Join(filepath.Dir(file), "..", "..", "..", "..")
	if _, err := os.Stat(filepath.Join(repo, "ops", "factory", "v2", "connector", "approvals.py")); err != nil {
		t.Skip("the connector is not in this checkout")
	}
	clock := time.Now().UTC().Truncate(time.Second)
	l, root := newLive(t, &clock)
	h := hashOf("interop")
	script := `import sys, time
sys.path.insert(0, sys.argv[1])
from v2.connector import approvals as ap
a, h, now = ap.Approvals(sys.argv[2]), sys.argv[3], time.time()
a.request(h, {'decision_id': 'dec-0001', 'episode': 'ep1', 'incident': 'inc-1', 'action': {'type': 'rollback', 'params': {}},
              'target': {'namespace': 'arena-ep1', 'workload': {'kind': 'deployment', 'name': 'checkout'}}, 'tier': 'HIGH',
              'evidence_ref': None, 'summary': 'rollback'}, 600, now - 5)
a.approve(h, now, reason='interop')
p, ev = a.check(h, now)
print(ev['sha256'] if not p else 'REFUSED %s' % p)`
	out, err := exec.Command(py, "-I", "-B", "-c", script, filepath.Join(repo, "ops", "factory"), root, h).CombinedOutput()
	sha := strings.TrimSpace(string(out))
	if err != nil || len(sha) != 64 {
		t.Fatalf("the connector did not record the decision: %v %s", err, out)
	}
	clock = time.Now().UTC().Add(time.Second) // after the decision
	set, _, err := l.Approvals()
	if err != nil || len(set.Decided) != 1 || set.Decided[0].SHA256 != sha || set.Decided[0].ApproverKind != "local_user" ||
		set.Decided[0].Approver != osUser() || set.Decided[0].Reason != "interop" {
		t.Fatalf("the connector's decision is listed as decided: %+v %v", set, err)
	}
}

func TestAForgedDecisionOutsideItsWindowOrPastItsCapIsNotListedAsDecided(t *testing.T) {
	clock := approvalsT0.Add(100 * time.Second)
	forge := func(decided, expires time.Time) (*LiveRemediation, error, int) {
		l, root := newLive(t, &clock)
		h := hashOf("forged")
		writeRequest(t, root, h, 1, approvalsT0, 600) // window [T0, T0+600)
		req, _ := os.ReadFile(filepath.Join(root, h, "REQUEST-0001.json"))
		b, _ := json.Marshal(map[string]any{"schema": ApprovalSchema, "decision_hash": h, "round": 1, "verdict": "APPROVED", "approver": osUser(),
			"approver_kind": "local_user", "decided_at": iso(decided), "expires_at": iso(expires), "request_sha256": hashOf(string(req))})
		if err := os.WriteFile(filepath.Join(root, h, "DECISION-0001.json"), b, 0o444); err != nil {
			t.Fatal(err)
		}
		set, _, err := l.Approvals()
		return l, err, len(set.Decided)
	}
	for _, c := range []struct {
		name             string
		decided, expires time.Time
	}{
		{"decided in the future", clock.Add(10 * time.Second), clock.Add(20 * time.Second)},
		{"decided before the request", approvalsT0.Add(-time.Second), approvalsT0.Add(time.Minute)},
		{"decided once the request closed", approvalsT0.Add(600 * time.Second), approvalsT0.Add(601 * time.Second)},
		{"expiring after the request", approvalsT0.Add(10 * time.Second), approvalsT0.Add(601 * time.Second)},
	} {
		if _, err, n := forge(c.decided, c.expires); err != nil || n != 0 {
			t.Fatalf("%s: listed as decided (%v, %d)", c.name, err, n)
		}
	}
	if _, err, n := forge(approvalsT0.Add(10*time.Second), approvalsT0.Add(600*time.Second)); err != nil || n != 1 {
		t.Fatalf("a decision inside its window and cap is listed: %v %d", err, n)
	}
}

func TestAnUnreadableApprovalsDirectoryIsUnavailableNotAnEmptyList(t *testing.T) {
	clock := approvalsT0.Add(10 * time.Second)
	l, root := newLive(t, &clock)
	writeRequest(t, root, hashOf("one"), 1, approvalsT0, 600)
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root, []byte("not a directory"), 0o600); err != nil { // ReadDir fails even for root
		t.Fatal(err)
	}
	if _, _, err := l.Approvals(); err != ErrApprovalsUnreadable {
		t.Fatalf("Approvals: %v", err)
	}
	if _, err := l.Live("ep1"); err != ErrApprovalsUnreadable {
		t.Fatalf("Live: %v", err)
	}
	s := &Store{}
	mux := http.NewServeMux()
	s.Register(mux)
	s.SetLiveRemediation(l)
	r := httptest.NewRequest("GET", "/api/v1/brain/odys/approvals", nil)
	r.Host = "127.0.0.1:8740"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	if st, _ := envOf(t, rec.Body.Bytes()); st != "UNAVAILABLE" || !strings.Contains(rec.Body.String(), "APPROVALS_UNREADABLE") {
		t.Fatalf("an unreadable approvals directory is UNAVAILABLE APPROVALS_UNREADABLE, never LIVE with an empty list: %s", rec.Body)
	}
}
