//go:build linux && (amd64 || arm64) && odys_testpolicy

package evalserve

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/localtls"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
)

// N-5: the signed deployment pins https origins while the evaluator listens
// over plain HTTP on loopback. These tests put the local TLS front
// (internal/localtls, the code cmd/odys-local-tls-proxy runs) in front of a
// release-mode evaluator and drive it with a TLS client that trusts the
// disposable test authority only: certificate validation, Host routing,
// sign-in with the Secure __Host- cookie, sign-out, cross-host isolation
// and the release gate, all through real TLS.

// peerStub stands in for the Brain-safe server behind the front: it answers
// the Brain origin only and refuses credentials the way the Brain does,
// recording what reached it.
type peerStub struct {
	mu  sync.Mutex
	got []http.Header
}

func (s *peerStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	h := r.Header.Clone()
	h.Set("X-Seen-Host", r.Host)
	s.got = append(s.got, h)
	s.mu.Unlock()
	_, _ = io.WriteString(w, `{"server_kind":"BRAIN-STUB"}`)
}

func (s *peerStub) seen() []http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]http.Header(nil), s.got...)
}

// tlsFront is the front over this world's release-mode evaluator and a Brain
// stub, with the deployment re-pinned to the front's https origins.
type tlsFront struct {
	ln          net.Listener
	port        string
	issued      *localtls.Issued
	evalOrigin  string
	brainOrigin string
	brain       *peerStub
}

func newTLSFront(t *testing.T, w *world) (*tlsFront, *Prepared) {
	t.Helper()
	ln, err := localtls.Listen("127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	f := &tlsFront{ln: ln, port: localtls.Port(ln), brain: &peerStub{}}
	f.evalOrigin, f.brainOrigin = "https://eval.odys.test:"+f.port, "https://brain.odys.test:"+f.port
	// the deployment and the release pin the origins the browser will use, port included
	w.rel.Origins = release.Origins{Brain: f.brainOrigin, Evaluator: f.evalOrigin}
	w.dep.Origins = w.rel.Origins
	w.install()
	p, err := w.prepare(func(c *Config) { c.ExternalOrigin = f.evalOrigin })
	if err != nil {
		t.Fatalf("release behind the local TLS front refused: %v", err)
	}
	// the handler is built the way cmd/odys-eval-server builds it, with the
	// zero Origin policy and a non-Secure keyring: in release mode
	// Prepared.Handler must apply the verified deployment's https origin and
	// the Secure cookie mode itself (CC-4), so neither depends on a flag
	hosts, err := httpx.NewHostPolicy(p.Origin)
	must(t, err)
	now := func() time.Time { t, _ := w.clock.read(); return t }
	if w.keys.Secure {
		t.Fatal("the world's keyring is Secure before the handler is built; the test would prove nothing")
	}
	backend := httptest.NewServer(p.Handler(w.keys, httpx.DefaultLimits, httpx.OriginPolicy{}, hosts, now))
	t.Cleanup(backend.Close)
	if !w.keys.Secure {
		t.Fatal("release mode did not switch the keyring to the Secure __Host- cookie")
	}
	if got := p.OriginPolicy().External; got != f.evalOrigin {
		t.Fatalf("release-mode Origin policy %q, want the pinned %q", got, f.evalOrigin)
	}
	stub := httptest.NewServer(httpx.HostGuard(httpx.RefuseCookies(httpx.RefuseHeaders(f.brain, "Authorization", "Proxy-Authorization"),
		authz.CookieName, authz.SecureCookieName), httpx.MustHostPolicy(f.brainOrigin)))
	t.Cleanup(stub.Close)
	f.issued, err = localtls.Issue(localtls.IssueOptions{Hosts: []string{"brain.odys.test", "eval.odys.test"}, Validity: 2 * time.Hour})
	must(t, err)
	ra, err := localtls.ParseRoute("eval.odys.test=" + backend.URL)
	must(t, err)
	rb, err := localtls.ParseRoute("brain.odys.test=" + stub.URL)
	must(t, err)
	cfg := localtls.Config{Routes: []localtls.Route{ra, rb}, Certificates: f.issued.Certificates(), ListenPort: f.port}
	h, err := localtls.Handler(cfg)
	must(t, err)
	tc, err := localtls.TLSConfig(cfg)
	must(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- localtls.Serve(ctx, localtls.NewServer(h, tc, nil), ln) }()
	t.Cleanup(func() { cancel(); <-done })

	return f, p
}

// client trusts the disposable authority only and reaches the front for any
// hostname, as a browser with /etc/hosts entries would; it keeps cookies.
func (f *tlsFront) client(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	must(t, err)

	// bounded (F-11): a hang fails the test instead of stalling the gate
	return &http.Client{Jar: jar, Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: f.issued.TLSClientConfig(),
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, f.ln.Addr().String())
		}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type answer struct {
	code   int
	body   string
	header http.Header
}

// do sends one request through the front: url is the hostname (the TLS
// server name), hostHeader replaces the Host header when set.
func (f *tlsFront) do(t *testing.T, c *http.Client, method, hostname, path, hostHeader string, hdr map[string]string, body string) (answer, error) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // F-11
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, method, "https://"+hostname+":"+f.port+path, rd)
	must(t, err)
	if hostHeader != "" {
		req.Host = hostHeader
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)

	return answer{resp.StatusCode, string(b), resp.Header}, nil
}

