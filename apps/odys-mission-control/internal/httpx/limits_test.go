package httpx

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
)

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

var okHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

func TestBoundRateLimit(t *testing.T) {
	h := Bound(okHandler, Limits{MaxInFlight: 4, RatePerSec: 0.001, Burst: 2, Timeout: time.Second})
	codes := []int{}
	for range 3 {
		codes = append(codes, serve(h, httptest.NewRequest(http.MethodGet, "/api/v1/meta", nil)).Code)
	}
	if codes[0] != 200 || codes[1] != 200 || codes[2] != http.StatusTooManyRequests {
		t.Fatalf("rate limit: %v", codes)
	}
	// a client-chosen cookie or forwarded header does not buy a new bucket
	spoof := httptest.NewRequest(http.MethodGet, "/api/v1/meta", nil)
	spoof.AddCookie(&http.Cookie{Name: "odys_session", Value: "fresh"})
	spoof.Header.Set("X-Forwarded-For", "203.0.113.9")
	if c := serve(h, spoof).Code; c != http.StatusTooManyRequests {
		t.Fatalf("cookie/X-Forwarded-For evaded the limit: %d", c)
	}
	// another connection address has its own bucket
	other := httptest.NewRequest(http.MethodGet, "/api/v1/meta", nil)
	other.RemoteAddr = "192.0.2.7:4000"
	if c := serve(h, other).Code; c != 200 {
		t.Fatalf("another client throttled: %d", c)
	}
	// static assets are not rate limited
	if c := serve(h, httptest.NewRequest(http.MethodGet, "/assets/x.js", nil)).Code; c != 200 {
		t.Fatalf("static asset throttled: %d", c)
	}
}

func TestBoundInFlightAndTimeout(t *testing.T) {
	full := Bound(okHandler, Limits{MaxInFlight: 0, RatePerSec: 100, Burst: 100, Timeout: time.Second})
	rec := serve(full, httptest.NewRequest(http.MethodGet, "/api/v1/meta", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"resource_limit"`) {
		t.Fatalf("saturated server: %d %s", rec.Code, rec.Body)
	}
	slow := Bound(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}), Limits{MaxInFlight: 4, RatePerSec: 100, Burst: 100, Timeout: 50 * time.Millisecond})
	rec = serve(slow, httptest.NewRequest(http.MethodGet, "/api/v1/brain/episodes", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"timeout"`) {
		t.Fatalf("slow handler: %d %s", rec.Code, rec.Body)
	}
}

func TestBoundBodies(t *testing.T) {
	h := Bound(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, MaxBodyBytes+10)
		n := 0
		for {
			m, err := r.Body.Read(buf[n:])
			n += m
			if err != nil {
				if !strings.Contains(err.Error(), "too large") && n <= MaxBodyBytes {
					w.WriteHeader(http.StatusOK)
					return
				}
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}
		}
	}), DefaultLimits)
	get := httptest.NewRequest(http.MethodGet, "/api/v1/meta", strings.NewReader("x"))
	if c := serve(h, get).Code; c != http.StatusBadRequest {
		t.Fatalf("GET with a body: %d", c)
	}
	big := httptest.NewRequest(http.MethodPost, "/api/v1/auth/session", strings.NewReader(strings.Repeat("x", MaxBodyBytes+1)))
	if c := serve(h, big).Code; c != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized POST body was readable: %d", c)
	}
}

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		origin, fetchSite string
		want              bool
	}{
		{"http://example.com", "", true},
		{"http://example.com", "same-origin", true},
		{"http://EXAMPLE.com", "", true},
		{"", "", false},
		{"null", "", false},
		{"http://evil.test", "", false},
		{"http://example.com.evil.test", "", false},
		{"http://example.com", "cross-site", false},
		{"http://example.com", "same-site", false},
		{"ftp://example.com", "", false},
		{"http://user@example.com", "", false},
		{"http://example.com/path", "", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/session", nil)
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.fetchSite != "" {
			r.Header.Set("Sec-Fetch-Site", c.fetchSite)
		}
		if got := SameOrigin(r); got != c.want {
			t.Errorf("Origin %q Sec-Fetch-Site %q: got %v", c.origin, c.fetchSite, got)
		}
	}
}

func TestLimiterIsBounded(t *testing.T) {
	l := NewLimiter(0.0001, 1)
	for i := range maxClients + 500 {
		l.Allow("client-" + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + time.Duration(i).String())
	}
	if n := l.Size(); n > maxClients {
		t.Fatalf("limiter tracks %d clients (bound %d)", n, maxClients)
	}
	if l.Allow("one-more-new-client") {
		t.Fatal("a new client was admitted while the table is full of active clients")
	}
}

