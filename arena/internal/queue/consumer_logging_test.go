package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func decodeConsumerLog(
	t *testing.T,
	buffer *bytes.Buffer,
) map[string]any {
	t.Helper()

	body := strings.TrimSpace(buffer.String())
	if body == "" {
		t.Fatal("no consumer JSON log emitted")
	}

	lines := strings.Split(body, "\n")
	if len(lines) != 1 {
		t.Fatalf(
			"consumer emitted %d logs, want exactly 1:\n%s",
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
			"invalid consumer JSON log: %v\n%s",
			err,
			body,
		)
	}

	return got
}

func makeRawMessageFromProducer(
	t *testing.T,
	tp *sdktrace.TracerProvider,
	queueName string,
	eventID string,
) (RawMessage, trace.SpanContext) {
	t.Helper()

	parentCtx, parent := tp.Tracer(
		"consumer-log-producer",
	).Start(
		context.Background(),
		"producer",
		trace.WithSpanKind(trace.SpanKindProducer),
	)

	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(
		parentCtx,
		carrier,
	)

	values := map[string]any{
		fieldPayload: "payload",
		fieldEventID: eventID,
	}

	for key, value := range carrier {
		values[key] = value
	}

	parentSC := parent.SpanContext()
	parent.End()

	return RawMessage{
		ID:     "1-0",
		Values: values,
	}, parentSC
}

func TestQueueConsumerSuccessLogUsesConsumerSpanAndSameProducerTrace(
	t *testing.T,
) {
	const (
		hostileQueue = "orders_consumer_private"
		eventID      = "evt-consumer-success"
	)

	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
	)
	defer func() {
		_ = tp.Shutdown(context.Background())
	}()

	raw, producerSC := makeRawMessageFromProducer(
		t,
		tp,
		hostileQueue,
		eventID,
	)

	store := &queueMetricStore{}

	runner := NewConsumerRunnerWithTelemetry(
		store,
		"svc-014",
		tp.Tracer("queue-consumer-log-test"),
		propagation.TraceContext{},
	)

	cfg := config.Config{
		Consumers: []config.ConsumerConfig{
			{
				Queue:       hostileQueue,
				Concurrency: 1,
				OnError: config.OnErrConfig{
					Retry: 0,
					DLQ:   false,
				},
			},
		},
	}

	slots := config.AssignSlots(cfg)

	var buffer bytes.Buffer

	logger, err := telemetry.NewLogger(
		&buffer,
		"svc-014",
		"worker",
		"v1",
		"sha-consumer-log",
	)
	if err != nil {
		t.Fatal(err)
	}

	runner.SetLogger(
		logger,
		slots,
	)

	err = runner.processMessage(
		context.Background(),
		cfg.Consumers[0],
		"svc-014",
		raw,
		func(ctx context.Context, message Message) error {
			if message.EventID != eventID {
				t.Fatalf(
					"handler event_id=%q, want %q",
					message.EventID,
					eventID,
				)
			}

			if trace.SpanContextFromContext(ctx).TraceID() != producerSC.TraceID() {
				t.Fatal("handler left producer trace")
			}

			return nil
		},
	)
	if err != nil {
		t.Fatalf(
			"process message: %v",
			err,
		)
	}

	got := decodeConsumerLog(t, &buffer)

	expected := map[string]string{
		"event":      "queue_consume",
		"service":    "svc-014",
		"deploy_sha": "sha-consumer-log",
		"event_id":   eventID,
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

	var consumer sdktrace.ReadOnlySpan

	for _, span := range recorder.Ended() {
		if span.SpanKind() == trace.SpanKindConsumer {
			consumer = span
			break
		}
	}

	if consumer == nil {
		t.Fatal("CONSUMER span not found")
	}

	if consumer.SpanContext().TraceID() != producerSC.TraceID() {
		t.Fatalf(
			"consumer trace=%s, producer trace=%s",
			consumer.SpanContext().TraceID(),
			producerSC.TraceID(),
		)
	}

	if consumer.Parent().SpanID() != producerSC.SpanID() {
		t.Fatalf(
			"consumer parent=%s, producer span=%s",
			consumer.Parent().SpanID(),
			producerSC.SpanID(),
		)
	}

	if !consumer.Parent().IsRemote() {
		t.Fatal("consumer parent is not remote producer context")
	}

	if got["trace_id"] != consumer.SpanContext().TraceID().String() {
		t.Fatalf(
			"log trace_id=%v, want consumer trace=%s",
			got["trace_id"],
			consumer.SpanContext().TraceID(),
		)
	}

	if got["span_id"] != consumer.SpanContext().SpanID().String() {
		t.Fatalf(
			"log span_id=%v, want consumer span=%s",
			got["span_id"],
			consumer.SpanContext().SpanID(),
		)
	}

	body := buffer.String()

	if strings.Contains(body, hostileQueue) {
		t.Fatalf(
			"consumer log leaked queue identity %q:\n%s",
			hostileQueue,
			body,
		)
	}

	if _, exists := got["queue"]; exists {
		t.Fatal("consumer log emitted forbidden queue key")
	}
}

