package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
	"github.com/psekashyap/odys/arena/internal/telemetry"
)

func scrapeServerMetrics(t *testing.T, srv *Server) string {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf(
			"/metrics status=%d body=%q",
			rec.Code,
			rec.Body.String(),
		)
	}

	return rec.Body.String()
}

func TestHTTPMetricsMoveOnSuccessfulBusinessRequest(t *testing.T) {
	cfg := serverTestConfig()

	metrics, err := telemetry.NewMetrics(cfg.Service.Name)
	if err != nil {
		t.Fatal(err)
	}

	srv, err := New(
		cfg,
		config.NewSampler(400),
		Dependencies{
			Work: noWork,
			Downstream: downstreamFunc(func(
				_ context.Context,
				planned []downstream.PlannedCall,
			) downstream.BatchResult {
				results := make([]downstream.Result, len(planned))

				for i := range planned {
					results[i] = downstream.Result{
						Slot:     planned[i].Slot,
						Required: planned[i].Config.Required,
						Outcome:  downstream.OutcomeOK,
					}
				}

				return downstream.BatchResult{
					Results: results,
				}
			}),
			Metrics:        metrics,
			MetricsHandler: metrics.Handler(),
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	rec := performRequest(t, srv)

	if rec.Code != http.StatusOK {
		t.Fatalf("request status=%d, want 200", rec.Code)
	}

	body := scrapeServerMetrics(t, srv)

	if !regexp.MustCompile(
		`http_requests_total\{[^}]*endpoint="/work"[^}]*service="svc-014"[^}]*status="200"[^}]*\} 1`,
	).MatchString(body) {
		t.Fatalf(
			"successful HTTP request counter not found:\n%s",
			body,
		)
	}

	if !strings.Contains(
		body,
		`http_request_duration_seconds_count{endpoint="/work",service="svc-014"} 1`,
	) {
		t.Fatalf(
			"HTTP duration histogram count did not move:\n%s",
			body,
		)
	}

	if !strings.Contains(
		body,
		`inflight_requests{service="svc-014"} 0`,
	) {
		t.Fatalf(
			"inflight gauge did not return to zero:\n%s",
			body,
		)
	}
}

func TestShedRequestMovesHTTP503AndShedMetrics(t *testing.T) {
	cfg := serverTestConfig()

	cfg.Server.MaxConcurrent = 2
	cfg.Behaviour.ShedLoadAbove = 1
	cfg.Behaviour.GracefulDegrade = true

	metrics, err := telemetry.NewMetrics(cfg.Service.Name)
	if err != nil {
		t.Fatal(err)
	}

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})

	srv, err := New(
		cfg,
		config.NewSampler(401),
		Dependencies{
			Work: noWork,
			Downstream: downstreamFunc(func(
				ctx context.Context,
				planned []downstream.PlannedCall,
			) downstream.BatchResult {
				select {
				case <-firstEntered:
				// Already closed.
				default:
					close(firstEntered)
				}

				select {
				case <-releaseFirst:
				case <-ctx.Done():
				}

				results := make([]downstream.Result, len(planned))

				for i := range planned {
					results[i] = downstream.Result{
						Slot:     planned[i].Slot,
						Required: planned[i].Config.Required,
						Outcome:  downstream.OutcomeOK,
					}
				}

				return downstream.BatchResult{
					Results: results,
				}
			}),
			Metrics:        metrics,
			MetricsHandler: metrics.Handler(),
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	firstDone := make(chan *httptest.ResponseRecorder, 1)

	go func() {
		firstDone <- performRequest(t, srv)
	}()

	<-firstEntered

	during := scrapeServerMetrics(t, srv)

	if !strings.Contains(
		during,
		`inflight_requests{service="svc-014"} 1`,
	) {
		t.Fatalf(
			"inflight gauge did not rise to 1:\n%s",
			during,
		)
	}

	second := performRequest(t, srv)

	if second.Code != http.StatusServiceUnavailable {
		t.Fatalf(
			"shed status=%d, want 503",
			second.Code,
		)
	}

	afterShed := scrapeServerMetrics(t, srv)

	if !regexp.MustCompile(
		`shed_requests_total\{[^}]*endpoint="/work"[^}]*service="svc-014"[^}]*\} 1`,
	).MatchString(afterShed) {
		t.Fatalf(
			"shed counter did not move:\n%s",
			afterShed,
		)
	}

	if !regexp.MustCompile(
		`http_requests_total\{[^}]*endpoint="/work"[^}]*service="svc-014"[^}]*status="503"[^}]*\} 1`,
	).MatchString(afterShed) {
		t.Fatalf(
			"HTTP 503 counter did not move:\n%s",
			afterShed,
		)
	}

	close(releaseFirst)

	first := <-firstDone

	if first.Code != http.StatusOK {
		t.Fatalf(
			"first request status=%d, want 200",
			first.Code,
		)
	}

	final := scrapeServerMetrics(t, srv)

	if !strings.Contains(
		final,
		`inflight_requests{service="svc-014"} 0`,
	) {
		t.Fatalf(
			"inflight gauge did not return to zero:\n%s",
			final,
		)
	}
}

func TestMetricsEndpointBypassesBusinessExecution(t *testing.T) {
	cfg := serverTestConfig()

	metrics, err := telemetry.NewMetrics(cfg.Service.Name)
	if err != nil {
		t.Fatal(err)
	}

	var downstreamCalled bool

	srv, err := New(
		cfg,
		config.NewSampler(402),
		Dependencies{
			Work: noWork,
			Downstream: downstreamFunc(func(
				context.Context,
				[]downstream.PlannedCall,
			) downstream.BatchResult {
				downstreamCalled = true

				return downstream.BatchResult{}
			}),
			Metrics:        metrics,
			MetricsHandler: metrics.Handler(),
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(
		http.MethodGet,
		"/metrics",
		nil,
	)
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf(
			"/metrics status=%d, want 200",
			rec.Code,
		)
	}

	if downstreamCalled {
		t.Fatal("/metrics executed downstream business work")
	}

	if srv.Inflight() != 0 {
		t.Fatalf(
			"/metrics changed business inflight=%d",
			srv.Inflight(),
		)
	}

	body := rec.Body.String()

	if strings.Contains(body, `endpoint="/metrics"`) {
		t.Fatal("/metrics was incorrectly recorded as a business endpoint")
	}
}
