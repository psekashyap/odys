package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	"go.opentelemetry.io/otel/trace"
)

func decodeServerLogs(
	t *testing.T,
	buffer *bytes.Buffer,
) []map[string]any {
	t.Helper()

	body := strings.TrimSpace(buffer.String())
	if body == "" {
		t.Fatal("no JSON logs emitted")
	}

	lines := strings.Split(body, "\n")
	logs := make([]map[string]any, 0, len(lines))

	for _, line := range lines {
		var got map[string]any

		if err := json.Unmarshal(
			[]byte(line),
			&got,
		); err != nil {
			t.Fatalf(
				"invalid JSON log: %v\n%s",
				err,
				line,
			)
		}

		logs = append(logs, got)
	}

	return logs
}

func findServerLogByEvent(
	t *testing.T,
	buffer *bytes.Buffer,
	event string,
) map[string]any {
	t.Helper()

	var found map[string]any
	count := 0

	for _, entry := range decodeServerLogs(t, buffer) {
		if entry["event"] != event {
			continue
		}

		found = entry
		count++
	}

	if count != 1 {
		t.Fatalf(
			"event %q records=%d, want exactly 1:\n%s",
			event,
			count,
			buffer.String(),
		)
	}

	return found
}

func serverLogTraceContext(t *testing.T) context.Context {
	t.Helper()

	traceID, err := trace.TraceIDFromHex(
		"11112222333344445555666677778888",
	)
	if err != nil {
		t.Fatal(err)
	}

	spanID, err := trace.SpanIDFromHex(
		"1111222233334444",
	)
	if err != nil {
		t.Fatal(err)
	}

	sc := trace.NewSpanContext(
		trace.SpanContextConfig{
			TraceID:    traceID,
			SpanID:     spanID,
			TraceFlags: trace.FlagsSampled,
		},
	)

	return trace.ContextWithSpanContext(
		context.Background(),
		sc,
	)
}

