package httpx

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// TestHostPolicy (H-2): a request is served only when its Host, read with
// the policy origin's scheme and default port, names that origin exactly.
func TestHostPolicy(t *testing.T) {
	if _, err := NewHostPolicy(); err == nil {
		t.Fatal("a policy with no origin was accepted (there is no allow-all policy)")
	}
	for _, bad := range []string{"127.0.0.1:8740", "http://h/path", "ftp://h", "http://h:0", "http://h.", "http://user@h"} {
		if _, err := NewHostPolicy(bad); err == nil {
			t.Errorf("invalid origin %q accepted", bad)
		}
	}
	loop := MustHostPolicy("http://127.0.0.1:8740")
	ext := MustHostPolicy("https://odys.example")
	v6 := MustHostPolicy("http://[::1]:8741")
	cases := []struct {
		name string
		p    HostPolicy
		host string
		ok   bool
	}{
		{"exact", loop, "127.0.0.1:8740", true},
		{"another port", loop, "127.0.0.1:8741", false},
		{"another loopback address", loop, "127.0.0.2:8740", false},
		{"localhost alias", loop, "localhost:8740", false},
		{"no port (80)", loop, "127.0.0.1", false},
		{"DNS rebinding name", loop, "rebind.attacker.test:8740", false},
		{"trailing dot", loop, "127.0.0.1.:8740", false},
		{"non-canonical port", loop, "127.0.0.1:08740", false},
		{"empty", loop, "", false},
		{"external, default port", ext, "odys.example", true},
		{"external, explicit default port", ext, "odys.example:443", true},
		{"external, case-insensitive", ext, "ODYS.example", true},
		{"external, other port", ext, "odys.example:8443", false},
		{"external, other host", ext, "evil.example", false},
		{"external, suffix", ext, "odys.example.evil.test", false},
		{"IPv6", v6, "[::1]:8741", true},
		{"IPv6 without brackets", v6, "::1:8741", false},
		{"IPv6 zone", v6, "[::1%25lo]:8741", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host = c.host
		if got := c.p.Allows(r); got != c.ok {
			t.Errorf("%s: Host %q allowed=%v, want %v", c.name, c.host, got, c.ok)
		}
	}
	// a forwarded Host is never consulted
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Host = "evil.example"
	r.Header.Set("X-Forwarded-Host", "127.0.0.1:8740")
	r.Header.Set("Forwarded", "host=127.0.0.1:8740")
	if loop.Allows(r) {
		t.Error("X-Forwarded-Host / Forwarded reintroduced an alternate Host")
	}
}

// TestHostGuardRefusesBeforeAnything: an unexpected Host gets the constant
// 421 envelope with the security headers, and the wrapped handler never
// runs (no static file, API body, error page or redirect).
func TestHostGuardRefusesBeforeAnything(t *testing.T) {
	ran := false
	h := HostGuard(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { ran = true; _, _ = io.WriteString(w, "content") }),
		MustHostPolicy("http://127.0.0.1:8740"))
	for _, path := range []string{"/", "/api/v1/meta", "/assets/index.js", "/../etc/passwd", "/api/v1/nope"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host = "localhost:8740"
		rec := serve(h, r)
		if rec.Code != http.StatusMisdirectedRequest || !strings.Contains(rec.Body.String(), `"misdirected_host"`) || strings.Contains(rec.Body.String(), "content") {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Content-Security-Policy") == "" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: refusal lacks security headers: %v", path, rec.Header())
		}
	}
	if ran {
		t.Fatal("the wrapped handler ran for an unexpected Host")
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Host = "127.0.0.1:8740"
	if rec := serve(h, r); rec.Code != 200 || !ran {
		t.Fatalf("allowed Host refused: %d", rec.Code)
	}
}

// TestListenerOriginOverRealConnections: the policy derived from an actual
// listener (ephemeral port) answers that address only, over real HTTP.
func TestListenerOriginOverRealConnections(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := MustHostPolicy(ListenerOrigin(ln))
	srv := &http.Server{Handler: HostGuard(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }), p)}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	port := ln.Addr().(*net.TCPAddr).Port
	for host, want := range map[string]int{
		ln.Addr().String():                           200,
		"localhost:" + strconv.Itoa(port):            421,
		"127.0.0.2:" + strconv.Itoa(port):            421,
		"evil.example":                               421,
		"rebind.attacker.test:" + strconv.Itoa(port): 421,
	} {
		req, _ := http.NewRequest(http.MethodGet, "http://"+ln.Addr().String()+"/", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("Host %q: %d, want %d", host, resp.StatusCode, want)
		}
	}
}

// TestRefuseCookies: a request carrying a named cookie is refused, others
// pass, and the cookie value is never echoed.
func TestRefuseCookies(t *testing.T) {
	h := RefuseCookies(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }), "odys_session", "__Host-odys_session")
	for name, want := range map[string]int{"odys_session": 400, "__Host-odys_session": 400, "other": 200} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: name, Value: "secret-value"})
		rec := serve(h, r)
		if rec.Code != want || strings.Contains(rec.Body.String(), "secret-value") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}

