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

func newLive(t *testing.T, writable bool, clock *time.Time) (*LiveRemediation, string) {
	t.Helper()
	root := t.TempDir()
	l, err := NewLiveRemediation(LiveRemediationConfig{ApprovalsDir: root, Writable: writable, Now: func() time.Time { return *clock }})
	if err != nil {
		t.Fatal(err)
	}

	return l, root
}

func TestApprovalIsBoundToTheDecisionHashAndExpiresAtTheActionTTL(t *testing.T) {
	clock := approvalsT0.Add(10 * time.Second)
	l, root := newLive(t, true, &clock)
	h, other := hashOf("one"), hashOf("two")
	writeRequest(t, root, h, 1, approvalsT0, 600)
	writeRequest(t, root, other, 1, approvalsT0, 600)
	set, _, _ := l.Approvals()
	if len(set.Pending) != 2 || set.Pending[0].Action.Type != "terminate_db_connections" || set.Pending[0].Target != "arena-ep1/dependency/postgres-001" {
		t.Fatalf("pending: %+v", set.Pending)
	}
	d, err := l.Decide(h, "APPROVED", "checked the pool")
	if err != nil {
		t.Fatal(err)
	}
	if d.ApproverKind != ApproverKindSession || d.Approver == "" || d.Approver == "campaign configuration" {
		t.Fatalf("approver: %+v", d)
	}
	if d.DecidedAt != "2027-01-15T08:00:10Z" || d.ExpiresAt != "2027-01-15T08:10:00Z" {
		t.Fatalf("an approval expires at min(decided_at + ttl_s, the request expiry): %+v", d)
	}
	p := filepath.Join(root, h, "DECISION-0001.json")
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o444 {
		t.Fatalf("the decision is written once, 0444: %v %v", err, st)
	}
	raw, _ := os.ReadFile(p)
	var rec map[string]any
	_ = json.Unmarshal(raw, &rec)
	req, _ := os.ReadFile(filepath.Join(root, h, "REQUEST-0001.json"))
	if rec["request_sha256"] != hashOf(string(req)) || rec["decision_hash"] != h || rec["round"] != float64(1) || rec["schema"] != ApprovalSchema ||
		rec["reason"] != "checked the pool" {
		t.Fatalf("the record binds the request it answers: %s", raw)
	}
	// the other hash is untouched: one approval never authorizes another
	if _, err := os.Stat(filepath.Join(root, other, "DECISION-0001.json")); !os.IsNotExist(err) {
		t.Fatal("approving one hash decided another")
	}
	if _, err := l.Decide(h, "DENIED", ""); err != ErrApprovalDecided {
		t.Fatalf("a decided round is final: %v", err)
	}
	set, _, _ = l.Approvals()
	if len(set.Pending) != 1 || set.Pending[0].DecisionHash != other || len(set.Decided) != 1 || set.Decided[0].SHA256 != hashOf(string(raw)) {
		t.Fatalf("listing after the decision: %+v", set)
	}
	// an expired request cannot be approved
	clock = approvalsT0.Add(601 * time.Second)
	if _, err := l.Decide(other, "APPROVED", ""); err != ErrApprovalExpired {
		t.Fatalf("expired: %v", err)
	}
	if set, _, _ = l.Approvals(); len(set.Pending) != 0 {
		t.Fatalf("an expired request is not pending: %+v", set.Pending)
	}
	if _, err := l.Decide(hashOf("absent"), "APPROVED", ""); err != ErrApprovalNotPending {
		t.Fatalf("absent: %v", err)
	}
	for _, bad := range [][3]string{{"zz", "APPROVED", ""}, {other, "MAYBE", ""}, {other, "APPROVED", "a\x00b"}, {other, "APPROVED", strings.Repeat("x", 501)}} {
		if _, err := l.Decide(bad[0], bad[1], bad[2]); err != ErrApprovalInvalid {
			t.Fatalf("%q: %v", bad, err)
		}
	}
}

