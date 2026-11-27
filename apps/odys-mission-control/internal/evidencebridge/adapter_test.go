package evidencebridge

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	episode  = "ep-0123456789abcdefabcd"
	sha      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	brainSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// fixture answers the Brain routes with the ODYS envelope (api/openapi.yaml):
// REPLAY planes from a SEALED_ARCHIVE source, topology DERIVED, the summary
// carrying the BrainView origin. mutate edits one route's envelope. It fails
// the test if anything but a credential-free GET of a Brain route arrives.
type fixture struct {
	t      *testing.T
	state  string
	mutate func(plane string, body map[string]any)
	mu     sync.Mutex
	calls  int
	seen   []http.Header
	status int // non-zero: answer every route with this status and no envelope
}

func (f *fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls++
	f.seen = append(f.seen, r.Header.Clone())
	f.mu.Unlock()
	if strings.Contains(r.URL.Path, "evaluator") || r.Method != http.MethodGet || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Proxy-Authorization") != "" {
		f.t.Errorf("a private route, a non-read or a credentialed request reached the Brain fixture: %s %s %v", r.Method, r.URL, r.Header)
		http.Error(w, "denied", http.StatusForbidden)

		return
	}
	if f.status != 0 {
		if f.status == http.StatusFound {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(`{"error":"x"}`))

		return
	}
	plane := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	source := map[string]any{"kind": "SEALED_ARCHIVE", "schema": "odys.brain.episode.v2", "sha256": sha}
	data := map[string]any{"total": 0}
	switch plane {
	case "summary":
		data = map[string]any{"episode_id": episode, "origin": map[string]any{"kind": "SEALED_ARCHIVE", "brainview_schema": "arena.brainview.v1", "brainview_sha256": brainSHA}}
	case "topology":
		source["kind"], source["derivation"] = "DERIVED", "span-derived topology"
	case "logs":
		data = map[string]any{"records": []any{}, "total": 0}
	case "spans":
		data = map[string]any{"spans": []any{}, "total": 0}
	}
	body := map[string]any{"api_version": "odys.api.v1", "state": f.state, "source": source, "data": data}
	if f.mutate != nil {
		f.mutate(plane, body)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fixture) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.calls
}

func serve(t *testing.T, state string, mutate func(string, map[string]any)) (*httptest.Server, *fixture) {
	t.Helper()
	f := &fixture{t: t, state: state, mutate: mutate}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)

	return s, f
}

func synthetic(plane string, b map[string]any) {
	if plane != "topology" {
		b["source"].(map[string]any)["kind"] = "SYNTHETIC_FIXTURE"
	}
	if plane == "summary" {
		b["data"].(map[string]any)["origin"].(map[string]any)["kind"] = "SYNTHETIC_FIXTURE"
	}
}

func TestReadRealRouteContract(t *testing.T) {
	s, f := serve(t, "REPLAY", nil)
	out, err := (Adapter{Origin: s.URL, EpisodeSHA256: sha}).Read(context.Background(), episode)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != ScientificReplay || out.Schema != Schema || out.BrainViewSHA256 != brainSHA || out.EpisodeID != episode || out.Source.SHA256 != sha || f.count() != 5 {
		t.Fatalf("snapshot %+v requests=%d", out, f.count())
	}
	if !strings.Contains(string(out.Logs), `"records"`) || !strings.Contains(string(out.Spans), `"spans"`) || len(out.Topology) == 0 || len(out.Metrics) == 0 {
		t.Fatal("a plane is missing")
	}
	for _, h := range f.seen {
		if h.Get("Accept") != "application/json" || h.Get("Accept-Encoding") != "" {
			t.Errorf("request headers %v: want Accept application/json and no Accept-Encoding (no transparent compression)", h)
		}
	}
	// what the adapter emits is its own record: one state word of the three, never the server's REPLAY/SYNTHETIC
	b, _ := json.Marshal(out)
	if !strings.Contains(string(b), `"state":"SCIENTIFIC_REPLAY"`) || strings.Contains(string(b), `"state":"REPLAY"`) {
		t.Errorf("emitted %s", b)
	}
}