// TestRefuseCookiesRawHeader (H-2 B-3): the refusal reads the raw Cookie
// header(s), case-insensitively, so a case variant, a second Cookie header,
// a malformed pair or a cookie Go's parser would drop is refused too, and
// no value is echoed. A request without the named cookies passes.
func TestRefuseCookiesRawHeader(t *testing.T) {
	h := RefuseCookies(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }), "odys_session", "__Host-odys_session")
	for name, tc := range map[string]struct {
		cookies []string
		want    int
	}{
		"upper-case name":            {[]string{"ODYS_SESSION=secret-value"}, 400},
		"upper-case __Host- variant": {[]string{"__HOST-ODYS_SESSION=secret-value"}, 400},
		"second Cookie header":       {[]string{"a=1", "odys_session=secret-value"}, 400},
		"malformed pair, no =":       {[]string{"odys_session"}, 400},
		"quoted name":                {[]string{"\"odys_session\"=secret-value"}, 400},
		"after another cookie":       {[]string{"theme=dark; odys_session=secret-value"}, 400},
		"unrelated cookies":          {[]string{"theme=dark; other=1"}, 200},
		"no cookie":                  {nil, 200},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		for _, c := range tc.cookies {
			r.Header.Add("Cookie", c)
		}
		rec := serve(h, r)
		if rec.Code != tc.want || strings.Contains(rec.Body.String(), "secret-value") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}

// TestRefuseHeaders (H-2 B-3): a request carrying a named header, in any
// case, is refused with the constant 400; the value is never echoed.
func TestRefuseHeaders(t *testing.T) {
	h := RefuseHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }), "Authorization", "Proxy-Authorization")
	for name, tc := range map[string]struct {
		header, value string
		want          int
	}{
		"Authorization":       {"Authorization", "Bearer secret-value", 400},
		"lower-case":          {"authorization", "Basic secret-value", 400},
		"Proxy-Authorization": {"Proxy-Authorization", "Basic secret-value", 400},
		"empty Authorization": {"Authorization", "", 400},
		"other header":        {"X-Request-Id", "secret-value", 200},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header[http.CanonicalHeaderKey(tc.header)] = []string{tc.value}
		rec := serve(h, r)
		if rec.Code != tc.want || (tc.want == 400 && strings.Contains(rec.Body.String(), "secret-value")) {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}

// TestOptionsAsteriskIsRefused (H-2 B-7): on the servers' http.Server an
// "OPTIONS *" request is not answered by net/http's built-in 200; it reaches
// the handler chain and Harden refuses the method.
func TestOptionsAsteriskIsRefused(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hosts := MustHostPolicy(ListenerOrigin(ln))
	srv := Server(HostGuard(Harden(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }), nil), hosts))
	go srv.Serve(ln)
	defer srv.Close()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = io.WriteString(c, "OPTIONS * HTTP/1.1\r\nHost: "+ln.Addr().String()+"\r\nConnection: close\r\n\r\n")
	b, _ := io.ReadAll(c)
	if !strings.HasPrefix(string(b), "HTTP/1.1 405 ") || !strings.Contains(string(b), "method_not_allowed") {
		t.Fatalf("OPTIONS *: %q", b)
	}
}

// TestCredentialHosts (H-2 B-1): the credential host of an origin ignores
// the port; two servers sharing one are refused, whatever their ports.
func TestCredentialHosts(t *testing.T) {
	for origin, want := range map[string]string{"http://127.0.0.1:8740": "127.0.0.1", "https://ODYS.example": "odys.example",
		"http://[::1]:8741": "::1", "http://h": "h"} {
		if got, err := CredentialHost(origin); err != nil || got != want {
			t.Errorf("%s: %q %v", origin, got, err)
		}
	}
	for _, bad := range []string{"", "127.0.0.1:8740", "http://h/path", "http://[::1", "ftp://h"} {
		if _, err := CredentialHost(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := DistinctCredentialHosts("http://127.0.0.1:8740", "http://127.0.0.2:8741"); err != nil {
		t.Fatal(err)
	}
	for _, peer := range []string{"http://127.0.0.1:8741", "http://127.0.0.1", "https://127.0.0.1:8443", "http://[::ffff:127.0.0.1]:8741"} {
		if err := DistinctCredentialHosts("http://127.0.0.1:8740", peer); err == nil {
			t.Errorf("peer %s on the same host accepted", peer)
		}
	}
	if err := DistinctCredentialHosts("http://[::1]:8740", "http://[0:0:0:0:0:0:0:1]:8741"); err == nil {
		t.Error("two spellings of ::1 accepted as distinct hosts")
	}
	if err := DistinctCredentialHosts("http://127.0.0.1:8740", "nonsense"); err == nil {
		t.Error("malformed peer accepted")
	}
}
