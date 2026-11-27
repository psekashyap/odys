//go:build linux && (amd64 || arm64) && odys_testpolicy

package brainserve

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/localtls"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
)

// N-5: the Brain-safe server in release mode behind the local TLS front
// (internal/localtls): the deployment pins https origins with the front's
// port, the browser's Host reaches the real Brain handler, which answers
// its own https origin and refuses every credential, and the release gate
// stays outermost through the front.

type evalStub struct {
	mu  sync.Mutex
	got []string // Host headers seen
}

func (s *evalStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.got = append(s.got, r.Host)
	s.mu.Unlock()
	_, _ = io.WriteString(w, `{"server_kind":"EVALUATOR-STUB"}`)
}

func TestBrainReleaseBehindLocalTLS(t *testing.T) {
	w := testWorld(t)
	ln, err := localtls.Listen("127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	port := localtls.Port(ln)
	brainOrigin, evalOrigin := "https://brain.odys.test:"+port, "https://eval.odys.test:"+port
	w.rel.Origins = release.Origins{Brain: brainOrigin, Evaluator: evalOrigin}
	w.dep.Origins = w.rel.Origins
	w.install()
	p, err := w.prepare(func(c *Config) { c.ExternalOrigin = brainOrigin })
	if err != nil {
		t.Fatalf("release behind the local TLS front refused: %v", err)
	}
	if p.Origin != brainOrigin {
		t.Fatalf("prepared origin %q, want %q", p.Origin, brainOrigin)
	}
	hosts, err := httpx.NewHostPolicy(p.Origin)
	must(t, err)
	backend := httptest.NewServer(p.Handler(httpx.DefaultLimits, hosts))
	t.Cleanup(backend.Close)
	stub := &evalStub{}
	evalSrv := httptest.NewServer(httpx.HostGuard(stub, httpx.MustHostPolicy(evalOrigin)))
	t.Cleanup(evalSrv.Close)
	issued, err := localtls.Issue(localtls.IssueOptions{Hosts: []string{"brain.odys.test", "eval.odys.test"}, Validity: 2 * time.Hour})
	must(t, err)
	ra, err := localtls.ParseRoute("brain.odys.test=" + backend.URL)
	must(t, err)
	rb, err := localtls.ParseRoute("eval.odys.test=" + evalSrv.URL)
	must(t, err)
	cfg := localtls.Config{Routes: []localtls.Route{ra, rb}, Certificates: issued.Certificates(), ListenPort: port}
	h, err := localtls.Handler(cfg)
	must(t, err)
	tc, err := localtls.TLSConfig(cfg)
	must(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- localtls.Serve(ctx, localtls.NewServer(h, tc, nil), ln) }()
	t.Cleanup(func() { cancel(); <-done })
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: issued.TLSClientConfig(), // bounded (F-11)
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, ln.Addr().String())
		}}}
	do := func(hostname, path, hostHeader string, hdr map[string]string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "https://"+hostname+":"+port+path, nil)
		must(t, err)
		if hostHeader != "" {
			req.Host = hostHeader
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)

		return resp.StatusCode, string(b)
	}
	const brain, eval = "brain.odys.test", "eval.odys.test"
	for path, want := range map[string]string{
		"/":                      "<title>odys</title>",
		"/assets/app-1.js":       "console.log('release')",
		"/api/v1/meta":           `"server_kind":"BRAIN"`,
		"/api/v1/brain/episodes": `"episode_id"`,
	} {
		if code, b := do(brain, path, "", nil); code != 200 || !strings.Contains(b, want) {
			t.Errorf("%s through the front: %d %.200q, want 200 containing %q", path, code, b, want)
		}
	}
	if code, b := do(brain, "/api/v1/meta", "", nil); !strings.Contains(b, `"bundle_kind":"SEALED_EXPORT"`) {
		t.Errorf("meta: %d %q", code, b)
	}
	// the evaluator hostname is another backend; the Brain never sees it
	if code, b := do(eval, "/api/v1/meta", "", nil); code != 200 || !strings.Contains(b, "EVALUATOR-STUB") {
		t.Errorf("eval host: %d %q", code, b)
	}
	if stub.got[0] != eval+":"+port {
		t.Errorf("evaluator side saw Host %q", stub.got[0])
	}
	// a Host that is not the connection's name at the pinned port (the port-free form included: the pin carries the
	// port) is refused by the front before any backend
	for _, h := range []string{eval + ":" + port, "127.0.0.1:" + port, brain, brain + ":443", brain + ":1", "localhost:" + port} {
		if code, b := do(brain, "/api/v1/meta", h, nil); code != 421 || !strings.Contains(b, localtls.Via) {
			t.Errorf("Host %q: %d %q, want the front's 421", h, code, b)
		}
	}
	// the real Brain handler refuses every credential, through the front, with its own constant 400
	for name, hdr := range map[string]map[string]string{
		"session cookie": {"Cookie": "odys_session=forged"},
		"Secure cookie":  {"Cookie": "__Host-odys_session=forged"},
		"case variant":   {"Cookie": "ODYS_SESSION=forged"},
		"bearer":         {"Authorization": "Bearer forged"},
		"among others":   {"Cookie": "theme=dark; __Host-odys_session=forged"},
	} {
		if code, b := do(brain, "/api/v1/meta", "", hdr); code != 400 || !strings.Contains(b, "credential_not_accepted") || strings.Contains(b, "forged") {
			t.Errorf("%s: %d %q", name, code, b)
		}
	}
	// forwarding headers are stripped by the front (and never read by the Brain): the request is simply served
	if code, _ := do(brain, "/api/v1/meta", "", map[string]string{"X-Forwarded-For": "203.0.113.9", "X-Forwarded-Host": "evil.example", "Forwarded": "for=1"}); code != 200 {
		t.Errorf("forwarded headers: %d", code)
	}
	// F-7: the server name in another case selects the Brain leaf and is served
	upperTC := issued.TLSClientConfig()
	upperTC.ServerName = "BRAIN.odys.test"
	upper := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: upperTC,
		DialContext: client.Transport.(*http.Transport).DialContext}}
	if resp, err := upper.Get("https://BRAIN.odys.test:" + port + "/api/v1/meta"); err != nil || resp.StatusCode != 200 {
		t.Errorf("upper-case server name: %v %v", resp, err)
	} else {
		resp.Body.Close()
	}
	// no name, unknown name: the handshake ends
	for _, host := range []string{"other.odys.test", "127.0.0.1"} {
		if code, b := do(host, "/", "", nil); code != 0 || !strings.Contains(b, "tls") {
			t.Errorf("%s: %d %q, want a failed handshake", host, code, b)
		}
	}
	// the gate is outermost: past the deadline the front relays the constant 503 for every route
	w.clock.advance(8 * 24 * time.Hour)
	for _, path := range []string{"/", "/assets/app-1.js", "/api/v1/meta", "/api/v1/brain/episodes"} {
		if code, b := do(brain, path, "", nil); code != 503 || !strings.Contains(b, "release_not_valid") {
			t.Errorf("%s past the deadline: %d %q", path, code, b)
		}
	}
}

// TestBrainReleaseRefusesUnpinnedProxyOrigin: the front's port is part of
// the pinned Brain origin.
func TestBrainReleaseRefusesUnpinnedProxyOrigin(t *testing.T) {
	w := testWorld(t)
	w.rel.Origins = release.Origins{Brain: "https://brain.odys.test:8443", Evaluator: "https://eval.odys.test:8443"}
	w.dep.Origins = w.rel.Origins
	w.install()
	_, err := w.prepare(func(c *Config) { c.ExternalOrigin = "https://brain.odys.test:9443" })
	wantRefused(t, "other port", err, "is not the deployment's Brain origin")
	if _, err := w.prepare(func(c *Config) { c.ExternalOrigin = "https://brain.odys.test:8443" }); err != nil {
		t.Errorf("the pinned origin refused: %v", err)
	}
}