func TestExternalOriginPolicy(t *testing.T) {
	o, err := ParseExternalOrigin("https://ODYS.example")
	if err != nil || !o.Secure() {
		t.Fatal(o, err)
	}
	req := func(origin, host, fwdHost string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/session", nil)
		r.Host = host
		r.Header.Set("Origin", origin)
		if fwdHost != "" {
			r.Header.Set("X-Forwarded-Host", fwdHost)
			r.Header.Set("X-Forwarded-Proto", "https")
		}

		return r
	}
	if !o.Allows(req("https://odys.example", "127.0.0.1:8741", "")) {
		t.Fatal("configured external origin refused")
	}
	if o.Allows(req("http://odys.example", "odys.example", "")) || o.Allows(req("https://evil.test", "evil.test", "evil.test")) {
		t.Fatal("an origin other than the configured one was accepted")
	}
	// default policy: the Host header, never X-Forwarded-Host
	if SameOrigin(req("https://evil.test", "127.0.0.1:8741", "evil.test")) {
		t.Fatal("X-Forwarded-Host was trusted")
	}
	for _, bad := range []string{"", "odys.example", "https://odys.example/path", "https://u@odys.example", "ftp://odys.example", "https://odys.example?x=1"} {
		if _, err := ParseExternalOrigin(bad); err == nil {
			t.Errorf("--external-origin %q accepted", bad)
		}
	}
}

func TestStaticRefusesOversizedAsset(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html>"), 0o644)
	_ = os.Mkdir(filepath.Join(dir, "assets"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "assets", "big.js"), make([]byte, 2048), 0o644)
	old := envelope.MaxResponseBytes
	envelope.MaxResponseBytes = 1024
	defer func() { envelope.MaxResponseBytes = old }()
	h, err := Static(dir)
	if err != nil {
		t.Fatal(err)
	}
	rec := serve(h, httptest.NewRequest(http.MethodGet, "/assets/big.js", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Body.Len() > 200 || rec.Header().Get("Cache-Control") != "" {
		t.Fatalf("oversized asset: %d (%d bytes, headers %v)", rec.Code, rec.Body.Len(), rec.Header())
	}
}

// TestOriginExactSchemeHostPort: origins are compared as
// scheme://host:effective-port, exactly.
// TestCanonicalHostBrackets (H-2 B-8): brackets are accepted only around an
// IPv6 literal, on both sides; any other bracket spelling is refused.
func TestCanonicalHostBrackets(t *testing.T) {
	for host, want := range map[string]string{"[::1]:8741": "http://[::1]:8741", "[::1]": "http://[::1]:80", "[fe80::1%25eth0]:80": "",
		"[0:0:0:0:0:0:0:1]:8741": "http://[::1]:8741", "[0::1]:8741": "http://[::1]:8741", "[::ffff:127.0.0.1]:8741": "http://127.0.0.1:8741",
		"127.000.000.001:8741": "", "[::FFFF:7F00:1]:8741": "http://127.0.0.1:8741",
		"[::1": "", "::1]:8741": "", "[:8741": "", "[h]:8741": "", "[127.0.0.1]:8741": "", "[[::1]]:8741": ""} {
		got, ok := canonicalOrigin("http", host)
		if (want == "") == ok || (ok && got != want) {
			t.Errorf("Host %q: %q %v (want %q)", host, got, ok, want)
		}
	}
}

func TestOriginExactSchemeHostPort(t *testing.T) {
	req := func(origin, host string, tls bool) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
		r.Host = host
		r.Header.Set("Origin", origin)
		if !tls {
			r.TLS = nil
		}

		return r
	}
	def := OriginPolicy{}
	cases := []struct {
		origin, host string
		want         bool
	}{
		{"http://127.0.0.1:8741", "127.0.0.1:8741", true},
		{"https://127.0.0.1:8741", "127.0.0.1:8741", false}, // scheme differs from this plain-HTTP connection
		{"http://127.0.0.1:8742", "127.0.0.1:8741", false},  // port
		{"http://h:80", "h", true},                          // effective port
		{"http://h", "h:80", true},
		{"http://h", "h:8080", false},
		{"http://H", "h", true},
		{"http://[::1]:8741", "[::1]:8741", true},
		{"http://[::1]:8741", "[::1]:8742", false},
		{"http://[::1]:8741", "[::1:8741", false},        // half-bracketed (B-8)
		{"http://[::1]:8741", "::1]:8741", false},        // half-bracketed
		{"http://[::1]:8741", "[:8741", false},           // empty bracket
		{"http://[::1]:8741", "[h]:8741", false},         // brackets around a name
		{"http://[::1]:8741", "[127.0.0.1]:8741", false}, // brackets around IPv4
		{"http://h.:8741", "h.:8741", false},             // trailing dot refused
		{"http://h:08741", "h:8741", false},              // non-canonical port spelling
		{"http://h:0", "h:0", false},
		{"http://h:70000", "h:70000", false},
	}
	for _, c := range cases {
		if got := def.Allows(req(c.origin, c.host, false)); got != c.want {
			t.Errorf("Origin %s vs Host %s: got %v", c.origin, c.host, got)
		}
	}
	ext, err := ParseExternalOrigin("https://ODYS.example")
	if err != nil || ext.External != "https://odys.example:443" {
		t.Fatalf("canonical external origin: %q %v", ext.External, err)
	}
	for origin, want := range map[string]bool{"https://odys.example": true, "https://odys.example:443": true,
		"https://odys.example:8443": false, "http://odys.example:443": false, "http://odys.example": false} {
		if got := ext.Allows(req(origin, "10.0.0.5:8741", false)); got != want {
			t.Errorf("external, Origin %s: got %v", origin, got)
		}
	}
}