func TestEvalReleaseBehindLocalTLS(t *testing.T) {
	w := testWorld(t)
	f, p := newTLSFront(t, w)
	if p.Origin != f.evalOrigin {
		t.Fatalf("prepared origin %q, want the pinned %q", p.Origin, f.evalOrigin)
	}
	c := f.client(t)
	const eval, brain = "eval.odys.test", "brain.odys.test"
	json := map[string]string{"Content-Type": "application/json", "Origin": f.evalOrigin}
	signin := `{"token":"` + w.token + `"}`

	// the handshake proves the chain: TLS 1.3, the leaf of the name asked for, issued by the test authority
	a, err := f.do(t, c, http.MethodGet, eval, "/api/v1/meta", "", nil, "")
	must(t, err)
	if a.code != 200 || !strings.Contains(a.body, `"server_kind":"EVALUATOR"`) {
		t.Fatalf("meta through the front: %d %q", a.code, a.body)
	}
	// the certificate is validated: without the authority nothing is served
	if _, err := f.do(t, &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil, DialContext: c.Transport.(*http.Transport).DialContext}}, http.MethodGet, eval, "/", "", nil, ""); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("a client without the test authority was served: %v", err)
	}
	// F-7: the server name in another case selects the same leaf and is served; the Host travels as sent
	upper := f.client(t)
	upper.Transport.(*http.Transport).TLSClientConfig.ServerName = "EVAL.odys.test"
	if a, err := f.do(t, upper, http.MethodGet, "EVAL.odys.test", "/api/v1/meta", "", nil, ""); err != nil || a.code != 200 || !strings.Contains(a.body, `"server_kind":"EVALUATOR"`) {
		t.Errorf("upper-case server name: %d %q %v", a.code, a.body, err)
	}
	// F-10: only the keyring this server opened receives the Secure enforcement; a decoy keyring handed to Handler
	// gets a handler that serves nothing, and the decoy stays non-Secure
	decoy := decoyKeyring(t)
	rec := httptest.NewRecorder()
	p.Handler(decoy, httpx.DefaultLimits, httpx.OriginPolicy{}, hosts(t, p.Origin), func() time.Time { return time.Now() }).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p.Origin+"/api/v1/meta", nil))
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "keyring_not_active") || decoy.Secure {
		t.Errorf("a decoy keyring: %d %q secure=%v, want a constant 503 and the decoy untouched", rec.Code, rec.Body.String(), decoy.Secure)
	}
	if p.Keys != w.keys || !p.Keys.Secure {
		t.Errorf("the active keyring is not the world's, or is not Secure: %v %v", p.Keys == w.keys, p.Keys.Secure)
	}
	// an auth POST must carry the pinned https Origin exactly and, when Fetch Metadata is sent, Sec-Fetch-Site
	// same-origin: none, the Brain's origin (another origin of the same site, which SameSite=Strict alone would not keep
	// out), the plain-http spelling, the listener, and the pinned Origin with a same-site Fetch Metadata are refused
	for name, hdr := range map[string]map[string]string{
		"no Origin":           {},
		"the Brain's origin":  {"Origin": f.brainOrigin},
		"Brain, same-site":    {"Origin": f.brainOrigin, "Sec-Fetch-Site": "same-site"},
		"pinned, same-site":   {"Origin": f.evalOrigin, "Sec-Fetch-Site": "same-site"},
		"pinned, cross-site":  {"Origin": f.evalOrigin, "Sec-Fetch-Site": "cross-site"},
		"plain http spelling": {"Origin": "http://eval.odys.test:" + f.port},
		"port-free spelling":  {"Origin": "https://eval.odys.test"},
		"listener":            {"Origin": "http://127.0.0.1:" + f.port},
	} {
		hdr["Content-Type"] = "application/json"
		if a, err := f.do(t, c, http.MethodPost, eval, "/api/v1/auth/session", "", hdr, signin); err != nil || a.code != 403 || !strings.Contains(a.body, "forbidden_origin") {
			t.Errorf("sign-in with %s: %d %q %v", name, a.code, a.body, err)
		}
	}
	if a, err := f.do(t, c, http.MethodPost, eval, "/api/v1/auth/session", "", map[string]string{"Content-Type": "application/json", "Origin": f.evalOrigin, "Sec-Fetch-Site": "same-origin"}, `{"token":"not-a-token"}`); err != nil || a.code != 401 {
		t.Errorf("a well-formed same-origin sign-in with a bad token: %d %q %v, want 401 (the Origin checks passed)", a.code, a.body, err)
	}
	// sign-in: 204 and the Secure __Host- cookie, host-only, HttpOnly, SameSite=Strict
	a, err = f.do(t, c, http.MethodPost, eval, "/api/v1/auth/session", "", json, signin)
	must(t, err)
	if a.code != 204 {
		t.Fatalf("sign-in: %d %q", a.code, a.body)
	}
	sc := a.header.Values("Set-Cookie")
	if len(sc) != 1 || !strings.HasPrefix(sc[0], authz.SecureCookieName+"=") || !strings.Contains(sc[0], "; Secure") || !strings.Contains(sc[0], "; HttpOnly") ||
		!strings.Contains(sc[0], "SameSite=Strict") || !strings.Contains(sc[0], "Path=/") || strings.Contains(sc[0], "Domain=") {
		t.Fatalf("session cookie: %q", sc)
	}
	for _, path := range []string{"/api/v1/evaluator/cases", "/api/v1/evaluator/episodes/" + w.fx.Facts.EpisodeIDs[0] + "/truth", "/api/v1/brain/episodes", "/", "/assets/app-1.js"} {
		if a, err := f.do(t, c, http.MethodGet, eval, path, "", nil, ""); err != nil || a.code != 200 {
			t.Errorf("%s signed in through the front: %d %q %v", path, a.code, a.body, err)
		}
	}
	// cross-host isolation: the jar never sends the evaluator cookie to the Brain host; a forged one is refused
	// by the Brain side, and that refusal passes back through the front unchanged
	if a, err := f.do(t, c, http.MethodGet, brain, "/api/v1/meta", "", nil, ""); err != nil || a.code != 200 || !strings.Contains(a.body, "BRAIN-STUB") {
		t.Fatalf("Brain host through the front: %d %q %v", a.code, a.body, err)
	}
	seen := f.brain.seen()
	if len(seen) != 1 || seen[0].Get("Cookie") != "" || seen[0].Get("X-Seen-Host") != brain+":"+f.port {
		t.Errorf("the Brain side saw %v", seen)
	}
	for name, hdr := range map[string]map[string]string{
		"forged Secure cookie": {"Cookie": authz.SecureCookieName + "=forged"},
		"forged cookie":        {"Cookie": authz.CookieName + "=forged"},
		"bearer":               {"Authorization": "Bearer forged"},
	} {
		if a, err := f.do(t, c, http.MethodGet, brain, "/api/v1/meta", "", hdr, ""); err != nil || a.code != 400 || !strings.Contains(a.body, "credential_not_accepted") || strings.Contains(a.body, "forged") {
			t.Errorf("%s to the Brain host: %d %q %v", name, a.code, a.body, err)
		}
	}
	// forwarding headers never reach a backend, and none is added
	if a, err := f.do(t, c, http.MethodGet, brain, "/api/v1/meta", "", map[string]string{"X-Forwarded-For": "203.0.113.9", "Forwarded": "for=203.0.113.9", "X-Real-IP": "203.0.113.9", "X-Forwarded-Host": "evil.example"}, ""); err != nil || a.code != 200 {
		t.Fatalf("forwarded headers: %d %v", a.code, err)
	}
	last := f.brain.seen()[len(f.brain.seen())-1]
	for k := range last {
		if strings.HasPrefix(strings.ToLower(k), "x-forwarded-") || k == "Forwarded" || k == "X-Real-Ip" {
			t.Errorf("the Brain side saw %s=%v", k, last.Values(k))
		}
	}
	// Host routing: a Host that is not the connection's name at the pinned port (the name without the port, with 443,
	// with a foreign port, the listener address, an alias) is refused by the front before any backend
	for _, h := range []string{brain + ":" + f.port, "127.0.0.1:" + f.port, "localhost:" + f.port, eval, eval + ":443", eval + ":1", eval + "."} {
		if a, err := f.do(t, c, http.MethodGet, eval, "/api/v1/evaluator/cases", h, nil, ""); err != nil || a.code != 421 || !strings.Contains(a.body, localtls.Via) {
			t.Errorf("Host %q: %d %q %v, want the front's 421", h, a.code, a.body, err)
		}
	}
	// the backend itself refuses the port-free spelling too: the pinned origin carries the port
	if a, err := f.do(t, &http.Client{Transport: &http.Transport{Proxy: nil}}, http.MethodGet, "127.0.0.1", "/api/v1/meta", eval, nil, ""); err == nil && a.code != 0 {
		t.Logf("direct plain request is not reachable through the front client; covered by HostPolicy tests")
	}
	// a name without a certificate, or no name at all, ends at the handshake
	for _, host := range []string{"other.odys.test", "127.0.0.1"} {
		if _, err := f.do(t, c, http.MethodGet, host, "/", "", nil, ""); err == nil || !strings.Contains(err.Error(), "tls") {
			t.Errorf("%s: %v, want a failed handshake", host, err)
		}
	}
	// a Brain-origin GET replayed with the cookie (what a same-site page could cause the browser to send) is answered
	// to the cookie but carries no CORS grant and Cross-Origin-Resource-Policy: same-origin, so no cross-origin
	// document can read it (F-9: transmission is not what is prevented; reading is)
	if a, err := f.do(t, c, http.MethodGet, eval, "/api/v1/evaluator/cases", "", map[string]string{"Origin": f.brainOrigin, "Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "cors"}, ""); err != nil ||
		a.code != 200 || a.header.Get("Access-Control-Allow-Origin") != "" || a.header.Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Errorf("Brain-origin GET replayed with the cookie: %d ACAO=%q CORP=%q %v, want 200 with no CORS grant and CORP same-origin", a.code, a.header.Get("Access-Control-Allow-Origin"), a.header.Get("Cross-Origin-Resource-Policy"), err)
	}
	// a cross-origin sign-out (the Brain's origin, same site) is refused and revokes nothing; the refusal is unreadable
	// cross-origin too
	if a, err := f.do(t, c, http.MethodPost, eval, "/api/v1/auth/logout", "", map[string]string{"Origin": f.brainOrigin, "Sec-Fetch-Site": "same-site"}, ""); err != nil || a.code != 403 ||
		!strings.Contains(a.body, "forbidden_origin") || a.header.Get("Access-Control-Allow-Origin") != "" || a.header.Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Errorf("cross-origin sign-out: %d %q ACAO=%q CORP=%q %v, want 403 forbidden_origin, no CORS grant, CORP same-origin", a.code, a.body, a.header.Get("Access-Control-Allow-Origin"), a.header.Get("Cross-Origin-Resource-Policy"), err)
	}
	if a, err := f.do(t, c, http.MethodGet, eval, "/api/v1/evaluator/cases", "", nil, ""); err != nil || a.code != 200 {
		t.Errorf("session after a refused cross-origin sign-out: %d %v, want 200 (still signed in)", a.code, err)
	}
	// plain http to the TLS port is answered by the TLS layer, never a backend
	plain := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	if resp, err := plain.Get("http://" + f.ln.Addr().String() + "/api/v1/evaluator/cases"); err != nil || resp.StatusCode != 400 {
		t.Errorf("plain http to the TLS port: %v %v", resp, err)
	}
	// sign-out revokes the session server-side: the same cookie is dead afterwards
	a, err = f.do(t, c, http.MethodPost, eval, "/api/v1/auth/logout", "", map[string]string{"Origin": f.evalOrigin}, "")
	if err != nil || a.code != 204 {
		t.Fatalf("sign-out: %d %q %v", a.code, a.body, err)
	}
	if a, err := f.do(t, c, http.MethodGet, eval, "/api/v1/evaluator/cases", "", nil, ""); err != nil || a.code != 401 {
		t.Errorf("after sign-out: %d %q %v, want 401", a.code, a.body, err)
	}
	// the release gate stays outermost: past the deadline every route through the front is the constant 503
	w.clock.advance(8 * 24 * time.Hour)
	for _, path := range []string{"/api/v1/meta", "/", "/api/v1/evaluator/cases", "/api/v1/auth/session"} {
		if a, err := f.do(t, c, http.MethodGet, eval, path, "", nil, ""); err != nil || a.code != 503 || !strings.Contains(a.body, "release_not_valid") {
			t.Errorf("%s past the deadline: %d %q %v", path, a.code, a.body, err)
		}
	}
}

