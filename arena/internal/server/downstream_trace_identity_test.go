package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func spanStringAttribute(
	span sdktrace.ReadOnlySpan,
	key string,
) (string, bool) {
	for _, attr := range span.Attributes() {
		if string(attr.Key) != key {
			continue
		}

		if attr.Value.Type() != attribute.STRING {
			return "", false
		}

		return attr.Value.AsString(), true
	}

	return "", false
}

func TestDownstreamIdentityIsSanitizedFromTraceMetricsAndLogs(
	t *testing.T,
) {
	const hostileTarget = "svc-987"

	dependency := httptest.NewServer(
		http.HandlerFunc(func(
			w http.ResponseWriter,
			_ *http.Request,
		) {
			w.WriteHeader(http.StatusOK)
		}),
	)
	defer dependency.Close()

	resolvedURL, err := url.Parse(dependency.URL)
	if err != nil {
		t.Fatal(err)
	}

	cfg := serverTestConfig()
	cfg.Service.DeploySHA = "sha-trace-separation"
	cfg.Endpoints[0].Calls[0].Target = hostileTarget

	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
	)
	defer func() {
		_ = tp.Shutdown(context.Background())
	}()

	metrics, err := telemetry.NewMetrics(
		cfg.Service.Name,
	)
	if err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer

	logger, err := telemetry.NewLogger(
		&logs,
		cfg.Service.Name,
		cfg.Service.Role,
		cfg.Service.Version,
		cfg.Service.DeploySHA,
	)
	if err != nil {
		t.Fatal(err)
	}

	downstreamClient := downstream.New(
		config.NewSampler(470),
		downstream.StaticResolver{
			hostileTarget: dependency.URL,
		},
	)

	srv, err := New(
		cfg,
		config.NewSampler(471),
		Dependencies{
			Work:           noWork,
			Downstream:     downstreamClient,
			Metrics:        metrics,
			MetricsHandler: metrics.Handler(),
			Logger:         logger,
			Tracer:         tp.Tracer("arena/server"),
			Propagator:     propagation.TraceContext{},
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

	if rec.Code != http.StatusOK {
		t.Fatalf(
			"business status=%d, want 200",
			rec.Code,
		)
	}

	var serverSpan sdktrace.ReadOnlySpan
	var clientSpan sdktrace.ReadOnlySpan
	serverCount := 0
	clientCount := 0

	for _, span := range recorder.Ended() {
		switch span.SpanKind() {
		case trace.SpanKindServer:
			serverSpan = span
			serverCount++
		case trace.SpanKindClient:
			clientSpan = span
			clientCount++
		}
	}

	if serverCount != 1 {
		t.Fatalf(
			"SERVER spans=%d, want 1",
			serverCount,
		)
	}

	if clientCount != 1 {
		t.Fatalf(
			"CLIENT spans=%d, want exactly 1",
			clientCount,
		)
	}

	if clientSpan.SpanContext().TraceID() != serverSpan.SpanContext().TraceID() {
		t.Fatalf(
			"CLIENT trace=%s, SERVER trace=%s",
			clientSpan.SpanContext().TraceID(),
			serverSpan.SpanContext().TraceID(),
		)
	}

	if clientSpan.Parent().SpanID() != serverSpan.SpanContext().SpanID() {
		t.Fatalf(
			"CLIENT parent=%s, SERVER span=%s",
			clientSpan.Parent().SpanID(),
			serverSpan.SpanContext().SpanID(),
		)
	}

	expectedTraceAttrs := map[string]string{
		"arena.call.slot":     "c0",
		"http.request.method": http.MethodGet,
	}

	for key, want := range expectedTraceAttrs {
		got, ok := spanStringAttribute(
			clientSpan,
			key,
		)
		if !ok {
			t.Fatalf(
				"CLIENT span missing sanitized string attribute %q",
				key,
			)
		}

		if got != want {
			t.Fatalf(
				"CLIENT span %s=%q, want %q",
				key,
				got,
				want,
			)
		}
	}

	for _, forbidden := range []string{
		"arena.call.target",
		"arena.call.resolved_address",
		"server.address",
	} {
		if value, ok := spanStringAttribute(
			clientSpan,
			forbidden,
		); ok {
			t.Fatalf(
				"CLIENT span leaked forbidden attribute %q=%q",
				forbidden,
				value,
			)
		}
	}

	for _, forbiddenValue := range []string{
		hostileTarget,
		resolvedURL.Host,
		resolvedURL.Hostname(),
		dependency.URL,
	} {
		for _, attr := range clientSpan.Attributes() {
			if attr.Value.Type() == attribute.STRING &&
				attr.Value.AsString() == forbiddenValue {
				t.Fatalf(
					"CLIENT span leaked downstream identity %q",
					forbiddenValue,
				)
			}
		}
	}

	metricsReq := httptest.NewRequest(
		http.MethodGet,
		"/metrics",
		nil,
	)
	metricsRec := httptest.NewRecorder()

	metrics.Handler().ServeHTTP(
		metricsRec,
		metricsReq,
	)

	if metricsRec.Code != http.StatusOK {
		t.Fatalf(
			"metrics status=%d, want 200",
			metricsRec.Code,
		)
	}

	logBody := logs.String()
	metricBody := metricsRec.Body.String()
	quantitativeTelemetry := logBody + "\n" + metricBody

	for _, forbiddenIdentity := range []string{
		hostileTarget,
		resolvedURL.Host,
		dependency.URL,
	} {
		if strings.Contains(
			quantitativeTelemetry,
			forbiddenIdentity,
		) {
			t.Fatalf(
				"metrics/logs leaked downstream identity %q:\nLOGS:\n%s\nMETRICS:\n%s",
				forbiddenIdentity,
				logBody,
				metricBody,
			)
		}
	}

	if !strings.Contains(logBody, `"call_slot":"c0"`) {
		t.Fatalf(
			"downstream log missing local c0 slot:\n%s",
			logBody,
		)
	}

	if !strings.Contains(metricBody, `call_slot="c0"`) {
		t.Fatalf(
			"downstream metrics missing local c0 slot:\n%s",
			metricBody,
		)
	}
}
