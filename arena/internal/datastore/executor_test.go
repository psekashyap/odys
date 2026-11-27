package datastore

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type fakeBackend struct {
	kind     string
	identity string

	mu      sync.Mutex
	queries []int
	inserts []int
	gets    []string
	sets    []string

	getFound bool
	err      error
}

func (b *fakeBackend) Kind() string     { return b.kind }
func (b *fakeBackend) Identity() string { return b.identity }
func (b *fakeBackend) Close() error     { return nil }

func (b *fakeBackend) Query(_ context.Context, rows int) error {
	b.mu.Lock()
	b.queries = append(b.queries, rows)
	b.mu.Unlock()
	return b.err
}

func (b *fakeBackend) Insert(_ context.Context, rows int) error {
	b.mu.Lock()
	b.inserts = append(b.inserts, rows)
	b.mu.Unlock()
	return b.err
}

func (b *fakeBackend) Get(_ context.Context, key string) (bool, error) {
	b.mu.Lock()
	b.gets = append(b.gets, key)
	b.mu.Unlock()
	return b.getFound, b.err
}

func (b *fakeBackend) Set(_ context.Context, key string, _ []byte) error {
	b.mu.Lock()
	b.sets = append(b.sets, key)
	b.mu.Unlock()
	return b.err
}

func datastoreTestConfig() config.Config {
	return config.Config{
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
				},
			},
		},
		Datastores: map[string]config.DatastoreConfig{
			"pg_main": {
				Kind:   "postgres",
				DSNEnv: "TEST_PG_DSN",
				Pool:   2,
			},
			"cache_main": {
				Kind:    "redis",
				AddrEnv: "TEST_REDIS_ADDR",
				Pool:    2,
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
}

func attrValue(span sdktrace.ReadOnlySpan, key string) (string, bool) {
	for _, attr := range span.Attributes() {
		if string(attr.Key) == key {
			return attr.Value.AsString(), true
		}
	}
	return "", false
}

func TestExecutorQueryCreatesClientSpanWithSanitizedTraceIdentity(t *testing.T) {
	cfg := datastoreTestConfig()

	backend := &fakeBackend{
		kind:     "postgres",
		identity: "postgres.internal:5432",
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
			"pg_main":    backend,
			"cache_main": &fakeBackend{kind: "redis", identity: "redis.internal:6379"},
		},
		config.NewSampler(1),
		tp.Tracer("datastore-test"),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := executor.Execute(
		context.Background(),
		0,
		cfg.Endpoints[0].Datastore,
	); err != nil {
		t.Fatal(err)
	}

	backend.mu.Lock()
	queries := append([]int(nil), backend.queries...)
	backend.mu.Unlock()

	if len(queries) != 1 || queries[0] != 3 {
		t.Fatalf("query rows=%v, want [3]", queries)
	}

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans=%d, want 1", len(spans))
	}

	span := spans[0]

	if span.SpanKind() != trace.SpanKindClient {
		t.Fatalf("span kind=%v, want CLIENT", span.SpanKind())
	}

	required := map[string]string{
		"db.operation.name":    "query",
		"arena.datastore.slot": "d0",
	}

	for key, want := range required {
		got, ok := attrValue(span, key)
		if !ok {
			t.Fatalf(
				"missing sanitized span attribute %q",
				key,
			)
		}

		if got != want {
			t.Fatalf(
				"%s=%q, want %q",
				key,
				got,
				want,
			)
		}
	}

	for _, forbidden := range []string{
		"db.system",
		"arena.datastore.ref",
		"server.address",
	} {
		if value, ok := attrValue(
			span,
			forbidden,
		); ok {
			t.Fatalf(
				"datastore span leaked forbidden attribute %q=%q",
				forbidden,
				value,
			)
		}
	}

	if slot, _ := attrValue(
		span,
		"arena.datastore.slot",
	); slot == "pg_main" {
		t.Fatal(
			"local datastore slot leaked real datastore ref",
		)
	}
}

