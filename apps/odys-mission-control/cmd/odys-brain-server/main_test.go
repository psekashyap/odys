package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainserve"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/server"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

func open(t *testing.T, o synth.Options) http.Handler {
	t.Helper()
	store, err := brainplane.Open(testkit.Bundle(t, o), true)
	if err != nil {
		t.Fatal(err)
	}

	return Handler(store, nil, httpx.DefaultLimits, testkit.Hosts)
}

type wire struct {
	State string          `json:"state"`
	Data  json.RawMessage `json:"data"`
}

func decode(t *testing.T, b []byte) wire {
	t.Helper()
	var e wire
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatalf("decode: %v: %.200s", err, b)
	}

	return e
}

func episodes(t *testing.T, h http.Handler) []string {
	t.Helper()
	code, b := testkit.Get(t, h, "/api/v1/brain/episodes", "")
	if code != 200 {
		t.Fatalf("episodes: %d", code)
	}
	var d brainplane.EpisodeList
	if err := json.Unmarshal(decode(t, b).Data, &d); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(d.Episodes))
	for _, e := range d.Episodes {
		ids = append(ids, e.EpisodeID)
	}

	return ids
}

// TestConformance validates every Brain route response against openapi.yaml.
func TestConformance(t *testing.T) {
	h := open(t, synth.Default)
	_, meta := testkit.Get(t, h, "/api/v1/meta", "")
	testkit.ValidateSchema(t, "Meta", meta)
	_, list := testkit.Get(t, h, "/api/v1/brain/episodes", "")
	testkit.ValidateSchema(t, "EnvEpisodeList", list)
	for _, ep := range episodes(t, h) {
		base := "/api/v1/brain/episodes/" + ep
		for route, schema := range map[string]string{
			"/summary": "EnvSummary", "/topology": "EnvTopology", "/health": "EnvHealth", "/quality": "EnvQuality",
			"/metrics": "EnvSeriesPage", "/metrics?service=svc-000&name=http_requests_total": "EnvSeriesPage",
			"/logs": "EnvLogPage", "/logs?from_s=240&to_s=300&limit=50": "EnvLogPage", "/spans?limit=100": "EnvSpanPage",
			"/kubernetes": "EnvKubernetes",
		} {
			code, b := testkit.Get(t, h, base+route, "")
			if code != 200 {
				t.Fatalf("%s: %d %s", route, code, b)
			}
			testkit.ValidateSchema(t, schema, b)
		}
		var sp brainplane.SpanPage
		_, b := testkit.Get(t, h, base+"/spans?limit=1", "")
		_ = json.Unmarshal(decode(t, b).Data, &sp)
		code, tb := testkit.Get(t, h, base+"/traces/"+sp.Spans[0].TraceID, "")
		if code != 200 {
			t.Fatalf("trace: %d", code)
		}
		testkit.ValidateSchema(t, "EnvSpanPage", tb)
	}
	for _, c := range brainplane.Capabilities {
		code, b := testkit.Get(t, h, "/api/v1/brain/"+c.Route, "")
		if code != 200 || decode(t, b).State != "NOT_IMPLEMENTED" {
			t.Fatalf("capability %s: %d %s", c.Route, code, b)
		}
		testkit.ValidateSchema(t, "EnvValueFree", b)
	}
	for _, p := range []string{"/api/v1/brain/episodes/ep-00000000000000000000/summary", "/api/v1/brain/episodes/../../x/summary", "/api/v1/brain/nope"} {
		code, b := testkit.Get(t, h, p, "")
		if code != 404 {
			t.Fatalf("%s: %d", p, code)
		}
		testkit.ValidateSchema(t, "Error", b)
	}
}

// TestSyntheticIsLabeled: a synthetic bundle answers SYNTHETIC, never REPLAY.
func TestSyntheticIsLabeled(t *testing.T) {
	h := open(t, synth.Default)
	for _, ep := range episodes(t, h) {
		_, b := testkit.Get(t, h, "/api/v1/brain/episodes/"+ep+"/summary", "")
		if s := decode(t, b).State; s != "SYNTHETIC" {
			t.Fatalf("state %s", s)
		}
	}
}