func TestATamperedOrForeignDecisionIsNotListedAsDecided(t *testing.T) {
	clock := approvalsT0.Add(10 * time.Second)
	l, root := newLive(t, true, &clock)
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

func TestAReadOnlyServerNeverDecides(t *testing.T) {
	clock := approvalsT0.Add(10 * time.Second)
	l, root := newLive(t, false, &clock)
	h := hashOf("one")
	writeRequest(t, root, h, 1, approvalsT0, 600)
	if _, err := l.Decide(h, "APPROVED", ""); err != ErrApprovalInvalid {
		t.Fatalf("read-only: %v", err)
	}
	if set, _, _ := l.Approvals(); set.Writable || len(set.Pending) != 1 {
		t.Fatalf("read-only listing: %+v", set)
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

func TestApprovalRoutesAreLiveAndSameOriginOnly(t *testing.T) {
	clock := approvalsT0.Add(10 * time.Second)
	s := &Store{}
	mux := http.NewServeMux()
	s.Register(mux)
	do := func(method, path, origin, ctype, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Host = "127.0.0.1:8740"
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if ctype != "" {
			r.Header.Set("Content-Type", ctype)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}
	if st, _ := envOf(t, do("GET", "/api/v1/brain/odys/approvals", "", "", "").Body.Bytes()); st != "UNAVAILABLE" {
		t.Fatalf("unconfigured: %s", st)
	}
	l, root := newLive(t, true, &clock)
	s.SetLiveRemediation(l)
	h := hashOf("one")
	writeRequest(t, root, h, 1, approvalsT0, 600)
	st, data := envOf(t, do("GET", "/api/v1/brain/odys/approvals", "", "", "").Body.Bytes())
	if st != "LIVE" || len(data["pending"].([]any)) != 1 || data["writable"] != true {
		t.Fatalf("listing: %s %v", st, data)
	}
	path := "/api/v1/brain/odys/approvals/" + h + "/approve"
	for _, c := range []struct{ name, origin, ctype, body, want string }{
		{"no origin", "", "application/json", `{}`, "error:forbidden_origin"},
		{"another origin", "http://evil.example", "application/json", `{}`, "error:forbidden_origin"},
		{"another port", "http://127.0.0.1:9999", "application/json", `{}`, "error:forbidden_origin"},
		{"a form post", "http://127.0.0.1:8740", "application/x-www-form-urlencoded", `reason=x`, "error:unsupported_media_type"},
		{"an unknown field", "http://127.0.0.1:8740", "application/json", `{"approver":"campaign configuration"}`, "error:bad_request"},
		{"same origin, JSON", "http://127.0.0.1:8740", "application/json", `{"reason":"ok"}`, "LIVE"},
		{"twice", "http://127.0.0.1:8740", "application/json", `{}`, "error:already_decided"},
	} {
		st, data := envOf(t, do("POST", path, c.origin, c.ctype, c.body).Body.Bytes())
		if st != c.want {
			t.Fatalf("%s: %s", c.name, st)
		}
		if st == "LIVE" && (data["approver_kind"] != ApproverKindSession || data["verdict"] != "APPROVED") {
			t.Fatalf("%s: %v", c.name, data)
		}
	}
	if !IsApprovalPath(path) || IsApprovalPath("/api/v1/brain/odys/approvals/"+h+"/execute") || IsApprovalPath("/api/v1/brain/odys/approvals") {
		t.Fatal("IsApprovalPath admits exactly the approve and deny routes")
	}
	ro, _ := newLive(t, false, &clock)
	s.SetLiveRemediation(ro)
	if st, _ := envOf(t, do("POST", path, "http://127.0.0.1:8740", "application/json", `{}`).Body.Bytes()); st != "error:approvals_read_only" {
		t.Fatalf("read-only server: %s", st)
	}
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

// The decision Mission Control writes is one the connector accepts: its
// own approvals.py check() binds it to the hash and its request. Runs the
// repository's Python when it is there.
func TestTheConnectorAcceptsADecisionMadeHere(t *testing.T) {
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
	l, root := newLive(t, true, &clock)
	h := hashOf("interop")
	writeRequest(t, root, h, 1, clock.Add(-10*time.Second), 600)
	if _, err := l.Decide(h, "APPROVED", "interop"); err != nil {
		t.Fatal(err)
	}
	script := `import sys, time
sys.path.insert(0, sys.argv[1])
from v2.connector import approvals as ap
p, ev = ap.Approvals(sys.argv[2]).check(sys.argv[3], time.time())
print('OK' if not p and ev['approver_kind'] == 'mission_control_session' else 'REFUSED %s' % p)`
	out, err := exec.Command(py, "-I", "-B", "-c", script, filepath.Join(repo, "ops", "factory"), root, h).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "OK" {
		t.Fatalf("the connector refused the decision: %v %s", err, out)
	}
}

func TestAnApprovalNeverOutlivesItsRequestAndIsDecidedInsideItsWindow(t *testing.T) {
	clock := approvalsT0.Add(250 * time.Second)
	l, root := newLive(t, true, &clock)
	h, early := hashOf("one"), hashOf("early")
	writeRequest(t, root, h, 1, approvalsT0, 300) // the request closes at T0+300
	d, err := l.Decide(h, "APPROVED", "")
	if err != nil {
		t.Fatal(err)
	}
	if d.ExpiresAt != iso(approvalsT0.Add(300*time.Second)) {
		t.Fatalf("decided at T0+250 the approval expires with its request at T0+300, not at T0+550: %+v", d)
	}
	writeRequest(t, root, early, 1, approvalsT0.Add(time.Hour), 300) // requested after now
	if _, err := l.Decide(early, "APPROVED", ""); err != ErrApprovalInvalid {
		t.Fatalf("a decision before its request: %v", err)
	}
}

func TestAForgedDecisionOutsideItsWindowOrPastItsCapIsNotListedAsDecided(t *testing.T) {
	clock := approvalsT0.Add(100 * time.Second)
	forge := func(decided, expires time.Time) (*LiveRemediation, error, int) {
		l, root := newLive(t, true, &clock)
		h := hashOf("forged")
		writeRequest(t, root, h, 1, approvalsT0, 600) // window [T0, T0+600)
		req, _ := os.ReadFile(filepath.Join(root, h, "REQUEST-0001.json"))
		b, _ := json.Marshal(map[string]any{"schema": ApprovalSchema, "decision_hash": h, "round": 1, "verdict": "APPROVED", "approver": "x",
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
	l, root := newLive(t, true, &clock)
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