func TestExecutorInsertDispatchesRows(t *testing.T) {
	cfg := datastoreTestConfig()
	op := cfg.Endpoints[0].Datastore[0]
	op.Op = "insert"
	op.Rows.Value = 4

	backend := &fakeBackend{
		kind:     "postgres",
		identity: "postgres.internal:5432",
	}

	executor, err := NewExecutor(
		cfg,
		map[string]Backend{
			"pg_main":    backend,
			"cache_main": &fakeBackend{kind: "redis", identity: "redis.internal:6379"},
		},
		config.NewSampler(2),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := executor.Execute(context.Background(), 0, []config.DatastoreOp{op}); err != nil {
		t.Fatal(err)
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()

	if len(backend.inserts) != 1 || backend.inserts[0] != 4 {
		t.Fatalf("insert rows=%v, want [4]", backend.inserts)
	}
}

func TestExecutorRedisGetHitAndMissPaths(t *testing.T) {
	cfg := datastoreTestConfig()

	hitBackend := &fakeBackend{
		kind:     "redis",
		identity: "redis.internal:6379",
		getFound: true,
	}

	executor, err := NewExecutor(
		cfg,
		map[string]Backend{
			"pg_main":    &fakeBackend{kind: "postgres", identity: "postgres.internal:5432"},
			"cache_main": hitBackend,
		},
		config.NewSampler(3),
	)
	if err != nil {
		t.Fatal(err)
	}

	hitOp := config.DatastoreOp{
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
		HitRatio: 1,
	}

	if err := executor.Execute(
		context.Background(),
		0,
		[]config.DatastoreOp{hitOp},
	); err != nil {
		t.Fatal(err)
	}

	hitBackend.mu.Lock()
	if len(hitBackend.gets) != 1 || hitBackend.gets[0] != "arena:seed:hit" {
		t.Fatalf("hit keys=%v", hitBackend.gets)
	}
	hitBackend.mu.Unlock()

	missBackend := &fakeBackend{
		kind:     "redis",
		identity: "redis.internal:6379",
		getFound: false,
	}

	executor, err = NewExecutor(
		cfg,
		map[string]Backend{
			"pg_main":    &fakeBackend{kind: "postgres", identity: "postgres.internal:5432"},
			"cache_main": missBackend,
		},
		config.NewSampler(4),
	)
	if err != nil {
		t.Fatal(err)
	}

	missOp := hitOp
	missOp.HitRatio = 0

	if err := executor.Execute(
		context.Background(),
		0,
		[]config.DatastoreOp{missOp},
	); err != nil {
		t.Fatal(err)
	}

	missBackend.mu.Lock()
	defer missBackend.mu.Unlock()

	if len(missBackend.gets) != 1 {
		t.Fatalf("miss GET count=%d, want 1", len(missBackend.gets))
	}
	if missBackend.gets[0] == "arena:seed:hit" {
		t.Fatal("miss path used deterministic hit key")
	}
}

func TestExecutorConfiguredCostIsContextAware(t *testing.T) {
	cfg := datastoreTestConfig()

	backend := &fakeBackend{
		kind:     "postgres",
		identity: "postgres.internal:5432",
	}

	executor, err := NewExecutor(
		cfg,
		map[string]Backend{
			"pg_main":    backend,
			"cache_main": &fakeBackend{kind: "redis", identity: "redis.internal:6379"},
		},
		config.NewSampler(5),
	)
	if err != nil {
		t.Fatal(err)
	}

	op := cfg.Endpoints[0].Datastore[0]
	op.CostMs = config.Dist{
		Kind:  "fixed",
		Value: 500,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	start := time.Now()
	err = executor.Execute(ctx, 0, []config.DatastoreOp{op})
	elapsed := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error=%v, want context deadline exceeded", err)
	}

	if elapsed > 250*time.Millisecond {
		t.Fatalf("context cancellation was not respected: %v", elapsed)
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()

	if len(backend.queries) != 0 {
		t.Fatal("backend query executed after configured cost delay was cancelled")
	}
}

func TestNormalizedDatastoreErrorClassifiesContextErrors(t *testing.T) {
	if got := normalizedDatastoreError(context.Canceled); got != "cancelled" {
		t.Fatalf("context.Canceled classified as %q, want cancelled", got)
	}

	if got := normalizedDatastoreError(context.DeadlineExceeded); got != "timeout" {
		t.Fatalf("DeadlineExceeded classified as %q, want timeout", got)
	}
}

func TestNewExecutorRejectsBackendKindMismatch(t *testing.T) {
	cfg := datastoreTestConfig()

	_, err := NewExecutor(
		cfg,
		map[string]Backend{
			"pg_main": &fakeBackend{
				kind:     "redis",
				identity: "wrong.internal:6379",
			},
			"cache_main": &fakeBackend{
				kind:     "redis",
				identity: "redis.internal:6379",
			},
		},
		config.NewSampler(6),
	)

	if err == nil {
		t.Fatal("executor accepted mismatched datastore backend kind")
	}
}