// TestCanaryLeakCrawl walks every Brain route of the canary bundle and
// requires zero evaluator-only tokens in any spelling.
func TestCanaryLeakCrawl(t *testing.T) {
	h := open(t, synth.CanaryOptions)
	var corpus bytes.Buffer
	get := func(p string) []byte {
		code, b := testkit.Get(t, h, p, "")
		if code != 200 && code != 404 && code != 501 {
			t.Fatalf("%s: %d", p, code)
		}
		corpus.Write(b)
		corpus.WriteByte('\n')

		return b
	}
	get("/api/v1/meta")
	get("/api/v1/brain/episodes")
	for _, ep := range episodes(t, h) {
		base := "/api/v1/brain/episodes/" + ep
		for _, r := range []string{"/summary", "/topology", "/health", "/quality", "/metrics", "/kubernetes"} {
			get(base + r)
		}
		// the first page has no cursor; the rest follow next_cursor
		for q := "/logs"; q != ""; {
			var page brainplane.LogPage
			_ = json.Unmarshal(decode(t, get(base+q)).Data, &page)
			q = ""
			if page.NextCursor != "" {
				q = "/logs?cursor=" + page.NextCursor
			}
		}
		traces := map[string]bool{}
		for q := "/spans"; q != ""; {
			var page brainplane.SpanPage
			_ = json.Unmarshal(decode(t, get(base+q)).Data, &page)
			for _, s := range page.Spans {
				traces[s.TraceID] = true
			}
			q = ""
			if page.NextCursor != "" {
				q = "/spans?cursor=" + page.NextCursor
			}
		}
		for tr := range traces {
			get(base + "/traces/" + tr)
		}
	}
	for _, c := range brainplane.Capabilities {
		get("/api/v1/brain/" + c.Route)
	}
	for _, c := range brainplane.ODYSRoutes {
		get("/api/v1/brain/" + c.Route)
	}
	get("/api/v1/evaluator/episodes")
	get("/api/v1/operator/launch-world")
	if corpus.Len() < 1<<20 {
		t.Fatalf("crawl too small (%d bytes): the scan would prove nothing", corpus.Len())
	}
	if hits := testkit.ScanLeaks(corpus.Bytes(), synth.CanaryTokens()); len(hits) > 0 {
		t.Fatalf("evaluator-only tokens reached the Brain plane: %v", hits)
	}
	// The scan itself must work: the evaluator partition does contain them.
	ev, err := os.ReadFile(filepath.Join(testkit.Bundle(t, synth.CanaryOptions), "evaluator", "EVAL-MANIFEST.json"))
	if err != nil || len(testkit.ScanLeaks(ev, []string{synth.CanaryCaseID})) != 1 {
		t.Fatal("sentinel: the leak scanner did not find a planted token")
	}
}

// TestRouteInventory: the Brain server has no evaluator or auth surface.
func TestRouteInventory(t *testing.T) {
	h := open(t, synth.Default)
	for _, p := range []string{"/api/v1/evaluator/catalogue", "/api/v1/evaluator/episodes/ep-00000000000000000000/truth", "/api/v1/auth/whoami"} {
		code, b := testkit.Get(t, h, p, "")
		if code != 404 || !strings.Contains(string(b), `"not_found"`) {
			t.Fatalf("%s: %d %s", p, code, b)
		}
	}
	if code, _ := testkit.Do(t, h, http.MethodPost, "/api/v1/auth/session", "", []byte(`{"token":"x"}`)); code != 405 {
		t.Fatalf("auth POST on brain server: %d", code)
	}
	for _, m := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions} {
		if code, _ := testkit.Do(t, h, m, "/api/v1/brain/episodes", "", nil); code != 405 {
			t.Fatalf("%s: %d", m, code)
		}
	}
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		code, b := testkit.Do(t, h, m, "/api/v1/operator/launch-world", "", nil)
		if code != 501 || decode(t, b).State != "NOT_IMPLEMENTED" {
			t.Fatalf("operator %s: %d", m, code)
		}
	}
}

