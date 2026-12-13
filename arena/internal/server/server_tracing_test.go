package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func endedSpanByName(
	t *testing.T,
	spans []sdktrace.ReadOnlySpan,
	name string,
) sdktrace.ReadOnlySpan {
	t.Helper()

	var found sdktrace.ReadOnlySpan
	count := 0

	for _, span := range spans {
		if span.Name() != name {
			continue
		}

		found = span
		count++
	}

	if count != 1 {
		t.Fatalf(
			"span %q count=%d, want exactly 1",
			name,
			count,
		)
	}

	return found
}

func TestInboundRemoteContextCreatesServerSpanAndChildCausality(
	t *testing.T,
) {
	cfg := serverTestConfig()
	cfg.Service.DeploySHA = "sha-server-trace"

	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
	)
	defer func() {
		_ = tp.Shutdown(context.Background())
	}()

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

	srv, err := New(
		cfg,
		config.NewSampler(460),
		Dependencies{
			Work: noWork,
			Downstream: downstreamFunc(func(
				ctx context.Context,
				planned []downstream.PlannedCall,
			) downstream.BatchResult {
				if len(planned) != 1 {
					t.Fatalf(
						"planned downstream calls=%d, want 1",
						len(planned),
					)
				}

				_, child := tp.Tracer(
					"server-tracing-child",
				).Start(
					ctx,
					"synthetic downstream child",
					trace.WithSpanKind(trace.SpanKindClient),
				)
				child.End()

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
			Logger:     logger,
			Tracer:     tp.Tracer("arena/server"),
			Propagator: propagation.TraceContext{},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	clientCtx, clientSpan := tp.Tracer(
		"remote-client-test",
	).Start(
		context.Background(),
		"remote client",
		trace.WithSpanKind(trace.SpanKindClient),
	)

	clientSC := clientSpan.SpanContext()

	req := httptest.NewRequest(
		http.MethodGet,
		"/work",
		nil,
	)

	propagation.TraceContext{}.Inject(
		clientCtx,
		propagation.HeaderCarrier(req.Header),
	)

	// End the sending span after propagation. Its SpanContext remains the
	// exact parent identity that the receiving SERVER span must use.
	clientSpan.End()

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf(
			"status=%d, want 200",
			rec.Code,
		)
	}

	spans := recorder.Ended()

	serverSpan := endedSpanByName(
		t,
		spans,
		"http GET /work",
	)

	childSpan := endedSpanByName(
		t,
		spans,
		"synthetic downstream child",
	)

	if serverSpan.SpanKind() != trace.SpanKindServer {
		t.Fatalf(
			"server span kind=%v, want SERVER",
			serverSpan.SpanKind(),
		)
	}

	if serverSpan.SpanContext().TraceID() != clientSC.TraceID() {
		t.Fatalf(
			"server trace=%s, client trace=%s",
			serverSpan.SpanContext().TraceID(),
			clientSC.TraceID(),
		)
	}

	if serverSpan.Parent().SpanID() != clientSC.SpanID() {
		t.Fatalf(
			"server parent=%s, client span=%s",
			serverSpan.Parent().SpanID(),
			clientSC.SpanID(),
		)
	}

	if !serverSpan.Parent().IsRemote() {
		t.Fatal("SERVER parent is not marked remote")
	}

	if childSpan.SpanContext().TraceID() != serverSpan.SpanContext().TraceID() {
		t.Fatalf(
			"child trace=%s, server trace=%s",
			childSpan.SpanContext().TraceID(),
			serverSpan.SpanContext().TraceID(),
		)
	}

	if childSpan.Parent().SpanID() != serverSpan.SpanContext().SpanID() {
		t.Fatalf(
			"child parent=%s, server span=%s",
			childSpan.Parent().SpanID(),
			serverSpan.SpanContext().SpanID(),
		)
	}

	requestLog := findServerLogByEvent(
		t,
		&logs,
		"request_complete",
	)

	if requestLog["trace_id"] != serverSpan.SpanContext().TraceID().String() {
		t.Fatalf(
			"request log trace_id=%v, want SERVER trace=%s",
			requestLog["trace_id"],
			serverSpan.SpanContext().TraceID(),
		)
	}

	if requestLog["span_id"] != serverSpan.SpanContext().SpanID().String() {
		t.Fatalf(
			"request log span_id=%v, want SERVER span=%s",
			requestLog["span_id"],
			serverSpan.SpanContext().SpanID(),
		)
	}

	if requestLog["request_id"] != rec.Header().Get("X-Request-ID") {
		t.Fatalf(
			"log request_id=%v, response request_id=%q",
			requestLog["request_id"],
			rec.Header().Get("X-Request-ID"),
		)
	}
}

func TestProbeEndpointsCreateNoBusinessServerSpans(
	t *testing.T,
) {
	cfg := serverTestConfig()

	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
	)
	defer func() {
		_ = tp.Shutdown(context.Background())
	}()

	srv, err := New(
		cfg,
		config.NewSampler(461),
		Dependencies{
			Work: noWork,
			Downstream: downstreamFunc(func(
				context.Context,
				[]downstream.PlannedCall,
			) downstream.BatchResult {
				t.Fatal("probe unexpectedly executed downstream work")
				return downstream.BatchResult{}
			}),
			Tracer:     tp.Tracer("arena/server"),
			Propagator: propagation.TraceContext{},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{
		"/health",
		"/ready",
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

	if got := len(recorder.Ended()); got != 0 {
		t.Fatalf(
			"probe requests created %d spans, want 0",
			got,
		)
	}
}