func TestFailClosed(t *testing.T) {
	refuseLogs := func(set func(map[string]any)) func(string, map[string]any) {
		return func(p string, b map[string]any) {
			if p == "logs" {
				set(b)
			}
		}
	}
	cases := []struct {
		name   string
		state  string
		mutate func(string, map[string]any)
		sim    bool
		want   string
	}{
		{"unavailable", "UNAVAILABLE", func(p string, b map[string]any) { b["reason_code"] = "RESOURCE_LIMIT" }, false, "UNAVAILABLE (RESOURCE_LIMIT"},
		{"not implemented", "NOT_IMPLEMENTED", func(p string, b map[string]any) { b["contract_ref"] = "odys.decision.v1" }, false, "NOT_IMPLEMENTED (unknown contract odys.decision.v1"},
		{"live not verified", "LIVE_NOT_VERIFIED", nil, false, "LIVE_NOT_VERIFIED"},
		{"unknown state", "REPLAYED", nil, false, "REPLAYED"},
		{"mismatched sha", "REPLAY", refuseLogs(func(b map[string]any) { b["source"].(map[string]any)["sha256"] = brainSHA }), false, "not the approved sealed record"},
		{"other schema", "REPLAY", refuseLogs(func(b map[string]any) { b["source"].(map[string]any)["schema"] = "odys.brain.episode.v1" }), false, "not the approved sealed record"},
		{"other api version", "REPLAY", refuseLogs(func(b map[string]any) { b["api_version"] = "odys.api.v2" }), false, "api_version"},
		{"null data", "REPLAY", refuseLogs(func(b map[string]any) { b["data"] = nil }), false, "no data"},
		{"synthetic masquerade", "REPLAY", func(p string, b map[string]any) {
			if p == "summary" {
				b["data"].(map[string]any)["origin"].(map[string]any)["kind"] = "SYNTHETIC_FIXTURE"
			}
		}, false, "BrainView origin"},
		{"other episode in the summary", "REPLAY", func(p string, b map[string]any) {
			if p == "summary" {
				b["data"].(map[string]any)["episode_id"] = "ep-ffffffffffffffffffff"
			}
		}, false, "does not name this episode"},
		{"synthetic not authorized", "SYNTHETIC", synthetic, false, "simulation is not allowed"},
		{"inconsistent plane kind", "REPLAY", func(p string, b map[string]any) {
			if p == "metrics" {
				b["source"].(map[string]any)["kind"] = "SYNTHETIC_FIXTURE"
			}
		}, false, "does not fit state"},
		{"committed record as a plane", "REPLAY", refuseLogs(func(b map[string]any) { b["source"].(map[string]any)["kind"] = "COMMITTED_RECORD" }), false, "does not fit state"},
		{"derived provenance missing", "REPLAY", func(p string, b map[string]any) {
			if p == "topology" {
				delete(b["source"].(map[string]any), "derivation")
			}
		}, false, "DERIVED provenance"},
		{"topology not derived", "REPLAY", func(p string, b map[string]any) {
			if p == "topology" {
				b["source"].(map[string]any)["kind"] = "SEALED_ARCHIVE"
			}
		}, false, "DERIVED provenance"},
		{"mixed states", "REPLAY", func(p string, b map[string]any) {
			if p == "spans" {
				b["state"] = "SYNTHETIC"
				synthetic(p, b)
			}
		}, true, "mixed states"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := serve(t, tc.state, tc.mutate)
			_, err := (Adapter{Origin: s.URL, EpisodeSHA256: sha, AllowSimulation: tc.sim}).Read(context.Background(), episode)
			if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v, want ErrRefused mentioning %q", err, tc.want)
			}
		})
	}
}

// TestTransportRefusals: a redirect, a non-200, a non-JSON answer, a second
// JSON value and an oversized body are refused; nothing is followed.
func TestTransportRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		want   string
	}{"redirect": {http.StatusFound, "redirect"}, "not found": {http.StatusNotFound, "answered 404"}, "server error": {http.StatusInternalServerError, "answered 500"}} {
		f := &fixture{t: t, state: "REPLAY", status: tc.status}
		s := httptest.NewServer(f)
		t.Cleanup(s.Close)
		_, err := (Adapter{Origin: s.URL, EpisodeSHA256: sha}).Read(context.Background(), episode)
		if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want ErrRefused mentioning %q", name, err, tc.want)
		}
		if f.count() != 1 {
			t.Errorf("%s: %d requests, want 1 (nothing followed or retried)", name, f.count())
		}
	}
	for name, h := range map[string]http.HandlerFunc{
		"text": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"api_version":"odys.api.v1"}`)) },
		"two values": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"api_version":"odys.api.v1","state":"REPLAY"} {}`))
		},
		"oversized": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"api_version":"odys.api.v1","state":"REPLAY","data":"`))
			_, _ = w.Write([]byte(strings.Repeat("x", MaxBodyBytes)))
			_, _ = w.Write([]byte(`"}`))
		},
	} {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		if _, err := (Adapter{Origin: s.URL, EpisodeSHA256: sha}).Read(context.Background(), episode); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v, want ErrRefused", name, err)
		}
	}
}

func TestSimulationExplicitlyMarked(t *testing.T) {
	s, f := serve(t, "SYNTHETIC", synthetic)
	out, err := (Adapter{Origin: s.URL, EpisodeSHA256: sha, AllowSimulation: true}).Read(context.Background(), episode)
	if err != nil || out.State != Simulation || f.count() != 5 || out.Source.Kind != "SYNTHETIC_FIXTURE" {
		t.Fatalf("simulation must stay labelled: state=%s source=%+v err=%v calls=%d", out.State, out.Source, err, f.count())
	}
	// synthetic planes under a REPLAY state word are not a replay
	s2, _ := serve(t, "REPLAY", synthetic)
	if _, err := (Adapter{Origin: s2.URL, EpisodeSHA256: sha, AllowSimulation: true}).Read(context.Background(), episode); !errors.Is(err, ErrRefused) {
		t.Fatalf("synthetic fixture planes labelled REPLAY accepted: %v", err)
	}
}

