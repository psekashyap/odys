package localtls

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A recorder is a plain-HTTP backend that keeps what it received.
type recorder struct {
	name string
	mu   sync.Mutex
	got  []recorded
}

type recorded struct {
	Method, Host, Path, Query, Body string
	Header                          http.Header
	TLS                             bool
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.got = append(r.got, recorded{req.Method, req.Host, req.URL.Path, req.URL.RawQuery, string(body), req.Header.Clone(), req.TLS != nil})
	r.mu.Unlock()
	switch {
	case req.URL.Path == "/set-cookie":
		w.Header().Add("Set-Cookie", "__Host-odys_session=tok; Path=/; Secure; HttpOnly; SameSite=Strict")
		w.WriteHeader(http.StatusNoContent)
	case req.URL.Path == "/gzip":
		// an already-compressed body with its encoding declared: the front must relay header and bytes untouched
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write([]byte("compressed-marker-" + r.name))
		_ = zw.Close()
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
		_, _ = w.Write(buf.Bytes())
	case strings.HasPrefix(req.URL.Path, "/status/"):
		n, _ := strconv.Atoi(strings.TrimPrefix(req.URL.Path, "/status/"))
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(n)
		_, _ = io.WriteString(w, `{"error":"from-backend-`+strconv.Itoa(n)+`"}`)
	default:
		w.Header().Set("X-Backend", r.name)
		_, _ = io.WriteString(w, "marker-"+r.name)
	}
}

func (r *recorder) last(t *testing.T) recorded {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.got) == 0 {
		t.Fatal("backend " + r.name + " saw no request")
	}

	return r.got[len(r.got)-1]
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.got)
}

// A front is a running proxy over two recording backends.
type front struct {
	ln       net.Listener
	port     string
	issued   *Issued
	brain    *recorder
	eval     *recorder
	now      atomic.Pointer[time.Time]
	srv      *http.Server
	brainURL string
	evalURL  string
}

func startFront(t *testing.T, mod func(*Config)) *front {
	t.Helper()
	f := &front{brain: &recorder{name: "brain"}, eval: &recorder{name: "eval"}}
	bs, es := httptest.NewServer(f.brain), httptest.NewServer(f.eval)
	t.Cleanup(bs.Close)
	t.Cleanup(es.Close)
	f.brainURL, f.evalURL = bs.URL, es.URL
	ln, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.ln, f.port = ln, Port(ln)
	f.issued = issue(t, IssueOptions{})
	n := time.Now()
	f.now.Store(&n)
	c := Config{Routes: []Route{route(t, "brain.odys.test="+bs.URL), route(t, "eval.odys.test="+es.URL)},
		Certificates: f.issued.Certificates(), ListenPort: f.port, Now: func() time.Time { return *f.now.Load() }}
	if mod != nil {
		mod(&c)
	}
	h, err := Handler(c)
	if err != nil {
		t.Fatal(err)
	}
	tc, err := TLSConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	f.srv = NewServer(h, tc, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, f.srv, ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})

	return f
}

// client talks to the front with the given roots, whatever hostname the URL
// names (the dialer always reaches the listener, like /etc/hosts would).
func (f *front) client(pool *x509.CertPool, mod func(*tls.Config)) *http.Client {
	tc := &tls.Config{RootCAs: pool}
	if mod != nil {
		mod(tc)
	}

	// every client is bounded (F-11): a hang fails the test instead of stalling the gate; DisableCompression keeps
	// the test client from adding an Accept-Encoding of its own, so what the backend sees is what the test sent
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: tc, ForceAttemptHTTP2: false, DisableCompression: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, f.ln.Addr().String())
		}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (f *front) url(host, path string) string { return "https://" + host + ":" + f.port + path }

type reply struct {
	status int
	body   string
	header http.Header
	tls    *tls.ConnectionState
	proto  int
}

func do(t *testing.T, c *http.Client, req *http.Request) (reply, error) {
	t.Helper()
	resp, err := c.Do(req)
	if err != nil {
		return reply{}, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)

	return reply{resp.StatusCode, string(b), resp.Header, resp.TLS, resp.ProtoMajor}, nil
}

func get(t *testing.T, c *http.Client, u string, hdr map[string]string) (reply, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // F-11
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}

	return do(t, c, req)
}