func TestQueueConsumerRetriesEmitOneFinalNormalizedLog(
	t *testing.T,
) {
	const (
		hostileQueue = "consumer_retry_private"
		eventID      = "evt-consumer-retry"
		hostileError = "redis consumer_retry_private internal failure"
	)

	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
	)
	defer func() {
		_ = tp.Shutdown(context.Background())
	}()

	raw, producerSC := makeRawMessageFromProducer(
		t,
		tp,
		hostileQueue,
		eventID,
	)

	store := &queueMetricStore{}

	runner := NewConsumerRunnerWithTelemetry(
		store,
		"svc-014",
		tp.Tracer("queue-consumer-retry-log"),
		propagation.TraceContext{},
	)

	cfg := config.Config{
		Consumers: []config.ConsumerConfig{
			{
				Queue:       hostileQueue,
				Concurrency: 1,
				OnError: config.OnErrConfig{
					Retry: 2,
					DLQ:   false,
				},
			},
		},
	}

	var buffer bytes.Buffer

	logger, err := telemetry.NewLogger(
		&buffer,
		"svc-014",
		"worker",
		"v1",
		"sha-consumer-retry",
	)
	if err != nil {
		t.Fatal(err)
	}

	runner.SetLogger(
		logger,
		config.AssignSlots(cfg),
	)

	attempts := 0

	err = runner.processMessage(
		context.Background(),
		cfg.Consumers[0],
		"svc-014",
		raw,
		func(context.Context, Message) error {
			attempts++
			return errors.New(hostileError)
		},
	)
	if err != nil {
		t.Fatalf(
			"bounded retry/drop path returned error: %v",
			err,
		)
	}

	if attempts != 3 {
		t.Fatalf(
			"handler attempts=%d, want retry+1 = 3",
			attempts,
		)
	}

	got := decodeConsumerLog(t, &buffer)

	if got["event"] != "queue_consume" {
		t.Fatalf(
			"event=%v, want queue_consume",
			got["event"],
		)
	}

	if got["queue_slot"] != "q0" {
		t.Fatalf(
			"queue_slot=%v, want q0",
			got["queue_slot"],
		)
	}

	if got["event_id"] != eventID {
		t.Fatalf(
			"event_id=%v, want %q",
			got["event_id"],
			eventID,
		)
	}

	if got["outcome"] != "error" {
		t.Fatalf(
			"outcome=%v, want normalized error",
			got["outcome"],
		)
	}

	var consumers []sdktrace.ReadOnlySpan

	for _, span := range recorder.Ended() {
		if span.SpanKind() == trace.SpanKindConsumer {
			consumers = append(consumers, span)
		}
	}

	if len(consumers) != 3 {
		t.Fatalf(
			"consumer spans=%d, want 3 retry attempts",
			len(consumers),
		)
	}

	lastConsumer := consumers[len(consumers)-1]

	if lastConsumer.SpanContext().TraceID() != producerSC.TraceID() {
		t.Fatal("last consumer attempt left producer trace")
	}

	if got["trace_id"] != lastConsumer.SpanContext().TraceID().String() {
		t.Fatalf(
			"log trace_id=%v, want last consumer trace=%s",
			got["trace_id"],
			lastConsumer.SpanContext().TraceID(),
		)
	}

	if got["span_id"] != lastConsumer.SpanContext().SpanID().String() {
		t.Fatalf(
			"log span_id=%v, want last consumer span=%s",
			got["span_id"],
			lastConsumer.SpanContext().SpanID(),
		)
	}

	body := buffer.String()

	for _, forbiddenValue := range []string{
		hostileQueue,
		hostileError,
	} {
		if strings.Contains(body, forbiddenValue) {
			t.Fatalf(
				"consumer retry log leaked forbidden value %q:\n%s",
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
				"consumer retry log emitted forbidden key %q:\n%s",
				forbiddenKey,
				body,
			)
		}
	}
}
