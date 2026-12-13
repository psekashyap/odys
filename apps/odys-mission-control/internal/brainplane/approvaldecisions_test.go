package brainplane

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testOrigin = "http://127.0.0.1:8740"

// fakeWriter records each call and, unless refuse is set, writes the
// decision record as approvals.py decide() does for `./odys approve|deny`.
type fakeWriter struct {
	t      *testing.T
	root   string
	clock  *time.Time
	refuse bool
	calls  []string
}

func (f *fakeWriter) Write(_ context.Context, verdict, hash, reason string) error {
	f.calls = append(f.calls, verdict+" "+hash+" "+reason)
	if f.refuse {
		return ErrApprovalRefused
	}
	v := map[string]string{"approve": "APPROVED", "deny": "DENIED"}[verdict]
	writeDecision(f.t, f.root, hash, 1, v, osUser(), ApproverKindLocalUser, "", *f.clock, approvalsT0.Add(600*time.Second))

	return nil
}

type decisionRig struct {
	mux    *http.ServeMux
	live   *LiveRemediation
	root   string
	writer *fakeWriter
	token  string
	hash   string
	clock  *time.Time
}

func newDecisionRig(t *testing.T, enable bool) *decisionRig {
	t.Helper()
	clock := approvalsT0.Add(10 * time.Second)
	s := &Store{}
	mux := http.NewServeMux()
	s.Register(mux)
	l, root := newLive(t, &clock)
	s.SetLiveRemediation(l)
	h := hashOf("decide")
	writeRequest(t, root, h, 1, approvalsT0, 600)
	r := &decisionRig{mux: mux, live: l, root: root, writer: &fakeWriter{t: t, root: root, clock: &clock}, hash: h, clock: &clock}
	if enable {
		tok, err := NewApprovalToken()
		if err != nil {
			t.Fatal(err)
		}
		if err := l.EnableDecisions(tok, testOrigin, r.writer); err != nil {
			t.Fatal(err)
		}
		r.token = tok
	}

	return r
}

type decisionReq struct {
	verdict, token, origin, local, remote, ctype, body string
	noLocal                                            bool
}

// post sends a decision POST; unset fields get what the page sends from a
// loopback browser.
func (rig *decisionRig) post(t *testing.T, q decisionReq) (int, string) {
	t.Helper()
	def := func(v, d string) string {
		if v == "" {
			return d
		}
		if v == "-" {
			return ""
		}
		return v
	}
	r := httptest.NewRequest("POST", "/api/v1/brain/odys/approvals/"+rig.hash+"/"+def(q.verdict, "approve"), strings.NewReader(def(q.body, `{"reason":"checked"}`)))
	r.Host = "127.0.0.1:8740"
	r.RemoteAddr = def(q.remote, "127.0.0.1:50000")
	if o := def(q.origin, testOrigin); o != "" {
		r.Header.Set("Origin", o)
	}
	if tok := def(q.token, rig.token); tok != "" {
		r.Header.Set(ApprovalTokenHeader, tok)
	}
	r.Header.Set("Content-Type", def(q.ctype, "application/json"))
	if !q.noLocal {
		host, port, _ := net.SplitHostPort(def(q.local, "127.0.0.1:8740"))
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP(host), Port: atoi(port)}))
	}
	rec := httptest.NewRecorder()
	rig.mux.ServeHTTP(rec, r)

	return rec.Code, rec.Body.String()
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

func (rig *decisionRig) noDecision(t *testing.T) {
	t.Helper()
	if len(rig.writer.calls) != 0 {
		t.Fatalf("the writer ran: %v", rig.writer.calls)
	}
	if _, err := os.Stat(filepath.Join(rig.root, rig.hash, "DECISION-0001.json")); !os.IsNotExist(err) {
		t.Fatal("a decision was written")
	}
}

func errCode(t *testing.T, body string) string {
	t.Helper()
	var e struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &e); err != nil {
		t.Fatalf("not an error body: %s", body)
	}
	return e.Error
}

func TestTheApprovalTokenIsRandomAnd256Bits(t *testing.T) {
	a, err := NewApprovalToken()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewApprovalToken()
	if !approvalTokenPattern.MatchString(a) || a == b {
		t.Fatalf("tokens %q %q", a, b)
	}
}

func TestWithoutASessionTokenApprovalsStayReadOnly(t *testing.T) {
	rig := newDecisionRig(t, false)
	if code, body := rig.post(t, decisionReq{token: strings.Repeat("a", 64)}); code != http.StatusForbidden || errCode(t, body) != "approvals_read_only" {
		t.Fatalf("read-only server: %d %s", code, body)
	}
	rig.noDecision(t)
}

func TestADecisionWithoutTheSessionTokenIsRefused(t *testing.T) {
	rig := newDecisionRig(t, true)
	wrong := []byte(rig.token)
	wrong[0] ^= 1
	for _, tok := range []string{"-", string(wrong), rig.token[:63], rig.token + "0", strings.ToUpper(rig.token)} {
		if code, body := rig.post(t, decisionReq{token: tok}); code != http.StatusForbidden || errCode(t, body) != "forbidden_token" {
			t.Fatalf("token %q: %d %s", tok, code, body)
		}
	}
	rig.noDecision(t)
}

