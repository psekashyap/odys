package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

func post(path, origin, ctype, cookie, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: "odys_session", Value: cookie})
	}

	return r
}

func TestAuthPostsRequireSameOrigin(t *testing.T) {
	f := setup(t, catalogue)
	body := `{"token":"` + f.token + `"}`
	cases := []struct {
		name         string
		req          *http.Request
		code         int
		wantErrorKey string
	}{
		{"no Origin", post("/api/v1/auth/session", "", "application/json", "", body), 403, "forbidden_origin"},
		{"cross-site Origin", post("/api/v1/auth/session", "http://evil.test", "application/json", "", body), 403, "forbidden_origin"},
		{"opaque Origin", post("/api/v1/auth/session", "null", "application/json", "", body), 403, "forbidden_origin"},
		{"form content type", post("/api/v1/auth/session", "http://example.com", "application/x-www-form-urlencoded", "", body), 415, "unsupported_media_type"},
		{"text content type", post("/api/v1/auth/session", "http://example.com", "text/plain", "", body), 415, "unsupported_media_type"},
		{"oversized body", post("/api/v1/auth/session", "http://example.com", "application/json", "", `{"token":"`+strings.Repeat("a", 8<<10)+`"}`), 400, "bad_request"},
		{"cross-site logout", post("/api/v1/auth/logout", "http://evil.test", "", f.token, ""), 403, "forbidden_origin"},
	}
	for _, c := range cases {
		code, b := testkit.Serve(f.h, c.req)
		if code != c.code || !strings.Contains(string(b), `"`+c.wantErrorKey+`"`) {
			t.Errorf("%s: %d %s", c.name, code, b)
		}
	}
	// a cross-site logout attempt did not revoke the session
	if code, _ := testkit.Get(t, f.h, "/api/v1/evaluator/cases", f.token); code != 200 {
		t.Fatalf("session lost after a refused cross-site logout: %d", code)
	}
	code, _ := testkit.Serve(f.h, post("/api/v1/auth/session", "http://example.com", "application/json; charset=utf-8", "", body))
	if code != 204 {
		t.Fatalf("same-origin JSON sign-in: %d", code)
	}
}

func TestSignOutRevokesServerSide(t *testing.T) {
	f := setup(t, catalogue)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, post("/api/v1/auth/session", "http://example.com", "application/json", "", `{"token":"`+f.token+`"}`))
	if rec.Code != 204 {
		t.Fatal(rec.Code)
	}
	c := rec.Result().Cookies()[0]
	if c.Name != "odys_session" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" {
		t.Fatalf("session cookie attributes: %+v", c)
	}
	if code, _ := testkit.Get(t, f.h, "/api/v1/evaluator/cases", f.token); code != 200 {
		t.Fatal(code)
	}
	rec = httptest.NewRecorder()
	f.h.ServeHTTP(rec, post("/api/v1/auth/logout", "http://example.com", "", f.token, ""))
	if rec.Code != 204 || rec.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatalf("logout: %d %+v", rec.Code, rec.Result().Cookies())
	}
	// the same token, replayed from a copied cookie, is now refused
	for _, p := range []string{"/api/v1/evaluator/cases", "/api/v1/brain/episodes"} {
		if code, _ := testkit.Get(t, f.h, p, f.token); code != 401 {
			t.Errorf("%s after sign-out: %d", p, code)
		}
	}
	if code, _ := testkit.Serve(f.h, post("/api/v1/auth/session", "http://example.com", "application/json", "", `{"token":"`+f.token+`"}`)); code != 401 {
		t.Errorf("a revoked token opened a new session: %d", code)
	}
}

func TestFailedSignInsAreThrottled(t *testing.T) {
	f := setup(t, catalogue)
	var codes []int
	for range 12 {
		code, _ := testkit.Serve(f.h, post("/api/v1/auth/session", "http://example.com", "application/json", "", `{"token":"guess"}`))
		codes = append(codes, code)
	}
	if codes[0] != 401 || codes[len(codes)-1] != 429 {
		t.Fatalf("failed sign-ins: %v", codes)
	}
	// while throttled, even a valid token is not examined
	if code, _ := testkit.Serve(f.h, post("/api/v1/auth/session", "http://example.com", "application/json", "", `{"token":"`+f.token+`"}`)); code != 429 {
		t.Fatalf("valid token during throttling: %d", code)
	}
}

func TestUnauthenticatedMetaIsMinimal(t *testing.T) {
	f := setup(t, catalogue)
	_, anon := testkit.Get(t, f.h, "/api/v1/meta", "")
	var m map[string]any
	if err := json.Unmarshal(anon, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"bundle_id", "bundle_kind", "role", "session_expires"} {
		if _, ok := m[k]; ok {
			t.Errorf("unauthenticated meta discloses %s", k)
		}
	}
	if m["synthetic"] != true || m["authenticated"] != false {
		t.Fatalf("unauthenticated meta: %s", anon)
	}
	_, signed := testkit.Get(t, f.h, "/api/v1/meta", f.token)
	testkit.ValidateSchema(t, "Meta", signed)
	if !bytes.Contains(signed, []byte(`"bundle_id"`)) {
		t.Fatalf("authenticated meta lacks the bundle identity: %s", signed)
	}
}