func TestBusinessRequestLogCarriesGeneratedRequestIDAndActiveTrace(
	t *testing.T,
) {
	cfg := serverTestConfig()
	cfg.Service.DeploySHA = "sha-log-test"

	// Hostile target proves successful request logging does not expose
	// configured dependency identity.
	cfg.Endpoints[0].Calls[0].Target = "svc-987"

	var buffer bytes.Buffer

	logger, err := telemetry.NewLogger(
		&buffer,
		cfg.Service.Name,
		cfg.Service.Role,
		cfg.Service.Version,
		cfg.Service.DeploySHA,
	)
	if err != nil {
		t.Fatal(err)
	}

	srv, err := New(
		cfg,
		config.NewSampler(430),
		Dependencies{
			Work: noWork,
			Downstream: downstreamFunc(func(
				_ context.Context,
				planned []downstream.PlannedCall,
			) downstream.BatchResult {
				return downstream.BatchResult{
					Results: []downstream.Result{
						{
							Slot:     planned[0].Slot,
							Required: planned[0].Config.Required,
							Outcome:  downstream.OutcomeOK,
						},
					},
				}
			}),
			Logger: logger,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(
		http.MethodGet,
		"/work",
		nil,
	).WithContext(
		serverLogTraceContext(t),
	)

	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf(
			"request status=%d, want 200",
			rec.Code,
		)
	}

	requestID := rec.Header().Get("X-Request-ID")
	if requestID == "" {
		t.Fatal("X-Request-ID was not generated")
	}

	if !strings.HasPrefix(requestID, "req-") {
		t.Fatalf(
			"request ID=%q, want req-*",
			requestID,
		)
	}

	got := findServerLogByEvent(
		t,
		&buffer,
		"request_complete",
	)

	expected := map[string]string{
		"event":      "request_complete",
		"service":    cfg.Service.Name,
		"deploy_sha": "sha-log-test",
		"request_id": requestID,
		"trace_id":   "11112222333344445555666677778888",
		"span_id":    "1111222233334444",
		"endpoint":   "/work",
	}

	for key, want := range expected {
		value, ok := got[key].(string)
		if !ok || value != want {
			t.Fatalf(
				"%s=%v, want %q",
				key,
				got[key],
				want,
			)
		}
	}

	if got["status"] != float64(http.StatusOK) {
		t.Fatalf(
			"status=%v, want 200",
			got["status"],
		)
	}

	if strings.Contains(buffer.String(), "svc-987") {
		t.Fatal("successful request log leaked downstream target")
	}
}

func TestFailedRequiredDependencyLogDoesNotLeakTargetOrRawCause(
	t *testing.T,
) {
	cfg := serverTestConfig()
	cfg.Service.DeploySHA = "sha-failure-test"
	cfg.Endpoints[0].Calls[0].Target = "svc-654"
	cfg.Endpoints[0].Calls[0].Required = true

	var buffer bytes.Buffer

	logger, err := telemetry.NewLogger(
		&buffer,
		cfg.Service.Name,
		cfg.Service.Role,
		cfg.Service.Version,
		cfg.Service.DeploySHA,
	)
	if err != nil {
		t.Fatal(err)
	}

	srv, err := New(
		cfg,
		config.NewSampler(431),
		Dependencies{
			Work: noWork,
			Downstream: downstreamFunc(func(
				_ context.Context,
				planned []downstream.PlannedCall,
			) downstream.BatchResult {
				return downstream.BatchResult{
					Results: []downstream.Result{
						{
							Slot:     planned[0].Slot,
							Required: true,
							Outcome:  downstream.OutcomeError,
							Reason:   "dial tcp svc-654 connection refused",
						},
					},
				}
			}),
			Logger: logger,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(
		http.MethodGet,
		"/work",
		nil,
	)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf(
			"request status=%d, want 502",
			rec.Code,
		)
	}

	got := findServerLogByEvent(
		t,
		&buffer,
		"request_complete",
	)

	if got["status"] != float64(http.StatusBadGateway) {
		t.Fatalf(
			"logged status=%v, want 502",
			got["status"],
		)
	}

	body := buffer.String()

	for _, forbiddenValue := range []string{
		"svc-654",
		"dial tcp",
		"connection refused",
	} {
		if strings.Contains(body, forbiddenValue) {
			t.Fatalf(
				"failed request log leaked forbidden value %q:\n%s",
				forbiddenValue,
				body,
			)
		}
	}

	for _, entry := range decodeServerLogs(t, &buffer) {
		for _, forbiddenKey := range []string{
			"target",
			"dependency",
			"error",
			"error_message",
			"root_cause",
			"fault",
			"url",
			"callee",
			"queue",
			"datastore",
			"server.address",
		} {
			if _, exists := entry[forbiddenKey]; exists {
				t.Fatalf(
					"failed request log emitted forbidden key %q:\n%s",
					forbiddenKey,
					body,
				)
			}
		}
	}
}

func TestHealthReadyAndMetricsEmitNoBusinessLogs(
	t *testing.T,
) {
	cfg := serverTestConfig()

	var buffer bytes.Buffer

	logger, err := telemetry.NewLogger(
		&buffer,
		cfg.Service.Name,
		cfg.Service.Role,
		cfg.Service.Version,
		cfg.Service.DeploySHA,
	)
	if err != nil {
		t.Fatal(err)
	}

	metrics, err := telemetry.NewMetrics(
		cfg.Service.Name,
	)
	if err != nil {
		t.Fatal(err)
	}

	srv, err := New(
		cfg,
		config.NewSampler(432),
		Dependencies{
			Work: noWork,
			Downstream: downstreamFunc(func(
				context.Context,
				[]downstream.PlannedCall,
			) downstream.BatchResult {
				t.Fatal("probe endpoint executed business downstream work")
				return downstream.BatchResult{}
			}),
			Logger:         logger,
			Metrics:        metrics,
			MetricsHandler: metrics.Handler(),
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{
		"/health",
		"/ready",
		"/metrics",
	} {
		req := httptest.NewRequest(
			http.MethodGet,
			path,
			nil,
		)

		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf(
				"%s status=%d, want 200",
				path,
				rec.Code,
			)
		}
	}

	if strings.TrimSpace(buffer.String()) != "" {
		t.Fatalf(
			"probe endpoints emitted business logs:\n%s",
			buffer.String(),
		)
	}
}