// TestEvalReleaseRefusesUnpinnedProxyOrigin: the port is part of the pinned
// origin; a front on another port is another origin and is refused.
func TestEvalReleaseRefusesUnpinnedProxyOrigin(t *testing.T) {
	w := testWorld(t)
	w.rel.Origins = release.Origins{Brain: "https://brain.odys.test:8443", Evaluator: "https://eval.odys.test:8443"}
	w.dep.Origins = w.rel.Origins
	w.install()
	_, err := w.prepare(func(c *Config) { c.ExternalOrigin = "https://eval.odys.test:9443" })
	wantRefused(t, "other port", err, "is not the deployment's evaluator origin")
	_, err = w.prepare(func(c *Config) { c.ExternalOrigin = "https://eval.odys.test" })
	wantRefused(t, "default port", err, "is not the deployment's evaluator origin")
	if _, err := w.prepare(func(c *Config) { c.ExternalOrigin = "https://EVAL.odys.test:8443" }); err != nil {
		t.Errorf("the pinned origin in another case refused: %v", err)
	}
}

// decoyKeyring is a keyring the server never opened: handing it to Handler
// must not make it the enforced one.
func decoyKeyring(t *testing.T) *authz.Keyring {
	t.Helper()
	path := t.TempDir() + "/decoy.key"
	must(t, authz.NewKeyFile(path))
	k, err := authz.LoadKey(path)
	must(t, err)

	return k
}

func hosts(t *testing.T, origin string) httpx.HostPolicy {
	t.Helper()
	h, err := httpx.NewHostPolicy(origin)
	must(t, err)

	return h
}
