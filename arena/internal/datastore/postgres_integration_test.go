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

func TestPostgresIntegrationQueryInsertAndClientSpans(t *testing.T) {
	dsn := os.Getenv("ARENA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("ARENA_TEST_POSTGRES_DSN not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	backend, err := OpenPostgres(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("open Postgres: %v", err)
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
						Ref: "pg_main",
						Op:  "query",
						Rows: config.Dist{
							Kind:  "fixed",
							Value: 3,
						},
						CostMs: config.Dist{
							Kind:  "fixed",
							Value: 0,
						},
						HitRatio: 1,
					},
					{
						Ref: "pg_main",
						Op:  "insert",
						Rows: config.Dist{
							Kind:  "fixed",
							Value: 2,
						},
						CostMs: config.Dist{
							Kind:  "fixed",
							Value: 0,
						},
						HitRatio: 1,
					},
				},
			},
		},
		Datastores: map[string]config.DatastoreConfig{
			"pg_main": {
				Kind:   "postgres",
				DSNEnv: "ARENA_TEST_POSTGRES_DSN",
				Pool:   4,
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
			"pg_main": backend,
		},
		config.NewSampler(100),
		tp.Tracer("postgres-integration"),
	)
	if err != nil {
		t.Fatal(err)
	}

	_, root := tp.Tracer("postgres-integration").Start(
		ctx,
		"inbound request",
		trace.WithSpanKind(trace.SpanKindServer),
	)

	rootCtx := trace.ContextWithSpan(ctx, root)

	if err := executor.Execute(
		rootCtx,
		0,
		cfg.Endpoints[0].Datastore,
	); err != nil {
		root.End()
		t.Fatalf("execute Postgres operations: %v", err)
	}

	root.End()

	var count int
	if err := backend.pool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM arena_events`,
	).Scan(&count); err != nil {
		t.Fatalf("count inserted rows: %v", err)
	}

	if count < 2 {
		t.Fatalf("arena_events row count=%d, want at least 2", count)
	}

	spans := recorder.Ended()

	var querySpan sdktrace.ReadOnlySpan
	var insertSpan sdktrace.ReadOnlySpan

	for _, span := range spans {
		switch span.Name() {
		case "datastore query":
			querySpan = span
		case "datastore insert":
			insertSpan = span
		}
	}

	if querySpan == nil {
		t.Fatal("Postgres query CLIENT span not found")
	}
	if insertSpan == nil {
		t.Fatal("Postgres insert CLIENT span not found")
	}

	for _, span := range []sdktrace.ReadOnlySpan{querySpan, insertSpan} {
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
	}

	if querySpan.SpanContext().TraceID() != root.SpanContext().TraceID() {
		t.Fatal("query span left inbound request trace")
	}

	if insertSpan.SpanContext().TraceID() != root.SpanContext().TraceID() {
		t.Fatal("insert span left inbound request trace")
	}
}