func TestADecisionFromAnotherOriginIsRefused(t *testing.T) {
	rig := newDecisionRig(t, true)
	for _, o := range []string{"-", "null", "http://localhost:8740", "http://127.0.0.1:8741", "https://127.0.0.1:8740", "http://evil.example", testOrigin + "/"} {
		if code, body := rig.post(t, decisionReq{origin: o}); code != http.StatusForbidden || errCode(t, body) != "forbidden_origin" {
			t.Fatalf("origin %q: %d %s", o, code, body)
		}
	}
	rig.noDecision(t)
}

func TestADecisionOffALoopbackConnectionIsRefused(t *testing.T) {
	rig := newDecisionRig(t, true)
	for _, q := range []decisionReq{{local: "10.0.0.5:8740"}, {remote: "192.168.1.9:40000"}, {noLocal: true}} {
		if code, body := rig.post(t, q); code != http.StatusForbidden || errCode(t, body) != "forbidden_listener" {
			t.Fatalf("%+v: %d %s", q, code, body)
		}
	}
	rig.noDecision(t)
}

func TestDecisionsAreEnabledOnlyForALoopbackOriginAndAToken(t *testing.T) {
	clock := approvalsT0
	l, _ := newLive(t, &clock)
	tok, _ := NewApprovalToken()
	w := &fakeWriter{}
	for _, c := range []struct{ tok, origin string }{{tok, "http://10.0.0.5:8740"}, {tok, "https://127.0.0.1:8740"}, {tok, "http://localhost:8740"},
		{"short", testOrigin}, {strings.Repeat("g", 64), testOrigin}} {
		if err := l.EnableDecisions(c.tok, c.origin, w); err == nil {
			t.Fatalf("enabled with %+v", c)
		}
	}
	if err := l.EnableDecisions(tok, testOrigin, nil); err == nil {
		t.Fatal("enabled without a writer")
	}
	if l.decisions != nil {
		t.Fatal("decisions enabled by a refused call")
	}
	journalOnly, err := NewLiveRemediation(LiveRemediationConfig{ConnectorState: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := journalOnly.EnableDecisions(tok, testOrigin, w); err == nil {
		t.Fatal("enabled without an approvals root")
	}
}

func TestADecisionWithTheTokenIsWrittenByTheApprovalsWriter(t *testing.T) {
	for _, v := range []string{"approve", "deny"} {
		rig := newDecisionRig(t, true)
		code, body := rig.post(t, decisionReq{verdict: v, body: `{"reason":"  checked on the page  "}`})
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", v, code, body)
		}
		if len(rig.writer.calls) != 1 || rig.writer.calls[0] != v+" "+rig.hash+" checked on the page" {
			t.Fatalf("writer calls %v", rig.writer.calls)
		}
		var e struct {
			State string           `json:"state"`
			Data  ApprovalDecision `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &e); err != nil || e.State != "LIVE" || e.Data.DecisionHash != rig.hash ||
			e.Data.Verdict != map[string]string{"approve": "APPROVED", "deny": "DENIED"}[v] || e.Data.ApproverKind != ApproverKindLocalUser {
			t.Fatalf("%s answer %s %v", v, body, err)
		}
		*rig.clock = rig.clock.Add(time.Second)
		if code, body := rig.post(t, decisionReq{verdict: v}); code != http.StatusNotFound || errCode(t, body) != "not_pending" {
			t.Fatalf("a second decision: %d %s", code, body)
		}
		if len(rig.writer.calls) != 1 {
			t.Fatalf("the writer ran again: %v", rig.writer.calls)
		}
	}
}

func TestADecisionTheWriterRefusesOrCannotParseIsNotRecorded(t *testing.T) {
	rig := newDecisionRig(t, true)
	rig.writer.refuse = true
	if code, body := rig.post(t, decisionReq{}); code != http.StatusConflict || errCode(t, body) != "refused" {
		t.Fatalf("refused by the writer: %d %s", code, body)
	}
	rig.writer.refuse, rig.writer.calls = false, nil
	for _, c := range []struct {
		q    decisionReq
		code int
		err  string
	}{
		{decisionReq{body: `{"reason":"-rm"}`}, 400, "bad_request"},
		{decisionReq{body: `{"reason":"a\u0007b"}`}, 400, "bad_request"},
		{decisionReq{body: `{"reason":"` + strings.Repeat("x", 501) + `"}`}, 400, "bad_request"},
		{decisionReq{body: `{"why":"x"}`}, 400, "bad_request"},
		{decisionReq{ctype: "text/plain"}, 415, "unsupported_media_type"},
	} {
		if code, body := rig.post(t, c.q); code != c.code || errCode(t, body) != c.err {
			t.Fatalf("%+v: %d %s", c.q, code, body)
		}
	}
	rig.noDecision(t)
}

func TestTheListingSaysWhetherDecisionsAreEnabled(t *testing.T) {
	for _, enable := range []bool{false, true} {
		rig := newDecisionRig(t, enable)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/brain/odys/approvals", nil))
		var e struct {
			Data ApprovalSet `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Data.DecisionsEnabled != enable || len(e.Data.Pending) != 1 {
			t.Fatalf("enabled=%v: %s", enable, rec.Body)
		}
		if strings.Contains(rec.Body.String(), rig.token) && enable {
			t.Fatal("the listing carries the token")
		}
	}
}

func TestValidApprovalReason(t *testing.T) {
	for s, ok := range map[string]bool{"": true, "checked": true, "vérifié": true, "-x": false, "a\nb": false, strings.Repeat("é", 500): true, strings.Repeat("é", 501): false, "\xff": false} {
		if ValidApprovalReason(s) != ok {
			t.Errorf("%q: want %v", s, ok)
		}
	}
}