func TestFrontRoutesByNameAndPreservesHost(t *testing.T) {
	f := startFront(t, nil)
	c := f.client(f.issued.Pool(), nil)
	for host, rec := range map[string]*recorder{"brain.odys.test": f.brain, "eval.odys.test": f.eval} {
		r, err := get(t, c, f.url(host, "/api/v1/meta?x=1&y=2"), nil)
		if err != nil {
			t.Fatal(err)
		}
		if r.status != 200 || r.body != "marker-"+rec.name || r.header.Get("X-Backend") != rec.name {
			t.Errorf("%s: %d %q %v", host, r.status, r.body, r.header)
		}
		got := rec.last(t)
		if got.Host != host+":"+f.port {
			t.Errorf("%s: backend saw Host %q, want the browser's %q (no rewrite to the backend address)", host, got.Host, host+":"+f.port)
		}
		if got.Path != "/api/v1/meta" || got.Query != "x=1&y=2" || got.TLS || got.Method != http.MethodGet {
			t.Errorf("%s: backend saw %+v", host, got)
		}
		if r.tls == nil || r.tls.Version != tls.VersionTLS13 || r.proto != 1 || (r.tls.NegotiatedProtocol != "" && r.tls.NegotiatedProtocol != "http/1.1") {
			t.Errorf("%s: tls %+v proto %d", host, r.tls, r.proto)
		}
		if r.tls.PeerCertificates[0].DNSNames[0] != host {
			t.Errorf("%s: served certificate for %v", host, r.tls.PeerCertificates[0].DNSNames)
		}
	}
	// the name in another case is the same name; the pinned port stays required (the port-free form belongs to 443 only)
	if r, err := get(t, c, f.url("eval.odys.test", "/"), map[string]string{"Host": "EVAL.odys.test:" + f.port}); err != nil || r.status != 200 {
		t.Errorf("Host in another case: %v %v", r.status, err)
	}
	// F-7: the server name in another case (SNI "EVAL.odys.test") selects the eval leaf and is served, with the Host in
	// either case; the backend sees the Host the client sent
	upper := f.client(f.issued.Pool(), func(c *tls.Config) { c.ServerName = "EVAL.odys.test" })
	for _, h := range []string{"EVAL.odys.test:" + f.port, "eval.odys.test:" + f.port} {
		r, err := get(t, upper, f.url("EVAL.odys.test", "/upper"), map[string]string{"Host": h})
		if err != nil || r.status != 200 || r.body != "marker-eval" || r.tls.PeerCertificates[0].DNSNames[0] != "eval.odys.test" {
			t.Errorf("upper-case SNI with Host %q: %v %q %v", h, r.status, r.body, err)
			continue
		}
		if got := f.eval.last(t); got.Host != h {
			t.Errorf("upper-case SNI: backend saw Host %q, want %q", got.Host, h)
		}
	}
	if r, err := get(t, upper, f.url("EVAL.odys.test", "/"), map[string]string{"Host": "brain.odys.test:" + f.port}); err != nil || r.status != 421 {
		t.Errorf("upper-case SNI with the Brain Host: %v %v, want 421", r.status, err)
	}
	for _, h := range []string{"eval.odys.test", "Eval.Odys.Test"} {
		if r, err := get(t, c, f.url("eval.odys.test", "/"), map[string]string{"Host": h}); err != nil || r.status != 421 {
			t.Errorf("Host %q without the pinned port %s: %v %v, want 421", h, f.port, r.status, err)
		}
	}
	if f.brain.count() != 1 {
		t.Errorf("the brain backend saw %d requests, want 1", f.brain.count())
	}
}

