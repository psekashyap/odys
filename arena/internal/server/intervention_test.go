package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/telemetry"
)

type manual struct {
	mu sync.Mutex
	t  time.Time
}

func (m *manual) now() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.t
}

func (m *manual) set(t time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.t = t
}

const interventionDelay = 60 * time.Millisecond

type telemetrySpy struct {
	mu      sync.Mutex
	strings []string
}

func (s *telemetrySpy) note(v ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.strings = append(s.strings, v...)
}

func (s *telemetrySpy) ObserveHTTP(path, status string, _ time.Duration) { s.note(path, status) }
func (s *telemetrySpy) ObserveDownstream(a, b string, _ time.Duration)   { s.note(a, b) }
func (s *telemetrySpy) SetInflight(float64)                              {}
func (s *telemetrySpy) IncShed(p string)                                 { s.note(p) }

func (s *telemetrySpy) Request(_ context.Context, _ telemetry.Correlation, path string, _ int, _ bool) {
	s.note(path)
}

func (s *telemetrySpy) Downstream(_ context.Context, _ telemetry.Correlation, a, b string, _ bool) {
	s.note(a, b)
}

func interventionServer(t *testing.T, reg *intervention.Registry, spy *telemetrySpy) *Server {
	t.Helper()

	cfg := serverTestConfig()
	cfg.Endpoints[0].Calls = nil

	deps := Dependencies{
		Intervention: reg,
		Work:         noWork,
		Downstream: downstreamFunc(func(context.Context, []downstream.PlannedCall) downstream.BatchResult {
			return downstream.BatchResult{}
		}),
		MetricsHandler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("m")) }),
	}
	if spy != nil {
		deps.Metrics = spy
		deps.Logger = spy
	}

	srv, err := New(cfg, config.NewSampler(1), deps)
	if err != nil {
		t.Fatal(err)
	}

	return srv
}

func timedGet(srv *Server, path string) (int, time.Duration) {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	start := time.Now()
	srv.Handler().ServeHTTP(rec, req)

	return rec.Code, time.Since(start)
}

func applyLatency(t *testing.T, reg *intervention.Registry, m *manual, key string) intervention.Spec {
	t.Helper()

	s := intervention.Spec{
		Key: key, Operation: intervention.ServiceLatency,
		Params:    map[string]int64{"latency_ms": interventionDelay.Milliseconds()},
		ExpiresAt: m.now().Add(time.Minute),
	}
	if _, _, err := reg.Apply(s); err != nil {
		t.Fatal(err)
	}

	return s
}