func TestRejectsRemoteAndUnpinnedOrigins(t *testing.T) {
	for _, u := range []string{"https://evil.example:443", "http://localhost:8080", "http://10.0.0.1:8000", "http://127.0.0.1:8000/extra", "http://127.0.0.1:8000?x=1",
		"http://127.0.0.1:8000#f", "https://brain.odys.test", "https://Brain.odys.test:8443", "http://brain.odys.test:8443", "https://brain.odys.example:8443",
		"https://user@brain.odys.test:8443", "ftp://127.0.0.1:21", "https://127.0.0.1:0", "https://127.0.0.1:08443", "brain.odys.test:8443", ""} {
		t.Run(u, func(t *testing.T) {
			_, err := (Adapter{Origin: u, EpisodeSHA256: sha}).Read(context.Background(), episode)
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("%q accepted: %v", u, err)
			}
		})
	}
	for _, u := range []string{"https://brain.odys.test:8443", "https://eval-1.odys.test:443", "http://127.0.0.2:8740", "https://127.0.0.1:8443", "http://[::1]:8740"} {
		if _, err := validOrigin(u); err != nil {
			t.Errorf("%q refused: %v", u, err)
		}
	}
	// an https origin without the disposable authority's roots is refused before any request
	if _, err := (Adapter{Origin: "https://brain.odys.test:8443", EpisodeSHA256: sha}).Read(context.Background(), episode); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "RootCAs") {
		t.Errorf("https without roots: %v", err)
	}
	for _, id := range []string{"../../evaluator", "ep-synthetic", "not-episode", "EP-0123456789ABCDEFABCD", episode + "/x", ""} {
		if _, err := (Adapter{Origin: "http://127.0.0.1:12345", EpisodeSHA256: sha}).Read(context.Background(), id); !errors.Is(err, ErrRefused) {
			t.Errorf("episode id %q accepted: %v", id, err)
		}
	}
}

func TestZeroRequestsWhenSourceDigestMissing(t *testing.T) {
	s, f := serve(t, "REPLAY", nil)
	for _, d := range []string{"", "abc", strings.ToUpper(sha), sha + "0"} {
		_, err := (Adapter{Origin: s.URL, EpisodeSHA256: d}).Read(context.Background(), episode)
		if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "approved sealed source digest") {
			t.Errorf("digest %q: %v", d, err)
		}
	}
	if f.count() != 0 {
		t.Fatalf("%d requests were sent without an approved digest", f.count())
	}
}

// TestOwnTransportNeverUsesTheEnvironmentProxy: the transport is the
// adapter's own, with no proxy function, no transparent compression and no
// HTTP/2; and, behaviourally, a .test https origin is reached directly even
// when the environment names a proxy (which would otherwise carry every
// request for a non-loopback name).
func TestOwnTransportNeverUsesTheEnvironmentProxy(t *testing.T) {
	tr := (Adapter{}).transport()
	if tr.Proxy != nil || !tr.DisableCompression || tr.ForceAttemptHTTP2 || tr.TLSNextProto == nil || len(tr.TLSNextProto) != 0 || tr.TLSClientConfig.MinVersion != tls.VersionTLS13 {
		t.Fatalf("transport %+v", tr)
	}
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	t.Setenv("NO_PROXY", "")
	// a TLS fixture for brain.odys.test (a disposable authority made for this test only, in memory)
	pool, cert := leafFor(t, "brain.odys.test")
	f := &fixture{t: t, state: "REPLAY"}
	s := httptest.NewUnstartedServer(f)
	s.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
	s.StartTLS()
	t.Cleanup(s.Close)
	_, port, _ := net.SplitHostPort(s.Listener.Addr().String())
	a := Adapter{Origin: "https://brain.odys.test:" + port, EpisodeSHA256: sha, RootCAs: pool,
		dial: func(ctx context.Context, network, _ string) (net.Conn, error) { // the name resolves to the fixture, as /etc/hosts would
			return (&net.Dialer{}).DialContext(ctx, network, s.Listener.Addr().String())
		}}
	out, err := a.Read(context.Background(), episode)
	if err != nil || out.State != ScientificReplay {
		t.Fatalf("through the environment proxy setting: %v (want a direct read)", err)
	}
	// without the roots, the name is not trusted: no plane is accepted
	a.RootCAs = x509.NewCertPool()
	if _, err := a.Read(context.Background(), episode); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("untrusted authority accepted: %v", err)
	}
}

// leafFor issues, in memory, a disposable authority and a leaf for host.
func leafFor(t *testing.T, host string) (*x509.CertPool, tls.Certificate) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "evidencebridge test authority"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)

	return pool, tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