func TestFrontStripsForwardingAndAddsNone(t *testing.T) {
	f := startFront(t, nil)
	c := f.client(f.issued.Pool(), nil)
	sent := map[string]string{"Forwarded": "for=203.0.113.9", "X-Forwarded-For": "203.0.113.9", "X-Forwarded-Host": "evil.example",
		"X-Forwarded-Proto": "http", "X-Forwarded-Port": "80", "X-Forwarded-Prefix": "/x", "X-Real-IP": "203.0.113.9", "Via": "1.1 x",
		"True-Client-IP": "203.0.113.9", "X-Client-IP": "203.0.113.9", "Proxy-Authorization": "Basic x",
		// what must pass through
		"Cookie": "__Host-odys_session=abc", "Authorization": "Bearer abc", "Origin": "https://eval.odys.test:" + f.port,
		"Sec-Fetch-Site": "same-origin", "X-Odys-Custom": "kept"}
	r, err := get(t, c, f.url("eval.odys.test", "/"), sent)
	if err != nil || r.status != 200 {
		t.Fatalf("%v %v", r.status, err)
	}
	got := f.eval.last(t).Header
	for k := range got {
		if strings.HasPrefix(strings.ToLower(k), "x-forwarded-") {
			t.Errorf("backend saw %s", k)
		}
	}
	for _, k := range []string{"Forwarded", "X-Real-Ip", "Via", "True-Client-Ip", "X-Client-Ip", "Proxy-Authorization", "X-Forwarded-For"} {
		if _, ok := got[http.CanonicalHeaderKey(k)]; ok {
			t.Errorf("backend saw %s: %v", k, got.Values(k))
		}
	}
	for _, k := range []string{"Cookie", "Authorization", "Origin", "Sec-Fetch-Site", "X-Odys-Custom"} {
		if got.Get(k) != sent[k] {
			t.Errorf("backend saw %s=%q, want %q", k, got.Get(k), sent[k])
		}
	}
}

