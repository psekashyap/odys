package queue

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestRedisStreamsIntegrationRoundTrip(t *testing.T) {
	addr := os.Getenv("ARENA_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("ARENA_TEST_REDIS_ADDR not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client := redis.NewClient(&redis.Options{
		Addr: addr,
	})
	defer client.Close()

	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatalf("ping Redis: %v", err)
	}

	store := NewRedisStore(client)

	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
	)
	defer func() {
		_ = tp.Shutdown(context.Background())
	}()

	tracer := tp.Tracer("redis-integration")
	propagator := propagation.TraceContext{}

	queueName := fmt.Sprintf("arena-it-%d", time.Now().UnixNano())
	defer client.Del(context.Background(), queueName, queueName+".dlq")

	publisher := NewPublisherWithTelemetry(
		store,
		tracer,
		propagator,
	)

	requestCtx, requestSpan := tracer.Start(
		ctx,
		"inbound request",
		trace.WithSpanKind(trace.SpanKindServer),
	)

	published := publisher.PublishEvent(
		requestCtx,
		"q0",
		config.CallConfig{
			Target:       "queue:" + queueName,
			Kind:         "async_publish",
			PayloadBytes: 32,
		},
		[]byte("real-redis-payload"),
	)

	requestSpan.End()

	if !published.OK {
		t.Fatalf("publish to Redis: %v", published.Err)
	}
	if published.EventID == "" {
		t.Fatal("published event_id is empty")
	}
	if published.RedisID == "" {
		t.Fatal("published Redis stream ID is empty")
	}

	depth, err := QueueDepth(ctx, store, queueName)
	if err != nil {
		t.Fatalf("queue depth: %v", err)
	}
	if depth != 1 {
		t.Fatalf("queue depth=%d, want 1 after publish", depth)
	}

	producer := endedSpanByName(
		t,
		recorder.Ended(),
		"queue publish",
	)

	runner := NewConsumerRunnerWithTelemetry(
		store,
		"svc-worker",
		tracer,
		propagator,
	)

	consumerCfg := config.ConsumerConfig{
		Queue:       queueName,
		Concurrency: 1,
		OnError: config.OnErrConfig{
			Retry: 0,
			DLQ:   true,
		},
	}

	runCtx, stopRunner := context.WithCancel(ctx)
	defer stopRunner()

	handled := make(chan struct{}, 1)

	var mu sync.Mutex
	var gotEventID string
	var gotPayload string
	var gotTraceID trace.TraceID
	var gotConsumerSpanID trace.SpanID

	runDone := make(chan error, 1)

	go func() {
		runDone <- runner.Run(
			runCtx,
			consumerCfg,
			func(handlerCtx context.Context, message Message) error {
				sc := trace.SpanFromContext(handlerCtx).SpanContext()

				mu.Lock()
				gotEventID = message.EventID
				gotPayload = string(message.Payload)
				gotTraceID = sc.TraceID()
				gotConsumerSpanID = sc.SpanID()
				mu.Unlock()

				select {
				case handled <- struct{}{}:
				default:
				}

				return nil
			},
		)
	}()

	select {
	case <-handled:
	case <-ctx.Done():
		t.Fatalf("consumer did not handle Redis message: %v", ctx.Err())
	}

	// Do not cancel the runner until the message has actually been ACKed.
	// Cancelling from inside the handler could race with XACK.
	ackDeadline := time.Now().Add(3 * time.Second)

	for {
		pending, err := client.XPending(
			ctx,
			queueName,
			"svc-worker",
		).Result()
		if err != nil {
			t.Fatalf("inspect Redis pending entries: %v", err)
		}

		if pending.Count == 0 {
			break
		}

		if time.Now().After(ackDeadline) {
			t.Fatalf(
				"message remained pending after handler success: %d",
				pending.Count,
			)
		}

		time.Sleep(10 * time.Millisecond)
	}

	stopRunner()

	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("consumer runner: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("consumer runner did not stop after cancellation")
	}

	mu.Lock()
	eventID := gotEventID
	payload := gotPayload
	traceID := gotTraceID
	consumerSpanID := gotConsumerSpanID
	mu.Unlock()

	if eventID != published.EventID {
		t.Fatalf(
			"consumed event_id=%q, published=%q",
			eventID,
			published.EventID,
		)
	}

	if payload != "real-redis-payload" {
		t.Fatalf("consumed payload=%q", payload)
	}

	if traceID != producer.SpanContext().TraceID() {
		t.Fatalf(
			"consumer trace_id=%s, producer trace_id=%s",
			traceID,
			producer.SpanContext().TraceID(),
		)
	}

	consumer := endedSpanByName(
		t,
		recorder.Ended(),
		"queue consume",
	)

	if consumer.SpanContext().SpanID() != consumerSpanID {
		t.Fatalf(
			"handler active span=%s, recorded consumer span=%s",
			consumerSpanID,
			consumer.SpanContext().SpanID(),
		)
	}

	if consumer.SpanContext().TraceID() != producer.SpanContext().TraceID() {
		t.Fatal("real Redis round trip broke producer/consumer trace continuity")
	}

	if consumer.Parent().SpanID() != producer.SpanContext().SpanID() {
		t.Fatalf(
			"consumer parent=%s, producer=%s",
			consumer.Parent().SpanID(),
			producer.SpanContext().SpanID(),
		)
	}

	if !consumer.Parent().IsRemote() {
		t.Fatal("real Redis consumer parent is not marked remote")
	}

	dlqDepth, err := QueueDepth(ctx, store, queueName+".dlq")
	if err != nil {
		t.Fatalf("DLQ depth: %v", err)
	}

	if dlqDepth != 0 {
		t.Fatalf("successful Redis message unexpectedly entered DLQ: %d", dlqDepth)
	}
}