func TestF2OrdinaryRequestDelayedProbesAndControlAreNot(t *testing.T) {
	m := &manual{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	reg := intervention.NewRegistry(m.now)
	srv := interventionServer(t, reg, nil)

	if code, d := timedGet(srv, "/work"); code != 200 || d >= interventionDelay {
		t.Fatalf("baseline request %d %v", code, d)
	}
	applyLatency(t, reg, m, "k1")

	if code, d := timedGet(srv, "/work"); code != 200 || d < interventionDelay {
		t.Fatalf("business request not delayed: %d %v", code, d)
	}
	for _, p := range []string{"/health", "/ready", "/metrics", "/v1/apply", "/v1/inspect"} {
		if _, d := timedGet(srv, p); d >= interventionDelay/2 {
			t.Errorf("%s delayed %v", p, d)
		}
	}
	// The control protocol is not served by the business handler at all.
	if code, _ := timedGet(srv, "/v1/apply"); code != http.StatusNotFound {
		t.Errorf("control path reachable through the business server: %d", code)
	}
}

func TestF2ExpiryRemovesLatencyWithoutController(t *testing.T) {
	m := &manual{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	reg := intervention.NewRegistry(m.now)
	srv := interventionServer(t, reg, nil)
	s := applyLatency(t, reg, m, "k1")

	if _, d := timedGet(srv, "/work"); d < interventionDelay {
		t.Fatalf("not delayed before expiry: %v", d)
	}
	m.set(s.ExpiresAt) // the deadline passes; nobody calls remove
	if _, d := timedGet(srv, "/work"); d >= interventionDelay {
		t.Fatalf("still delayed after expiry: %v", d)
	}
}

func TestF2DuplicateApplicationDoesNotStackLatency(t *testing.T) {
	m := &manual{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	reg := intervention.NewRegistry(m.now)
	srv := interventionServer(t, reg, nil)
	s := applyLatency(t, reg, m, "k1")
	if _, _, err := reg.Apply(s); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Apply(intervention.Spec{Key: "k2", Operation: intervention.ServiceLatency, Params: s.Params, ExpiresAt: s.ExpiresAt}); err == nil {
		t.Fatal("second key stacked")
	}

	if _, d := timedGet(srv, "/work"); d < interventionDelay || d >= 2*interventionDelay-10*time.Millisecond {
		t.Fatalf("delay %v is not a single %v", d, interventionDelay)
	}
}

func TestF3ErrorRateGenericFailureAndExclusions(t *testing.T) {
	m := &manual{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	reg := intervention.NewRegistry(m.now)
	srv := interventionServer(t, reg, nil)
	s := intervention.Spec{Key: "k1", Operation: intervention.ServiceErrorRate, Params: map[string]int64{"error_ppm": 1000000}, ExpiresAt: m.now().Add(time.Minute)}
	if _, _, err := reg.Apply(s); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/work", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError || strings.TrimSpace(rec.Body.String()) != "internal work error" {
		t.Fatalf("failure is not the ordinary generic failure: %d %q", rec.Code, rec.Body.String())
	}
	for _, p := range []string{"/health", "/ready", "/metrics"} {
		if code, _ := timedGet(srv, p); code != http.StatusOK {
			t.Errorf("%s failed with %d", p, code)
		}
	}

	m.set(s.ExpiresAt)
	if code, _ := timedGet(srv, "/work"); code != http.StatusOK {
		t.Fatalf("failures persist after expiry: %d", code)
	}
}

func TestF3PartialRateReproducibleAndNotMultipliedByDuplicateApply(t *testing.T) {
	run := func() int {
		m := &manual{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
		reg := intervention.NewRegistry(m.now)
		srv := interventionServer(t, reg, nil)
		s := intervention.Spec{Key: "k1", Operation: intervention.ServiceErrorRate, Params: map[string]int64{"error_ppm": 250000}, ExpiresAt: m.now().Add(time.Minute)}
		for i := 0; i < 3; i++ { // duplicate application
			if _, _, err := reg.Apply(s); err != nil {
				t.Fatal(err)
			}
		}
		fails := 0
		for i := 0; i < 2000; i++ {
			if code, _ := timedGet(srv, "/work"); code == http.StatusInternalServerError {
				fails++
			}
		}

		return fails
	}

	a, b := run(), run()
	if a != b {
		t.Fatalf("not reproducible: %d vs %d", a, b)
	}
	if a < 400 || a > 600 {
		t.Fatalf("%d failures of 2000 at 25%%", a)
	}
}

func TestInterventionLeavesNoFaultIdentityInOrdinaryTelemetry(t *testing.T) {
	m := &manual{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	reg := intervention.NewRegistry(m.now)
	spy := &telemetrySpy{}
	srv := interventionServer(t, reg, spy)
	if _, _, err := reg.Apply(intervention.Spec{Key: "iv-key-1", Operation: intervention.ServiceErrorRate, Params: map[string]int64{"error_ppm": 500000}, ExpiresAt: m.now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		timedGet(srv, "/work")
	}

	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.strings) == 0 {
		t.Fatal("spy saw no telemetry")
	}
	for _, s := range spy.strings {
		l := strings.ToLower(s)
		for _, banned := range []string{"iv-key-1", "service_error_rate", "fault", "inject", "intervention", "chaos"} {
			if strings.Contains(l, banned) {
				t.Errorf("telemetry value %q names %q", s, banned)
			}
		}
	}
}

func TestServerWithoutInterventionIsUnchanged(t *testing.T) {
	cfg := serverTestConfig()
	cfg.Endpoints[0].Calls = nil
	srv, err := New(cfg, config.NewSampler(1), Dependencies{Work: noWork})
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := timedGet(srv, "/work"); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
}

// observerSpy records the passive downstream hook.
type observerSpy struct {
	mu    sync.Mutex
	calls []string
}

func (o *observerSpy) Request(string) intervention.Decision { return intervention.Decision{} }

func (o *observerSpy) Downstream(slot string, failed bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if failed {
		slot += ":failed"
	}
	o.calls = append(o.calls, slot)
}

// TestCompletedDownstreamCallsReachThePassiveObserver: every completed
// synchronous call is handed to the runtime registry's observer with its
// slot and whether it failed, which is what lets episode tooling observe the
// workload on a dependency path. The response is unchanged by it.
func TestCompletedDownstreamCallsReachThePassiveObserver(t *testing.T) {
	cfg := serverTestConfig()
	outcome := downstream.OutcomeOK
	spy := &observerSpy{}
	srv, err := New(cfg, config.NewSampler(1), Dependencies{
		Intervention: spy,
		Work:         noWork,
		Downstream: downstreamFunc(func(_ context.Context, planned []downstream.PlannedCall) downstream.BatchResult {
			out := downstream.BatchResult{}
			for _, p := range planned {
				out.Results = append(out.Results, downstream.Result{Slot: p.Slot, Required: false, Outcome: outcome, Attempts: 1})
			}

			return out
		}),
		MetricsHandler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}),
	})
	if err != nil {
		t.Fatal(err)
	}

	performRequest(t, srv)
	outcome = downstream.OutcomeError
	performRequest(t, srv)

	spy.mu.Lock()
	defer spy.mu.Unlock()
	if strings.Join(spy.calls, ",") != "c0,c0:failed" {
		t.Fatalf("observer saw %v", spy.calls)
	}
}
