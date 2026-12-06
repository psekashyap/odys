package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/deployvariant"
	"github.com/psekashyap/odys/arena/internal/downstream"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// DEF-010 cycle 2: the bad-v1 regression is what an observer of the
// ordinary RED telemetry sees, with the real metrics registry and the real
// server tracing middleware: http_requests_total{status="500"} carries ~25%
// of the business requests, every one of those server spans ends with
// status Error and http.response.status_code 500, the probes stay 200 and
// create no business spans, and nothing names the variant.
func TestDEF010C2RegressionVisibleInREDMetricsAndTraces(t *testing.T) {
	cfg := serverTestConfig()
	cfg.Endpoints[0].Calls = nil

	metrics, err := telemetry.NewMetrics(cfg.Service.Name)
	if err != nil {
		t.Fatal(err)
	}
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer func() { _ = tp.Shutdown(context.Background()) }()

	srv, err := New(cfg, config.NewSampler(1), Dependencies{
		Intervention: deployvariant.NewHook(deployvariant.BadV1, nil),
		Work:         noWork,
		Downstream: downstreamFunc(func(context.Context, []downstream.PlannedCall) downstream.BatchResult {
			return downstream.BatchResult{}
		}),
		Metrics:        metrics,
		MetricsHandler: metrics.Handler(),
		Tracer:         tp.Tracer("arena/server"),
		Propagator:     propagation.TraceContext{},
	})
	if err != nil {
		t.Fatal(err)
	}

	const n = 2000
	failed := 0
	for i := 0; i < n; i++ {
		req := httptest.NewRequest(http.MethodGet, "/work", nil)
		// Each request is one ordinary traced attempt (distinct trace).
		req.Header.Set("traceparent", fmt.Sprintf("00-%032x-%016x-01", uint64(i)+1, uint64(i)+7))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code == http.StatusInternalServerError {
			failed++
		} else if rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
	}
	if failed < 400 || failed > 600 {
		t.Fatalf("bad-v1 failed %d of %d traced attempts, want ~25%%", failed, n)
	}
	for i := 0; i < 20; i++ {
		for _, p := range []string{"/health", "/ready"} {
			if code, _ := timedGet(srv, p); code != http.StatusOK {
				t.Fatalf("%s answered %d", p, code)
			}
		}
	}

	body := scrapeServerMetrics(t, srv)
	count := func(status string) int {
		m := regexp.MustCompile(`http_requests_total\{[^}]*endpoint="/work"[^}]*status="` + status + `"[^}]*\} (\d+)`).FindStringSubmatch(body)
		if m == nil {
			return 0
		}
		v, _ := strconv.Atoi(m[1])

		return v
	}
	if count("500") != failed || count("200") != n-failed {
		t.Fatalf("RED counters 500=%d 200=%d, want %d/%d", count("500"), count("200"), failed, n-failed)
	}

	errSpans, okSpans := 0, 0
	for _, s := range recorder.Ended() {
		var code int64
		for _, a := range s.Attributes() {
			if a.Key == "http.response.status_code" {
				code = a.Value.AsInt64()
			}
		}
		switch {
		case code == 500 && s.Status().Code == codes.Error:
			errSpans++
		case code == 200 && s.Status().Code != codes.Error:
			okSpans++
		case code != 0:
			t.Fatalf("span %q code %d status %v", s.Name(), code, s.Status())
		}
		for _, a := range s.Attributes() {
			l := strings.ToLower(a.Value.Emit())
			if strings.Contains(l, "bad-v1") || strings.Contains(l, "deploy-variant") || strings.Contains(l, "deploy_variant") {
				t.Fatalf("span attribute %s names the variant", a.Key)
			}
		}
	}
	if errSpans != failed || okSpans != n-failed {
		t.Fatalf("server spans error=%d ok=%d, want %d/%d", errSpans, okSpans, failed, n-failed)
	}
	if l := strings.ToLower(body); strings.Contains(l, "bad-v1") || strings.Contains(l, "deploy_variant") || strings.Contains(l, "deploy-variant") {
		t.Fatal("metrics name the variant")
	}
	t.Logf("RED: %d/%d business attempts 500 (span status Error); probes 200", failed, n)
}