func TestFrontPassesBodiesAndResponsesThrough(t *testing.T) {
	f := startFront(t, nil)
	c := f.client(f.issued.Pool(), nil)
	req, _ := http.NewRequest(http.MethodPost, f.url("eval.odys.test", "/api/v1/auth/session"), strings.NewReader(`{"token":"abc"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://eval.odys.test:"+f.port)
	if r, err := do(t, c, req); err != nil || r.status != 200 {
		t.Fatalf("%v %v", r.status, err)
	}
	if got := f.eval.last(t); got.Method != http.MethodPost || got.Body != `{"token":"abc"}` || got.Header.Get("Content-Type") != "application/json" {
		t.Errorf("backend saw %+v", got)
	}
	r, err := get(t, c, f.url("eval.odys.test", "/set-cookie"), nil)
	if err != nil || r.status != 204 || r.header.Get("Set-Cookie") != "__Host-odys_session=tok; Path=/; Secure; HttpOnly; SameSite=Strict" {
		t.Errorf("set-cookie passthrough: %v %v %v", r.status, r.header, err)
	}
	for _, st := range []int{400, 421, 503} {
		r, err := get(t, c, f.url("brain.odys.test", "/status/"+strconv.Itoa(st)), nil)
		if err != nil || r.status != st || r.body != `{"error":"from-backend-`+strconv.Itoa(st)+`"}` || r.header.Get("Cache-Control") != "no-store" {
			t.Errorf("status %d passthrough: %v %q %v", st, r.status, r.body, err)
		}
	}
}

// TestFrontNeverTouchesCompression (F-6): the front asks the backend for no
// encoding the client did not ask for, relays the client's Accept-Encoding
// verbatim, and passes an encoded body back with its Content-Encoding and
// Content-Length intact instead of decoding it.
func TestFrontNeverTouchesCompression(t *testing.T) {
	f := startFront(t, nil)
	c := f.client(f.issued.Pool(), nil)
	if r, err := get(t, c, f.url("eval.odys.test", "/plain"), nil); err != nil || r.status != 200 {
		t.Fatalf("%v %v", r.status, err)
	}
	if got := f.eval.last(t).Header.Values("Accept-Encoding"); len(got) != 0 {
		t.Errorf("the client sent no Accept-Encoding; the backend saw %q", got)
	}
	if r, err := get(t, c, f.url("eval.odys.test", "/plain"), map[string]string{"Accept-Encoding": "identity"}); err != nil || r.status != 200 {
		t.Fatalf("%v %v", r.status, err)
	}
	if got := f.eval.last(t).Header.Values("Accept-Encoding"); len(got) != 1 || got[0] != "identity" {
		t.Errorf("the client sent Accept-Encoding: identity; the backend saw %q", got)
	}
	r, err := get(t, c, f.url("eval.odys.test", "/gzip"), nil)
	if err != nil || r.status != 200 {
		t.Fatalf("%v %v", r.status, err)
	}
	var want bytes.Buffer
	zw := gzip.NewWriter(&want)
	_, _ = zw.Write([]byte("compressed-marker-eval"))
	_ = zw.Close()
	if r.header.Get("Content-Encoding") != "gzip" || r.header.Get("Content-Length") != strconv.Itoa(want.Len()) || r.body != want.String() {
		t.Errorf("encoded body through the front: Content-Encoding %q Content-Length %q body %d bytes (want gzip, %d, the exact bytes)",
			r.header.Get("Content-Encoding"), r.header.Get("Content-Length"), len(r.body), want.Len())
	}
}

func TestFrontRefusesHostNotMatchingTheConnection(t *testing.T) {
	f := startFront(t, nil)
	c := f.client(f.issued.Pool(), nil)
	before := f.brain.count() + f.eval.count()
	for _, h := range []string{"brain.odys.test:" + f.port, "127.0.0.1:" + f.port, "eval.odys.test:1", "eval.odys.test:443", "eval.odys.test", "eval.odys.test.", "eval.odys.test.:" + f.port,
		"[::1]:" + f.port, "eval.odys.test:", "evil.example", "eval.odys.test:" + f.port + "/x", "eval.odys.test@" + f.port} {
		r, err := get(t, c, f.url("eval.odys.test", "/api/v1/meta"), map[string]string{"Host": h})
		if err != nil {
			t.Errorf("Host %q: %v", h, err)
			continue
		}
		if r.status != 421 || r.body != `{"error":"misdirected_host","via":"odys-local-tls-proxy"}`+"\n" || r.header.Get("Cache-Control") != "no-store" {
			t.Errorf("Host %q on an eval.odys.test connection: %d %q", h, r.status, r.body)
		}
	}
	if f.brain.count()+f.eval.count() != before {
		t.Error("a refused Host reached a backend")
	}
}

// handshakeFailed reports a TLS handshake that ended without a response
// (the exact alert is the implementation's; Go names it, but only the
// failure itself is required).
func handshakeFailed(err error) bool {
	return err != nil && strings.Contains(err.Error(), "tls")
}

func TestFrontRefusesUnknownNamesAtTheHandshake(t *testing.T) {
	f := startFront(t, nil)
	c := f.client(f.issued.Pool(), nil)
	// a probe that verifies nothing: it distinguishes "no certificate offered" (handshake fails) from "a certificate
	// for another name offered" (a verifying client would also fail, for the wrong reason). It is a test instrument
	// against the front, never a client configuration.
	probe := f.client(nil, func(c *tls.Config) { c.InsecureSkipVerify = true })
	for _, u := range []string{f.url("other.odys.test", "/"), f.url("127.0.0.1", "/")} {
		if _, err := get(t, c, u, nil); !handshakeFailed(err) {
			t.Errorf("%s: %v, want a failed handshake (no certificate for the name)", u, err)
		}
		if r, err := get(t, probe, u, nil); err == nil {
			t.Errorf("%s: a certificate was offered for an unknown name (served %d %q)", u, r.status, r.body)
		}
	}
	if f.brain.count()+f.eval.count() != 0 {
		t.Error("an unknown name reached a backend")
	}
}

// TestHostAgrees pins the Host rule: the server name at the listener's port
// exactly; the port-free canonical form only when that port is 443.
func TestHostAgrees(t *testing.T) {
	for _, tc := range []struct {
		host, sni, port string
		want            bool
	}{
		{"eval.odys.test:8443", "eval.odys.test", "8443", true},
		{"EVAL.odys.test:8443", "eval.odys.test", "8443", true},
		{"eval.odys.test", "eval.odys.test", "8443", false},
		{"eval.odys.test:443", "eval.odys.test", "8443", false},
		{"eval.odys.test:8444", "eval.odys.test", "8443", false},
		{"brain.odys.test:8443", "eval.odys.test", "8443", false},
		{"eval.odys.test", "eval.odys.test", "443", true},
		{"eval.odys.test:443", "eval.odys.test", "443", true},
		{"eval.odys.test:8443", "eval.odys.test", "443", false},
		{"eval.odys.test.", "eval.odys.test", "443", false},
		{"eval.odys.test:", "eval.odys.test", "443", false},
		{"[::1]:443", "eval.odys.test", "443", false},
		{"", "eval.odys.test", "443", false},
	} {
		if got := hostAgrees(tc.host, tc.sni, tc.port); got != tc.want {
			t.Errorf("hostAgrees(%q, %q, %q) = %v, want %v", tc.host, tc.sni, tc.port, got, tc.want)
		}
	}
}

func TestFrontRefusesUpgrades(t *testing.T) {
	f := startFront(t, nil)
	c := f.client(f.issued.Pool(), nil)
	for _, hdr := range []map[string]string{
		{"Connection": "Upgrade", "Upgrade": "websocket"},
		{"Connection": "keep-alive, upgrade", "Upgrade": "h2c"},
		{"Upgrade": "websocket"},
		{"Connection": "UPGRADE"},
	} {
		r, err := get(t, c, f.url("eval.odys.test", "/"), hdr)
		if err != nil || r.status != 400 || !strings.Contains(r.body, "upgrade_not_supported") {
			t.Errorf("%v: %v %q %v", hdr, r.status, r.body, err)
		}
	}
	req, _ := http.NewRequest(http.MethodConnect, f.url("eval.odys.test", "/"), nil)
	if r, err := do(t, c, req); err != nil || r.status != 400 {
		t.Errorf("CONNECT: %v %v", r.status, err)
	}
	if f.eval.count() != 0 {
		t.Error("an upgrade reached the backend")
	}
}

func TestFrontProtocolFloor(t *testing.T) {
	f := startFront(t, nil)
	old := f.client(f.issued.Pool(), func(c *tls.Config) { c.MaxVersion = tls.VersionTLS12 })
	if _, err := get(t, old, f.url("eval.odys.test", "/"), nil); err == nil || !strings.Contains(err.Error(), "protocol version") {
		t.Errorf("TLS 1.2 client: %v, want a protocol version refusal", err)
	}
	h2 := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil, ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{RootCAs: f.issued.Pool(), NextProtos: []string{"h2", "http/1.1"}},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, f.ln.Addr().String())
		}}}
	r, err := get(t, h2, f.url("eval.odys.test", "/"), nil)
	if err != nil || r.status != 200 || r.proto != 1 || r.tls.NegotiatedProtocol != "http/1.1" {
		t.Errorf("h2 offered: %v proto %d negotiated %q %v", r.status, r.proto, r.tls.NegotiatedProtocol, err)
	}
	if f.srv.ReadHeaderTimeout != 5*time.Second || f.srv.MaxHeaderBytes != 16<<10 || len(f.srv.TLSNextProto) != 0 || !f.srv.DisableGeneralOptionsHandler {
		t.Errorf("server limits %+v", f.srv)
	}
	// a plain-HTTP client on the TLS port is answered by the TLS server's own 400 and reaches no backend
	before := f.eval.count() + f.brain.count()
	plain := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	resp, err := plain.Get("http://" + f.ln.Addr().String() + "/api/v1/meta")
	if err != nil || resp.StatusCode != 400 {
		t.Errorf("plain http to the TLS port: %v %v", resp, err)
	}
	// an oversized header is refused by the server (the limit is 16 KiB plus net/http's 4 KiB of slack)
	big := f.client(f.issued.Pool(), nil)
	if r, err := get(t, big, f.url("eval.odys.test", "/"), map[string]string{"X-Big": strings.Repeat("a", 24<<10)}); err == nil && r.status != 431 {
		t.Errorf("24 KiB header: %d", r.status)
	}
	if f.eval.count()+f.brain.count() != before {
		t.Error("a plain or oversized request reached a backend")
	}
}

func TestFrontCertificateValidationIsLive(t *testing.T) {
	f := startFront(t, nil)
	var uae x509.UnknownAuthorityError
	if _, err := get(t, f.client(x509.NewCertPool(), nil), f.url("eval.odys.test", "/"), nil); !errors.As(err, &uae) {
		t.Errorf("empty roots: %v, want an unknown authority error", err)
	}
	// the client's hostname check is exercised by the leaf tests (a leaf never verifies for another name); here the
	// front must serve exactly the leaf of the name asked for, so the check has something true to pass
	for _, h := range []string{"brain.odys.test", "eval.odys.test"} {
		r, err := get(t, f.client(f.issued.Pool(), nil), f.url(h, "/"), nil)
		if err != nil || len(r.tls.VerifiedChains) != 1 || r.tls.PeerCertificates[0].DNSNames[0] != h || r.tls.PeerCertificates[0].Issuer.CommonName != CACommonName {
			t.Errorf("%s: %v %+v", h, err, r.tls)
		}
	}
	// an expired leaf is refused at the handshake, not served
	later := time.Now().Add(DefaultValidity + time.Hour)
	f.now.Store(&later)
	if _, err := get(t, f.client(f.issued.Pool(), nil), f.url("eval.odys.test", "/"), nil); !handshakeFailed(err) {
		t.Errorf("expired leaf: %v, want a failed handshake", err)
	}
}

func TestFrontBackendFailures(t *testing.T) {
	// a backend that is down answers a constant 502 from the front
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := "http://" + ln.Addr().String()
	ln.Close()
	var logged []string
	f := startFront(t, func(c *Config) {
		c.Routes[1] = route(t, "eval.odys.test="+dead)
		c.Logf = func(format string, a ...any) { logged = append(logged, fmt.Sprintf(format, a...)) }
	})
	r, err := get(t, f.client(f.issued.Pool(), nil), f.url("eval.odys.test", "/"), nil)
	if err != nil || r.status != 502 || r.body != `{"error":"backend_unavailable","via":"odys-local-tls-proxy"}`+"\n" {
		t.Errorf("dead backend: %v %q %v", r.status, r.body, err)
	}
	if len(logged) == 0 {
		t.Error("a backend failure was not logged")
	}
	// the dialer refuses a non-loopback address even if a route were forged
	if _, err := dialLoopback(context.Background(), "tcp", "10.255.255.1:9"); !errors.Is(err, ErrBackendNotLoopback) {
		t.Errorf("dialer: %v", err)
	}
	if _, err := dialLoopback(context.Background(), "tcp", "eval.odys.test:9"); !errors.Is(err, ErrBackendNotLoopback) {
		t.Errorf("dialer name: %v", err)
	}
}

func TestListenLoopbackOnly(t *testing.T) {
	for _, a := range []string{"127.0.0.1:0", "127.0.0.2:0", "[::1]:0"} {
		ln, err := Listen(a)
		if err != nil {
			if strings.Contains(a, "::1") && (strings.Contains(err.Error(), "cannot assign") || strings.Contains(err.Error(), "not supported")) {
				continue // no IPv6 loopback in this container
			}
			t.Errorf("%s: %v", a, err)
			continue
		}
		ln.Close()
	}
	for _, a := range []string{"0.0.0.0:0", ":0", "localhost:0", "10.0.0.1:0", "[::]:0", "127.0.0.1", "127.0.0.1:x", "eval.odys.test:8443", "[fe80::1%lo]:0"} {
		ln, err := Listen(a)
		if err == nil {
			ln.Close()
			t.Errorf("%s accepted", a)
			continue
		}
		if !errors.Is(err, ErrNotLoopback) {
			t.Errorf("%s: %v", a, err)
		}
	}
}

func TestConfigConsistency(t *testing.T) {
	i := issue(t, IssueOptions{})
	routes := []Route{route(t, "brain.odys.test=http://127.0.0.1:8740"), route(t, "eval.odys.test=http://127.0.0.2:8741")}
	ok := Config{Routes: routes, Certificates: i.Certificates(), ListenPort: "8443"}
	if _, err := Handler(ok); err != nil {
		t.Fatal(err)
	}
	if _, err := TLSConfig(ok); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*Config){
		"no routes":          func(c *Config) { c.Routes = nil },
		"missing cert":       func(c *Config) { delete(c.Certificates, "eval.odys.test") },
		"extra cert":         func(c *Config) { c.Certificates["other.odys.test"] = c.Certificates["eval.odys.test"] },
		"no port":            func(c *Config) { c.ListenPort = "" },
		"bad port":           func(c *Config) { c.ListenPort = "08443" },
		"expired":            func(c *Config) { c.Now = func() time.Time { return time.Now().Add(48 * time.Hour) } },
		"wrong leaf":         func(c *Config) { c.Certificates["eval.odys.test"] = c.Certificates["brain.odys.test"] },
		"non-loopback route": func(c *Config) { c.Routes[0].Backend = &url.URL{Scheme: "http", Host: "10.0.0.1:1"} },
	} {
		c := Config{Routes: append([]Route(nil), routes...), Certificates: issue(t, IssueOptions{}).Certificates(), ListenPort: "8443"}
		mod(&c)
		if _, err := Handler(c); !errors.Is(err, ErrConfig) {
			t.Errorf("Handler %s: %v, want ErrConfig", name, err)
		}
		if _, err := TLSConfig(c); !errors.Is(err, ErrConfig) {
			t.Errorf("TLSConfig %s: %v, want ErrConfig", name, err)
		}
	}
}