// TestStatusMatrix: every error class has a constant body that names no
// bundle, case, episode or evaluator field.
func TestStatusMatrix(t *testing.T) {
	f := setup(t, catalogue)
	viewer, _ := f.keys.Mint("brain_viewer", "x", 3600e9, f.now)
	del := httptest.NewRequest(http.MethodDelete, "/api/v1/evaluator/cases", nil)
	getBody := httptest.NewRequest(http.MethodGet, "/api/v1/evaluator/cases", strings.NewReader("{}"))
	cases := []struct {
		name string
		req  *http.Request
		code int
	}{
		{"bad parameter", authed(httptest.NewRequest(http.MethodGet, "/api/v1/brain/episodes/"+f.eps[0]+"/logs?limit=999999", nil), f.token), 400},
		{"GET with a body", authed(getBody, f.token), 400},
		{"no session", httptest.NewRequest(http.MethodGet, "/api/v1/evaluator/cases", nil), 401},
		{"Brain-viewer role", authed(httptest.NewRequest(http.MethodGet, "/api/v1/evaluator/cases", nil), viewer), 403},
		{"unknown episode", authed(httptest.NewRequest(http.MethodGet, "/api/v1/evaluator/episodes/ep-00000000000000000000/truth", nil), f.token), 404},
		{"unknown route", authed(httptest.NewRequest(http.MethodGet, "/api/v1/nope", nil), f.token), 404},
		{"DELETE", authed(del, f.token), 405},
		{"operator action", post("/api/v1/operator/launch-world", "http://example.com", "application/json", f.token, `{}`), 501},
		{"unexpected Host", onHost(authed(httptest.NewRequest(http.MethodGet, "/api/v1/evaluator/cases", nil), f.token), "evil.example"), 421},
	}
	leaks := []string{"synthetic-case", "P00000", "CONTROLLED_FAULT", "svc-", "truth_seal", "archive_sha256", f.eps[0], f.eps[1]}
	for _, c := range cases {
		code, b := testkit.Serve(f.h, c.req)
		if code != c.code {
			t.Errorf("%s: got %d want %d (%s)", c.name, code, c.code, b)
		}
		for _, l := range leaks {
			if strings.Contains(string(b), l) {
				t.Errorf("%s: response names %q: %s", c.name, l, b)
			}
		}
	}
}

func authed(r *http.Request, tok string) *http.Request {
	r.AddCookie(&http.Cookie{Name: "odys_session", Value: tok})

	return r
}

func onHost(r *http.Request, host string) *http.Request {
	r.Host = host

	return r
}

// TestHostAllowlist (H-2): the evaluator server answers its own origin only
// (here example.com, the in-process test identity). Under any other Host,
// including the Brain server's identity, localhost and a rebinding name,
// every route is refused with the constant 421 before authentication,
// static content or the auth endpoints run, even with a valid session and
// a matching Origin. X-Forwarded-Host is never consulted.
func TestHostAllowlist(t *testing.T) {
	f := setup(t, catalogue)
	for _, host := range []string{"127.0.0.1:8740", "localhost", "example.com:8080", "rebind.attacker.test", "evil.example"} {
		reqs := map[string]*http.Request{
			"meta":           httptest.NewRequest(http.MethodGet, "/api/v1/meta", nil),
			"evaluator data": authed(httptest.NewRequest(http.MethodGet, "/api/v1/evaluator/cases", nil), f.token),
			"brain data":     authed(httptest.NewRequest(http.MethodGet, "/api/v1/brain/episodes", nil), f.token),
			"static":         httptest.NewRequest(http.MethodGet, "/", nil),
			"sign-in":        post("/api/v1/auth/session", "http://"+host, "application/json", "", `{"token":"`+f.token+`"}`),
			"sign-out":       post("/api/v1/auth/logout", "http://"+host, "application/json", f.token, `{}`),
		}
		for name, r := range reqs {
			r.Host = host
			r.Header.Set("X-Forwarded-Host", "example.com")
			code, b := testkit.Serve(f.h, r)
			if code != http.StatusMisdirectedRequest || !strings.Contains(string(b), "misdirected_host") {
				t.Errorf("Host %s, %s: %d %s", host, name, code, b)
			}
		}
	}
	// the session is untouched by the refused sign-out, and the own Host works
	if code, b := testkit.Serve(f.h, authed(httptest.NewRequest(http.MethodGet, "/api/v1/evaluator/cases", nil), f.token)); code != 200 {
		t.Fatalf("own Host with a session: %d %s", code, b)
	}
}