// TestBadParams: invalid query values are refused, not clamped.
func TestBadParams(t *testing.T) {
	h := open(t, synth.Default)
	ep := episodes(t, h)[0]
	for _, q := range []string{"logs?from_s=-1", "logs?to_s=99999", "logs?from_s=300&to_s=200", "logs?limit=0", "logs?limit=5000",
		"logs?cursor=abc", "logs?service=Bad_Name", "metrics?name=x%3By", "spans?limit=999999", "logs?from_s=NaN"} {
		code, b := testkit.Get(t, h, "/api/v1/brain/episodes/"+ep+"/"+q, "")
		if code != 400 {
			t.Fatalf("%s: %d %s", q, code, b)
		}
		testkit.ValidateSchema(t, "Error", b)
	}
}

// TestRefusals: the plane fails closed on every bundle defect.
func TestRefusals(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	if _, err := brainplane.Open(dir, false); !errors.Is(err, bundle.ErrSynthetic) {
		t.Fatalf("synthetic without consent: %v", err)
	}
	mutate := func(name string, f func(dir string)) {
		t.Run(name, func(t *testing.T) {
			d := testkit.Bundle(t, synth.Default)
			f(d)
			if _, err := brainplane.Open(d, true); err == nil {
				t.Fatal("opened a defective bundle")
			}
		})
	}
	firstEpisode := func(d string) string {
		m, _ := filepath.Glob(filepath.Join(d, "brain", "episodes", "*", "logs-00000.json"))
		return m[0]
	}
	mutate("tampered-episode", func(d string) {
		p := firstEpisode(d)
		b, _ := os.ReadFile(p)
		b[100] ^= 1
		_ = os.WriteFile(p, b, 0o644)
	})
	mutate("unsealed-extra-file", func(d string) {
		_ = os.WriteFile(filepath.Join(d, "brain", "episodes", "extra.json"), []byte("{}"), 0o644)
	})
	mutate("missing-file", func(d string) { _ = os.Remove(firstEpisode(d)) })
	mutate("symlink-escape", func(d string) {
		_ = os.Symlink("../evaluator/EVAL-MANIFEST.json", filepath.Join(d, "brain", "link.json"))
	})
	mutate("descriptor-mismatch", func(d string) {
		_ = os.WriteFile(filepath.Join(d, "brain", "SHA256SUMS"), []byte("x"), 0o644)
	})
	// S-1: an ambiguous descriptor is refused even when the value a
	// last-wins, case-insensitive decoder would keep is the genuine one
	rewrite := func(d, old, new string) {
		p := filepath.Join(d, "BUNDLE.json")
		b, _ := os.ReadFile(p)
		if !bytes.Contains(b, []byte(old)) {
			t.Fatalf("BUNDLE.json has no %s", old)
		}
		_ = os.WriteFile(p, bytes.Replace(b, []byte(old), []byte(new), 1), 0o644)
	}
	mutate("descriptor-duplicate-key", func(d string) {
		rewrite(d, `"synthetic": true`, `"synthetic": false, "synthetic": true`)
	})
	mutate("descriptor-case-variant-key", func(d string) {
		rewrite(d, `"synthetic": true`, `"synthetic": true, "Synthetic": true`)
	})
	mutate("descriptor-duplicate-partition-key", func(d string) {
		rewrite(d, `"brain": "`, `"brain": "x", "brain": "`)
	})
}

