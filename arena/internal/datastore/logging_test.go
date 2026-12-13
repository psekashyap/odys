package datastore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type loggingTestBackend struct {
	kind     string
	identity string
	queryErr error
}

func (b *loggingTestBackend) Kind() string {
	return b.kind
}

func (b *loggingTestBackend) Identity() string {
	return b.identity
}

func (b *loggingTestBackend) Query(context.Context, int) error {
	return b.queryErr
}

func (b *loggingTestBackend) Insert(context.Context, int) error {
	return nil
}

func (b *loggingTestBackend) Get(context.Context, string) (bool, error) {
	return true, nil
}

func (b *loggingTestBackend) Set(context.Context, string, []byte) error {
	return nil
}

func (b *loggingTestBackend) Close() error {
	return nil
}

func decodeDatastoreLog(
	t *testing.T,
	buffer *bytes.Buffer,
) map[string]any {
	t.Helper()

	body := strings.TrimSpace(buffer.String())
	if body == "" {
		t.Fatal("no datastore JSON log emitted")
	}

	lines := strings.Split(body, "\n")
	if len(lines) != 1 {
		t.Fatalf(
			"datastore operation emitted %d logs, want 1:\n%s",
			len(lines),
			body,
		)
	}

	var got map[string]any
	if err := json.Unmarshal(
		[]byte(lines[0]),
		&got,
	); err != nil {
		t.Fatalf(
			"invalid datastore JSON log: %v\n%s",
			err,
			body,
		)
	}

	return got
}

func datastoreLoggingConfig(ref string) config.Config {
	return config.Config{
		Service: config.ServiceConfig{
			Name:      "svc-014",
			Role:      "mid",
			Version:   "v1",
			DeploySHA: "sha-datastore-log",
		},
		Server: config.ServerConfig{
			Port:          8080,
			MaxConcurrent: 10,
		},
		Endpoints: []config.EndpointConfig{
			{
				Path:   "/work",
				Weight: 1,
				Datastore: []config.DatastoreOp{
					{
						Ref: ref,
						Op:  "query",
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
				},
			},
		},
		Datastores: map[string]config.DatastoreConfig{
			ref: {
				Kind:   "postgres",
				DSNEnv: "IGNORED",
				Pool:   2,
			},
		},
	}
}

func TestDatastoreSuccessLogUsesLocalSlotAndClientSpanCorrelation(
	t *testing.T,
) {
	const (
		hostileRef      = "pg_private_primary"
		hostileIdentity = "postgres.private.internal:5432"
	)

	cfg := datastoreLoggingConfig(hostileRef)

	backend := &loggingTestBackend{
		kind:     "postgres",
		identity: hostileIdentity,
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
			hostileRef: backend,
		},
		config.NewSampler(450),
		tp.Tracer("datastore-log-test"),
	)
	if err != nil {
		t.Fatal(err)
	}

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

	executor.SetLogger(logger)

	ctx := telemetry.WithCorrelation(
		context.Background(),
		telemetry.Correlation{
			RequestID: "req-datastore-1",
			OrderID:   "order-123",
		},
	)

	if err := executor.Execute(
		ctx,
		0,
		cfg.Endpoints[0].Datastore,
	); err != nil {
		t.Fatalf("execute datastore query: %v", err)
	}

	got := decodeDatastoreLog(t, &buffer)

	expected := map[string]string{
		"event":          "datastore_op",
		"service":        "svc-014",
		"deploy_sha":     "sha-datastore-log",
		"request_id":     "req-datastore-1",
		"order_id":       "order-123",
		"datastore_slot": "d0",
		"kind":           "postgres",
		"op":             "query",
		"outcome":        "ok",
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

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf(
			"ended datastore spans=%d, want 1",
			len(spans),
		)
	}

	if got["trace_id"] != spans[0].SpanContext().TraceID().String() {
		t.Fatalf(
			"log trace_id=%v, want datastore trace %s",
			got["trace_id"],
			spans[0].SpanContext().TraceID(),
		)
	}

	if got["span_id"] != spans[0].SpanContext().SpanID().String() {
		t.Fatalf(
			"log span_id=%v, want datastore CLIENT span %s",
			got["span_id"],
			spans[0].SpanContext().SpanID(),
		)
	}

	body := buffer.String()

	for _, forbidden := range []string{
		hostileRef,
		hostileIdentity,
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf(
				"datastore success log leaked identity %q:\n%s",
				forbidden,
				body,
			)
		}
	}
}

func TestDatastoreFailureLogNormalizesErrorAndLeaksNoResourceIdentity(
	t *testing.T,
) {
	const (
		hostileRef      = "pg_failure_secret"
		hostileIdentity = "db.failure.private:5432"
		hostileError    = "dial tcp db.failure.private:5432 connection refused"
	)

	cfg := datastoreLoggingConfig(hostileRef)

	backend := &loggingTestBackend{
		kind:     "postgres",
		identity: hostileIdentity,
		queryErr: errors.New(hostileError),
	}

	executor, err := NewExecutor(
		cfg,
		map[string]Backend{
			hostileRef: backend,
		},
		config.NewSampler(451),
	)
	if err != nil {
		t.Fatal(err)
	}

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

	executor.SetLogger(logger)

	ctx := telemetry.WithCorrelation(
		context.Background(),
		telemetry.Correlation{
			RequestID: "req-datastore-failure",
		},
	)

	err = executor.Execute(
		ctx,
		0,
		cfg.Endpoints[0].Datastore,
	)
	if err == nil {
		t.Fatal("failing datastore query unexpectedly succeeded")
	}

	got := decodeDatastoreLog(t, &buffer)

	if got["datastore_slot"] != "d0" {
		t.Fatalf(
			"datastore_slot=%v, want d0",
			got["datastore_slot"],
		)
	}

	if got["outcome"] != "error" {
		t.Fatalf(
			"outcome=%v, want normalized error",
			got["outcome"],
		)
	}

	body := buffer.String()

	for _, forbiddenValue := range []string{
		hostileRef,
		hostileIdentity,
		hostileError,
		"dial tcp",
		"connection refused",
	} {
		if strings.Contains(body, forbiddenValue) {
			t.Fatalf(
				"datastore failure log leaked forbidden value %q:\n%s",
				forbiddenValue,
				body,
			)
		}
	}

	for _, forbiddenKey := range []string{
		"datastore",
		"server.address",
		"error",
		"error_message",
		"root_cause",
		"fault",
		"url",
	} {
		if _, exists := got[forbiddenKey]; exists {
			t.Fatalf(
				"datastore failure log emitted forbidden key %q:\n%s",
				forbiddenKey,
				body,
			)
		}
	}
}
