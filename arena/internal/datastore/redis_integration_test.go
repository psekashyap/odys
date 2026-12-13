package datastore

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestRedisIntegrationGetSetAndClientSpans(t *testing.T) {
	addr := os.Getenv("ARENA_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("ARENA_TEST_REDIS_ADDR not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	backend, err := OpenRedis(ctx, addr, 4)
	if err != nil {
		t.Fatalf("open Redis: %v", err)
	}
	defer backend.Close()

	cfg := config.Config{
		Service: config.ServiceConfig{
			Name: "svc-014",
			Role: "mid",
		},
		Server: config.ServerConfig{
			Port:          8080,
			MaxConcurrent: 10,
		},
		Endpoints: []config.EndpointConfig{
			{
				Path:   "/work",
				Weight: 1,
				Work: config.WorkConfig{
					CPUMs: config.Dist{
						Kind:  "fixed",
						Value: 0,
					},
					AllocKB: config.Dist{
						Kind:  "fixed",
						Value: 0,
					},
				},
				Datastore: []config.DatastoreOp{
					{
						Ref: "cache_main",
						Op:  "set",
						Rows: config.Dist{
							Kind:  "fixed",
							Value: 1,
						},
						CostMs: config.Dist{
							Kind:  "fixed",
							Value: 0,
						},
						HitRatio: 1,
					},
					{
						Ref: "cache_main",
						Op:  "get",
						Rows: config.Dist{
							Kind:  "fixed",
							Value: 1,
						},
						CostMs: config.Dist{
							Kind:  "fixed",
							Value: 0,
						},
						HitRatio:      1,
						MissPenaltyMs: 5,
					},
					{
						Ref: "cache_main",
						Op:  "get",
						Rows: config.Dist{
							Kind:  "fixed",
							Value: 1,
						},
						CostMs: config.Dist{
							Kind:  "fixed",
							Value: 0,
						},
						HitRatio:      0,
						MissPenaltyMs: 5,
					},
				},
			},
		},
		Datastores: map[string]config.DatastoreConfig{
			"cache_main": {
				Kind:    "redis",
				AddrEnv: "ARENA_TEST_REDIS_ADDR",
				Pool:    4,
			},
		},
		Telemetry: config.TelemetryConfig{
			MetricDialect: "canonical",
			LogFormat:     "json",
			SampleRatio:   1,
		},
		Behaviour: config.BehaviourConfig{
			ShedLoadAbove:   0.8,
			GracefulDegrade: true,
		},
	}

	if err := cfg.Validate(); err != nil {
		t.Fatalf("integration config invalid: %v", err)
	}

	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
	)
	defer func() {
		_ = tp.Shutdown(context.Background())
	}()

	executor, err := NewExecutorWithTracer(
		cfg,
		map[string]Backend{
			"cache_main": backend,
		},
		config.NewSampler(200),
		tp.Tracer("redis-datastore-integration"),
	)
	if err != nil {
		t.Fatal(err)
	}

	rootCtx, root := tp.Tracer("redis-datastore-integration").Start(
		ctx,
		"inbound request",
		trace.WithSpanKind(trace.SpanKindServer),
	)

	if err := executor.Execute(
		rootCtx,
		0,
		cfg.Endpoints[0].Datastore,
	); err != nil {
		root.End()
		t.Fatalf("execute Redis datastore operations: %v", err)
	}

	root.End()

	spans := recorder.Ended()

	var setSpan sdktrace.ReadOnlySpan
	var getSpans []sdktrace.ReadOnlySpan

	for _, span := range spans {
		switch span.Name() {
		case "datastore set":
			setSpan = span
		case "datastore get":
			getSpans = append(getSpans, span)
		}
	}

	if setSpan == nil {
		t.Fatal("Redis SET CLIENT span not found")
	}
	if len(getSpans) != 2 {
		t.Fatalf("Redis GET CLIENT spans=%d, want 2", len(getSpans))
	}

	all := append([]sdktrace.ReadOnlySpan{setSpan}, getSpans...)

	for _, span := range all {
		if span.SpanKind() != trace.SpanKindClient {
			t.Fatalf("%s span kind=%v, want CLIENT", span.Name(), span.SpanKind())
		}

		if span.Parent().SpanID() != root.SpanContext().SpanID() {
			t.Fatalf(
				"%s parent=%s, want root=%s",
				span.Name(),
				span.Parent().SpanID(),
				root.SpanContext().SpanID(),
			)
		}

		slot, ok := attrValue(
			span,
			"arena.datastore.slot",
		)
		if !ok || slot != "d0" {
			t.Fatalf(
				"%s datastore slot=%q ok=%v",
				span.Name(),
				slot,
				ok,
			)
		}

		for _, forbidden := range []string{
			"db.system",
			"arena.datastore.ref",
			"server.address",
		} {
			if value, exists := attrValue(
				span,
				forbidden,
			); exists {
				t.Fatalf(
					"%s leaked forbidden trace attribute %q=%q",
					span.Name(),
					forbidden,
					value,
				)
			}
		}

		if span.SpanContext().TraceID() != root.SpanContext().TraceID() {
			t.Fatalf("%s left inbound request trace", span.Name())
		}
	}
}