// TestIsolationSelfTest: the self-test passes only on a permission-denied
// evaluator partition. A readable partition, a missing one (nothing to
// prove) and any root process are refused. Real uid separation is exercised
// by scripts/isolation-test.sh.
func TestIsolationSelfTest(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	if err := server.CheckBrainIsolation(dir, nil, ""); !errors.Is(err, server.ErrIsolation) {
		t.Fatalf("readable evaluator partition was not refused: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "evaluator")); err != nil {
		t.Fatal(err)
	}
	if err := server.CheckBrainIsolation(dir, nil, ""); !errors.Is(err, server.ErrIsolation) {
		t.Fatalf("a missing evaluator partition proved isolation: %v", err)
	}
}

// TestSealedExportForcesIsolation: a SEALED_EXPORT descriptor makes the
// isolation self-test mandatory before any content is read, whatever the
// flags. The fixture is the synthetic test bundle with only its descriptor
// relabelled; it is a TEST FIXTURE that can never validate as an export.
func TestSealedExportForcesIsolation(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	p := filepath.Join(dir, "BUNDLE.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var d bundle.Descriptor
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	d.BundleKind, d.Synthetic, d.CreatedBy = bundle.KindSealedExport, false, "TEST FIXTURE, NOT EVIDENCE: "+d.CreatedBy
	if raw, err = json.Marshal(d); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		var stderr bytes.Buffer
		done <- run([]string{"--bundle", dir, "--allow-synthetic", "--addr", "127.0.0.1:0"}, &stderr)
	}()
	select {
	case err := <-done:
		if !errors.Is(err, server.ErrIsolation) {
			t.Fatalf("SEALED_EXPORT started without the isolation self-test: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("SEALED_EXPORT bundle is being served without the isolation self-test")
	}
}

// TestHostAllowlist (H-2): the Brain server answers its own origin only.
// An alias (localhost), the evaluator's host or a rebinding name gets the
// constant 421 before any API, static or error content; X-Forwarded-Host
// is never consulted.
func TestHostAllowlist(t *testing.T) {
	store, err := brainplane.Open(testkit.Bundle(t, synth.Default), true)
	if err != nil {
		t.Fatal(err)
	}
	web := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>app</html>")) })
	h := Handler(store, web, httpx.DefaultLimits, httpx.MustHostPolicy("http://127.0.0.1:8740"))
	paths := []string{"/api/v1/meta", "/", "/assets/index.js", "/api/v1/brain/episodes", "/api/v1/nope", "/api/v1/operator/launch-world"}
	for _, host := range []string{"localhost:8740", "127.0.0.2:8741", "127.0.0.2:8740", "rebind.attacker.test:8740", "evil.example"} {
		for _, p := range paths {
			r := httptest.NewRequest(http.MethodGet, p, nil)
			r.Host = host
			r.Header.Set("X-Forwarded-Host", "127.0.0.1:8740")
			code, b := testkit.Serve(h, r)
			if code != http.StatusMisdirectedRequest || !strings.Contains(string(b), "misdirected_host") || strings.Contains(string(b), "app") ||
				strings.Contains(string(b), "episode") {
				t.Errorf("Host %s %s: %d %s", host, p, code, b)
			}
		}
	}
	for _, p := range []string{"/api/v1/meta", "/", "/api/v1/brain/episodes"} {
		r := httptest.NewRequest(http.MethodGet, p, nil)
		r.Host = "127.0.0.1:8740"
		if code, b := testkit.Serve(h, r); code != 200 {
			t.Errorf("own Host %s: %d %s", p, code, b)
		}
	}
}

// TestEvaluatorSessionCookieRefused (H-2): a request that carries an
// evaluator session cookie (either name) is refused with a constant 400 and
// the value is never echoed. The names are pinned to authz's.
func TestEvaluatorSessionCookieRefused(t *testing.T) {
	sessionCookies := brainserve.SessionCookieNames()
	if strings.Join(sessionCookies, ",") != authz.CookieName+","+authz.SecureCookieName {
		t.Fatalf("sessionCookies %v drifted from authz", sessionCookies)
	}
	h := open(t, synth.Default)
	for _, name := range sessionCookies {
		for _, p := range []string{"/api/v1/meta", "/api/v1/brain/episodes"} {
			r := httptest.NewRequest(http.MethodGet, p, nil)
			r.AddCookie(&http.Cookie{Name: name, Value: "evaluator-token-value"})
			code, b := testkit.Serve(h, r)
			if code != http.StatusBadRequest || !strings.Contains(string(b), "credential_not_accepted") || strings.Contains(string(b), "evaluator-token-value") {
				t.Errorf("%s %s: %d %s", name, p, code, b)
			}
		}
	}
}

// TestNonLoopbackNeedsExternalOrigin (H-2): a non-loopback Brain server must
// be told its public origin, the only Host it will answer; a malformed
// origin is refused before the bundle is opened.
func TestNonLoopbackNeedsExternalOrigin(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	if err := run([]string{"--bundle", dir, "--allow-synthetic", "--allow-non-loopback", "--addr", "127.0.0.1:0"}, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "--external-origin") {
		t.Fatalf("non-loopback without an external origin: %v", err)
	}
	if err := run([]string{"--bundle", dir, "--allow-synthetic", "--external-origin", "https://brain.example/path", "--addr", "127.0.0.1:0"}, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "invalid origin") {
		t.Fatalf("malformed external origin: %v", err)
	}
}

// TestCredentialHeadersRefused (H-2 B-3): the Brain-safe server refuses a
// request carrying Authorization or Proxy-Authorization, in any case, or a
// session cookie in any spelling of the Cookie header, with the constant
// 400 and without echoing the value.
func TestCredentialHeadersRefused(t *testing.T) {
	h := open(t, synth.Default)
	for name, set := range map[string]func(r *http.Request){
		"Authorization":          func(r *http.Request) { r.Header.Set("Authorization", "Bearer evaluator-token-value") },
		"proxy-authorization":    func(r *http.Request) { r.Header["Proxy-Authorization"] = []string{"Basic evaluator-token-value"} },
		"upper-case cookie name": func(r *http.Request) { r.Header.Add("Cookie", "ODYS_SESSION=evaluator-token-value") },
		"cookie in second header": func(r *http.Request) {
			r.Header.Add("Cookie", "a=1")
			r.Header.Add("Cookie", "__Host-odys_session=evaluator-token-value")
		},
		"malformed cookie pair": func(r *http.Request) { r.Header.Add("Cookie", "odys_session") },
	} {
		for _, p := range []string{"/api/v1/meta", "/api/v1/brain/episodes", "/"} {
			r := httptest.NewRequest(http.MethodGet, p, nil)
			set(r)
			code, b := testkit.Serve(h, r)
			if code != http.StatusBadRequest || !strings.Contains(string(b), "credential_not_accepted") || strings.Contains(string(b), "evaluator-token-value") {
				t.Errorf("%s %s: %d %s", name, p, code, b)
			}
		}
	}
}

// TestPeerOriginWiring (H-2 B-1, B-6): through run(), on a real listener, a
// Brain server whose peer (the evaluator) would share its credential host
// is refused; a peer on another host is accepted; a malformed peer is
// refused.
func TestPeerOriginWiring(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	for _, tc := range []struct{ peer, want string }{
		{"http://127.0.0.1:8741", "share the credential host"},
		{"http://127.0.0.1", "share the credential host"},
		{"nonsense", "invalid origin"},
	} {
		err := run([]string{"--bundle", dir, "--allow-synthetic", "--addr", "127.0.0.1:0", "--peer-origin", tc.peer}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("peer %s: %v (want %q)", tc.peer, err, tc.want)
		}
	}
	// the default peer is the evaluator's default address: a Brain server on
	// the evaluator's host is refused by default
	if err := run([]string{"--bundle", dir, "--allow-synthetic", "--addr", "127.0.0.2:0"}, io.Discard); err == nil || !strings.Contains(err.Error(), "share the credential host") {
		t.Fatalf("Brain server on the evaluator's default host: %v", err)
	}
}
