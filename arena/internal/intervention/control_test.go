package intervention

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

func TestControlDisabledByDefault(t *testing.T) {
	for _, v := range []string{"", "true", "1", "ENABLED", "enabled ", "yes"} {
		cfg, err := ControlConfigFromEnv(func(k string) string {
			if k == EnvControl {
				return v
			}

			return ""
		})
		if err != nil || cfg.Enabled {
			t.Errorf("value %q enabled control: %+v %v", v, cfg, err)
		}
	}

	stop, addr, err := Listen(ControlConfig{}, NewRegistry(nil))
	if stop != nil || addr != "" || err != nil {
		t.Fatal("disabled config must not listen")
	}
}

func TestControlEnabledOnlyExplicitlyAndPortValidated(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	cfg, err := ControlConfigFromEnv(get(map[string]string{EnvControl: "enabled"}))
	if err != nil || !cfg.Enabled || cfg.Port != DefaultPort {
		t.Fatalf("%+v %v", cfg, err)
	}
	for _, p := range []string{"80", "abc", "70000", "-1"} {
		if _, err := ControlConfigFromEnv(get(map[string]string{EnvControl: "enabled", EnvControlPort: p})); err == nil {
			t.Errorf("port %q accepted", p)
		}
	}
	if got := cfg.Addr(); got != "127.0.0.1:17071" {
		t.Errorf("addr %s", got)
	}
}

func freePort(t *testing.T) int {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	return ln.Addr().(*net.TCPAddr).Port
}

func TestControlListenerBindsLoopbackOnlyAndServes(t *testing.T) {
	c := newClock()
	reg := NewRegistry(c.now)
	cfg := ControlConfig{Enabled: true, Port: freePort(t)}
	stop, addr, err := Listen(cfg, reg)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	host, _, _ := net.SplitHostPort(addr)
	if host != "127.0.0.1" {
		t.Fatalf("bound to %s, want 127.0.0.1", host)
	}

	cl := NewClient(cfg)
	ctx := context.Background()
	spec, _ := json.Marshal(latencySpec(c, "k1", 25))

	resp, err := cl.Do(ctx, ActionApply, spec)
	if err != nil || resp.Created == nil || !*resp.Created || !resp.Status.Active {
		t.Fatalf("apply: %+v %v", resp, err)
	}
	if d := reg.Request("x").Delay; d != 25*time.Millisecond {
		t.Fatalf("applied intervention not live: %v", d)
	}

	q, _ := json.Marshal(InspectRequest{Key: "k1", From: c.now().Add(-time.Minute), To: c.now().Add(time.Minute)})
	resp, err = cl.Do(ctx, ActionInspect, q)
	if err != nil || !resp.Status.Found || resp.Status.Affected != 1 || resp.Status.Exercised != 1 {
		t.Fatalf("inspect: %+v %v", resp, err)
	}

	rm, _ := json.Marshal(RemoveRequest{Key: "k1"})
	for i, want := range []bool{true, false} { // duplicate remove is safe
		resp, err = cl.Do(ctx, ActionRemove, rm)
		if err != nil || resp.Removed == nil || *resp.Removed != want {
			t.Fatalf("remove #%d: %+v %v", i, resp, err)
		}
	}
}

func TestControlFailsClearlyWhenListenerAbsent(t *testing.T) {
	cl := NewClient(ControlConfig{Enabled: true, Port: freePort(t)})
	_, err := cl.Do(context.Background(), ActionInspect, []byte(`{"key":"k"}`))
	if !isKind(err, ErrDisabled) {
		t.Fatalf("got %v", err)
	}
}

func isKind(err error, want *Error) bool {
	e, ok := err.(*Error)

	return ok && e.Is(want)
}

func TestControlMalformedRequestsFailClosed(t *testing.T) {
	c := newClock()
	reg := NewRegistry(c.now)
	h := Handler(reg)

	post := func(path, body, remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		return rec
	}

	good := `{"key":"k1","operation":"SERVICE_LATENCY","params":{"latency_ms":5},"expires_at":"2026-01-01T00:01:00Z"}`
	cases := map[string]string{
		"not json":         `{`,
		"unknown field":    `{"key":"k1","operation":"SERVICE_LATENCY","params":{"latency_ms":5},"expires_at":"2026-01-01T00:01:00Z","cmd":"id"}`,
		"trailing content": good + good,
		"unsupported op":   `{"key":"k1","operation":"EXEC","params":{"latency_ms":5},"expires_at":"2026-01-01T00:01:00Z"}`,
		"out of bounds":    `{"key":"k1","operation":"SERVICE_LATENCY","params":{"latency_ms":999999},"expires_at":"2026-01-01T00:01:00Z"}`,
		"oversized":        `{"key":"` + strings.Repeat("a", 5000) + `"}`,
	}
	for name, body := range cases {
		if rec := post("/v1/apply", body, "127.0.0.1:5555"); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d", name, rec.Code)
		}
	}
	if st := reg.Inspect("k1", time.Time{}, time.Time{}); st.Found {
		t.Error("a malformed request installed an intervention")
	}

	if rec := post("/v1/apply", good, "10.1.2.3:5555"); rec.Code != http.StatusForbidden {
		t.Errorf("non-loopback caller: status %d", rec.Code)
	}
	if rec := post("/v1/exec", good, "127.0.0.1:5555"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown action: status %d", rec.Code)
	}
	get := httptest.NewRequest(http.MethodGet, "/v1/apply", nil)
	get.RemoteAddr = "127.0.0.1:1"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, get)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status %d", rec.Code)
	}
}

func TestClientRejectsNonLoopbackAndUnknownAction(t *testing.T) {
	if _, err := (Client{Addr: "10.0.0.1:17071"}).Do(context.Background(), ActionApply, nil); err == nil {
		t.Error("non-loopback address accepted")
	}
	if _, err := (Client{Addr: "127.0.0.1:17071"}).Do(context.Background(), "exec", nil); !isKind(err, ErrUnsupported) {
		t.Errorf("unknown action: %v", err)
	}
}

// TestNoKubernetesServiceExposure: the control port and env contract must not
// appear in any materializer or manifest source.
func TestNoKubernetesServiceExposure(t *testing.T) {
	roots := []string{"../materialize", "../worldgen", "../../../infra"}
	for _, root := range roots {
		_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || strings.HasSuffix(p, ".png") {
				return nil
			}
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil
			}
			s := string(b)
			if strings.Contains(s, EnvControl) || strings.Contains(s, "17071") {
				t.Errorf("%s references the runtime control surface", p)
			}

			return nil
		})
	}
}

func TestPackageEmitsNoTelemetry(t *testing.T) {
	entries, _ := os.ReadDir(".")
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), "_test.go") || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		b, _ := os.ReadFile(e.Name())
		for _, banned := range []string{"\"log\"", "log/slog", "prometheus", "opentelemetry", "arena/internal/telemetry"} {
			if strings.Contains(string(b), banned) {
				t.Errorf("%s imports %s", e.Name(), banned)
			}
		}
	}
}
