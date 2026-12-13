package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type publisherLogStore struct {
	addErr error
	depth  int64
}

func (s *publisherLogStore) Add(
	context.Context,
	string,
	map[string]any,
) (string, error) {
	if s.addErr != nil {
		return "", s.addErr
	}

	return "1-0", nil
}

func (s *publisherLogStore) ReadGroup(
	context.Context,
	string,
	string,
	string,
	int64,
	time.Duration,
) ([]RawMessage, error) {
	return nil, nil
}

func (s *publisherLogStore) Ack(
	context.Context,
	string,
	string,
	...string,
) (int64, error) {
	return 1, nil
}

func (s *publisherLogStore) CreateGroup(
	context.Context,
	string,
	string,
	string,
) error {
	return nil
}

func (s *publisherLogStore) Len(
	context.Context,
	string,
) (int64, error) {
	return s.depth, nil
}

func decodePublisherLog(
	t *testing.T,
	buffer *bytes.Buffer,
) map[string]any {
	t.Helper()

	body := strings.TrimSpace(buffer.String())
	if body == "" {
		t.Fatal("no publisher JSON log emitted")
	}

	lines := strings.Split(body, "\n")
	if len(lines) != 1 {
		t.Fatalf(
			"publisher emitted %d logs, want 1:\n%s",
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
			"invalid publisher JSON log: %v\n%s",
			err,
			body,
		)
	}

	return got
}

func TestQueuePublishSuccessLogUsesProducerSpanAndSafeIdentifiers(
	t *testing.T,
) {
	const hostileQueue = "orders_private_events"

	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
	)
	defer func() {
		_ = tp.Shutdown(context.Background())
	}()

	store := &publisherLogStore{
		depth: 3,
	}

	publisher := NewPublisherWithTelemetry(
		store,
		tp.Tracer("queue-publisher-log-test"),
		propagation.TraceContext{},
	)

	var buffer bytes.Buffer

	logger, err := telemetry.NewLogger(
		&buffer,
		"svc-014",
		"mid",
		"v1",
		"sha-queue-publish",
	)
	if err != nil {
		t.Fatal(err)
	}

	publisher.SetLogger(logger)

	rootCtx, root := tp.Tracer(
		"queue-publisher-log-test",
	).Start(
		context.Background(),
		"request",
		trace.WithSpanKind(trace.SpanKindServer),
	)

	rootCtx = telemetry.WithCorrelation(
		rootCtx,
		telemetry.Correlation{
			RequestID: "req-publish-1",
			OrderID:   "order-777",
		},
	)

	result := publisher.PublishEvent(
		rootCtx,
		"q0",
		config.CallConfig{
			Target: "queue:" + hostileQueue,
			Kind:   "async_publish",
		},
		[]byte("payload"),
	)

	root.End()

	if !result.OK {
		t.Fatalf(
			"publish failed: %v",
			result.Err,
		)
	}

	if result.EventID == "" {
		t.Fatal("publish event_id is empty")
	}

	got := decodePublisherLog(t, &buffer)

	expected := map[string]string{
		"event":      "queue_publish",
		"service":    "svc-014",
		"deploy_sha": "sha-queue-publish",
		"request_id": "req-publish-1",
		"order_id":   "order-777",
		"event_id":   result.EventID,
		"queue_slot": "q0",
		"outcome":    "ok",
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

	var producer sdktrace.ReadOnlySpan

	for _, span := range recorder.Ended() {
		if span.SpanKind() == trace.SpanKindProducer {
			producer = span
			break
		}
	}

	if producer == nil {
		t.Fatal("PRODUCER span not found")
	}

	if got["trace_id"] != producer.SpanContext().TraceID().String() {
		t.Fatalf(
			"log trace_id=%v, want producer trace=%s",
			got["trace_id"],
			producer.SpanContext().TraceID(),
		)
	}

	if got["span_id"] != producer.SpanContext().SpanID().String() {
		t.Fatalf(
			"log span_id=%v, want producer span=%s",
			got["span_id"],
			producer.SpanContext().SpanID(),
		)
	}

	if producer.Parent().SpanID() != root.SpanContext().SpanID() {
		t.Fatalf(
			"producer parent=%s, want request=%s",
			producer.Parent().SpanID(),
			root.SpanContext().SpanID(),
		)
	}

	body := buffer.String()

	if strings.Contains(body, hostileQueue) {
		t.Fatalf(
			"publisher log leaked queue identity %q:\n%s",
			hostileQueue,
			body,
		)
	}

	if _, exists := got["queue"]; exists {
		t.Fatal("publisher log emitted forbidden queue key")
	}
}

func TestQueuePublishFailureLogNormalizesErrorAndLeaksNoStreamIdentity(
	t *testing.T,
) {
	const (
		hostileQueue = "queue_failure_private"
		hostileError = "WRONGTYPE on queue_failure_private redis.internal:6379"
	)

	store := &publisherLogStore{
		addErr: errors.New(hostileError),
	}

	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
	)
	defer func() {
		_ = tp.Shutdown(context.Background())
	}()

	publisher := NewPublisherWithTelemetry(
		store,
		tp.Tracer("queue-publisher-failure-log"),
		propagation.TraceContext{},
	)

	var buffer bytes.Buffer

	logger, err := telemetry.NewLogger(
		&buffer,
		"svc-014",
		"mid",
		"v1",
		"sha-queue-publish-fail",
	)
	if err != nil {
		t.Fatal(err)
	}

	publisher.SetLogger(logger)

	ctx := telemetry.WithCorrelation(
		context.Background(),
		telemetry.Correlation{
			RequestID: "req-publish-failure",
		},
	)

	result := publisher.PublishEvent(
		ctx,
		"q4",
		config.CallConfig{
			Target: "queue:" + hostileQueue,
			Kind:   "async_publish",
		},
		[]byte("payload"),
	)

	if result.OK {
		t.Fatal("failing XADD unexpectedly succeeded")
	}

	if result.EventID == "" {
		t.Fatal("failed XADD should retain generated event_id")
	}

	got := decodePublisherLog(t, &buffer)

	if got["queue_slot"] != "q4" {
		t.Fatalf(
			"queue_slot=%v, want q4",
			got["queue_slot"],
		)
	}

	if got["outcome"] != "error" {
		t.Fatalf(
			"outcome=%v, want normalized error",
			got["outcome"],
		)
	}

	if got["event_id"] != result.EventID {
		t.Fatalf(
			"event_id=%v, want %q",
			got["event_id"],
			result.EventID,
		)
	}

	if got["request_id"] != "req-publish-failure" {
		t.Fatalf(
			"request_id=%v, want req-publish-failure",
			got["request_id"],
		)
	}

	body := buffer.String()

	for _, forbiddenValue := range []string{
		hostileQueue,
		hostileError,
		"redis.internal:6379",
		"WRONGTYPE",
	} {
		if strings.Contains(body, forbiddenValue) {
			t.Fatalf(
				"publisher failure log leaked forbidden value %q:\n%s",
				forbiddenValue,
				body,
			)
		}
	}

	for _, forbiddenKey := range []string{
		"queue",
		"error",
		"error_message",
		"root_cause",
		"fault",
		"url",
		"server.address",
	} {
		if _, exists := got[forbiddenKey]; exists {
			t.Fatalf(
				"publisher failure log emitted forbidden key %q:\n%s",
				forbiddenKey,
				body,
			)
		}
	}
}
