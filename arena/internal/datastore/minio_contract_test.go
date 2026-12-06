package datastore

import (
	"context"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func b10MinIOConfig() config.Config {
	cfg := datastoreTestConfig()

	cfg.Datastores["object_main"] =
		config.DatastoreConfig{
			Kind:         "minio",
			AddrEnv:      "TEST_MINIO_ADDR",
			AccessKeyEnv: "TEST_MINIO_ACCESS_KEY",
			SecretKeyEnv: "TEST_MINIO_SECRET_KEY",
			Bucket:       "arena-b10",
			Pool:         2,
		}

	cfg.Endpoints[0].Datastore =
		[]config.DatastoreOp{
			{
				Ref: "object_main",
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
			},
		}

	return cfg
}

func TestB10I1AMinIOConfigRequiresCompleteConnectionContract(
	t *testing.T,
) {
	cfg := b10MinIOConfig()

	if err := cfg.Validate(); err != nil {
		t.Fatalf(
			"complete MinIO config rejected: %v",
			err,
		)
	}

	tests := []struct {
		name   string
		mutate func(*config.DatastoreConfig)
	}{
		{
			name: "missing address",
			mutate: func(ds *config.DatastoreConfig) {
				ds.AddrEnv = ""
			},
		},
		{
			name: "missing access key",
			mutate: func(ds *config.DatastoreConfig) {
				ds.AccessKeyEnv = ""
			},
		},
		{
			name: "missing secret key",
			mutate: func(ds *config.DatastoreConfig) {
				ds.SecretKeyEnv = ""
			},
		},
		{
			name: "missing bucket",
			mutate: func(ds *config.DatastoreConfig) {
				ds.Bucket = ""
			},
		},
		{
			name: "zero pool",
			mutate: func(ds *config.DatastoreConfig) {
				ds.Pool = 0
			},
		},
	}

	for _, tc := range tests {
		t.Run(
			tc.name,
			func(t *testing.T) {
				candidate := b10MinIOConfig()
				ds := candidate.Datastores["object_main"]

				tc.mutate(&ds)

				candidate.Datastores["object_main"] = ds

				if err := candidate.Validate(); err == nil {
					t.Fatal(
						"incomplete MinIO config was accepted",
					)
				}
			},
		)
	}
}

func TestB10I1AMinIOAllowsOnlyGetAndSet(
	t *testing.T,
) {
	for _, opName := range []string{
		"get",
		"set",
	} {
		t.Run(
			"allow_"+opName,
			func(t *testing.T) {
				cfg := b10MinIOConfig()

				op := cfg.Endpoints[0].Datastore[0]
				op.Op = opName

				cfg.Endpoints[0].Datastore =
					[]config.DatastoreOp{op}

				if err := cfg.Validate(); err != nil {
					t.Fatalf(
						"MinIO %s rejected: %v",
						opName,
						err,
					)
				}
			},
		)
	}

	for _, opName := range []string{
		"query",
		"insert",
	} {
		t.Run(
			"reject_"+opName,
			func(t *testing.T) {
				cfg := b10MinIOConfig()

				op := cfg.Endpoints[0].Datastore[0]
				op.Op = opName

				cfg.Endpoints[0].Datastore =
					[]config.DatastoreOp{op}

				if err := cfg.Validate(); err == nil {
					t.Fatalf(
						"MinIO %s unexpectedly accepted",
						opName,
					)
				}
			},
		)
	}
}

func TestB10I1AMinIOGetUsesGenericBackendWithoutCacheAttribute(
	t *testing.T,
) {
	cfg := b10MinIOConfig()

	minioBackend := &fakeBackend{
		kind:     "minio",
		identity: "minio.internal:9000",
		getFound: true,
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
			"pg_main": &fakeBackend{
				kind:     "postgres",
				identity: "postgres.internal:5432",
			},
			"cache_main": &fakeBackend{
				kind:     "redis",
				identity: "redis.internal:6379",
			},
			"object_main": minioBackend,
		},
		config.NewSampler(1010),
		tp.Tracer("minio-b10"),
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := executor.ExecuteWithResult(
		context.Background(),
		0,
		cfg.Endpoints[0].Datastore,
	)
	if err != nil {
		t.Fatal(err)
	}

	if len(result.Ops) != 1 {
		t.Fatalf(
			"operation results=%d want=1",
			len(result.Ops),
		)
	}

	if result.Ops[0].Found == nil ||
		!*result.Ops[0].Found {
		t.Fatalf(
			"MinIO GET result=%+v want found=true",
			result.Ops[0],
		)
	}

	minioBackend.mu.Lock()
	gets := append(
		[]string(nil),
		minioBackend.gets...,
	)
	minioBackend.mu.Unlock()

	if len(gets) != 1 {
		t.Fatalf(
			"MinIO backend GET calls=%d want=1",
			len(gets),
		)
	}

	spans := recorder.Ended()

	if len(spans) != 1 {
		t.Fatalf(
			"ended spans=%d want=1",
			len(spans),
		)
	}

	span := spans[0]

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
				"MinIO span leaked forbidden attribute %q=%q",
				forbidden,
				value,
			)
		}
	}

	if value, ok := attrValue(
		span,
		"arena.datastore.slot",
	); !ok || value != "d0" {
		t.Fatalf(
			"datastore slot=%q present=%v want d0",
			value,
			ok,
		)
	}

	if _, ok := attrValue(
		span,
		"arena.cache.hit",
	); ok {
		t.Fatal(
			"MinIO GET emitted Redis cache-hit attribute",
		)
	}
}

func TestB10I1ARedisStillEmitsCacheAttribute(
	t *testing.T,
) {
	cfg := datastoreTestConfig()

	op := config.DatastoreOp{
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

	cfg.Endpoints[0].Datastore =
		[]config.DatastoreOp{op}

	redisBackend := &fakeBackend{
		kind:     "redis",
		identity: "redis.internal:6379",
		getFound: true,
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
			"pg_main": &fakeBackend{
				kind:     "postgres",
				identity: "postgres.internal:5432",
			},
			"cache_main": redisBackend,
		},
		config.NewSampler(1011),
		tp.Tracer("redis-preservation-b10"),
	)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := executor.ExecuteWithResult(
		context.Background(),
		0,
		cfg.Endpoints[0].Datastore,
	); err != nil {
		t.Fatal(err)
	}

	spans := recorder.Ended()

	if len(spans) != 1 {
		t.Fatalf(
			"ended spans=%d want=1",
			len(spans),
		)
	}

	if _, ok := attrValue(
		spans[0],
		"arena.cache.hit",
	); !ok {
		t.Fatal(
			"Redis GET lost arena.cache.hit attribute",
		)
	}
}
