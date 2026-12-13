package queue

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type addedMessage struct {
	stream string
	values map[string]any
}

type fakeStore struct {
	mu       sync.Mutex
	added    []addedMessage
	messages []RawMessage
	acked    []string
	depth    int64
}

func (s *fakeStore) Add(
	_ context.Context,
	stream string,
	values map[string]any,
) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	copyValues := make(map[string]any, len(values))
	for key, value := range values {
		copyValues[key] = value
	}

	s.added = append(s.added, addedMessage{
		stream: stream,
		values: copyValues,
	})

	return fmt.Sprintf("%d-0", len(s.added)), nil
}

func (s *fakeStore) ReadGroup(
	ctx context.Context,
	_ string,
	_ string,
	_ string,
	_ int64,
	_ time.Duration,
) ([]RawMessage, error) {
	s.mu.Lock()

	if len(s.messages) > 0 {
		message := s.messages[0]
		s.messages = s.messages[1:]
		s.mu.Unlock()

		return []RawMessage{message}, nil
	}

	s.mu.Unlock()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(time.Millisecond):
		return nil, nil
	}
}

func (s *fakeStore) Ack(
	_ context.Context,
	_ string,
	_ string,
	ids ...string,
) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.acked = append(s.acked, ids...)
	return int64(len(ids)), nil
}

func (s *fakeStore) CreateGroup(
	context.Context,
	string,
	string,
	string,
) error {
	return nil
}

func (s *fakeStore) Len(
	context.Context,
	string,
) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.depth, nil
}

func asyncCall() config.CallConfig {
	return config.CallConfig{
		Target:       "queue:orders_events",
		Kind:         "async_publish",
		PayloadBytes: 16,
	}
}

func endedSpanByName(
	t *testing.T,
	spans []sdktrace.ReadOnlySpan,
	name string,
) sdktrace.ReadOnlySpan {
	t.Helper()

	for _, span := range spans {
		if span.Name() == name {
			return span
		}
	}

	t.Fatalf("span %q not found", name)
	return nil
}

func TestProducerInjectsProducerSpanContextNotAmbientRequest(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
	)
	defer func() {
		_ = tp.Shutdown(context.Background())
	}()

	tracer := tp.Tracer("queue-test")
	propagator := propagation.TraceContext{}
	store := &fakeStore{}

	publisher := NewPublisherWithTelemetry(
		store,
		tracer,
		propagator,
	)

	requestCtx, requestSpan := tracer.Start(
		context.Background(),
		"inbound request",
		trace.WithSpanKind(trace.SpanKindServer),
	)
	requestSC := requestSpan.SpanContext()

	result := publisher.PublishEvent(
		requestCtx,
		"q0",
		asyncCall(),
		[]byte("payload"),
	)
	requestSpan.End()

	if !result.OK {
		t.Fatalf("publish failed: %v", result.Err)
	}

	store.mu.Lock()
	if len(store.added) != 1 {
		store.mu.Unlock()
		t.Fatalf("published messages=%d, want 1", len(store.added))
	}

	values := make(map[string]any, len(store.added[0].values))
	for key, value := range store.added[0].values {
		values[key] = value
	}
	store.mu.Unlock()

	carrier := propagation.MapCarrier{}
	for key, value := range values {
		if text, ok := value.(string); ok {
			carrier[key] = text
		}
	}

	extracted := propagator.Extract(context.Background(), carrier)
	injectedSC := trace.SpanContextFromContext(extracted)

	if !injectedSC.IsValid() {
		t.Fatal("published carrier did not contain valid trace context")
	}
	if injectedSC.TraceID() != requestSC.TraceID() {
		t.Fatalf(
			"published trace_id=%s, request trace_id=%s",
			injectedSC.TraceID(),
			requestSC.TraceID(),
		)
	}
	if injectedSC.SpanID() == requestSC.SpanID() {
		t.Fatal(
			"published carrier contains ambient request span; expected producer span",
		)
	}

	producer := endedSpanByName(
		t,
		recorder.Ended(),
		"queue publish",
	)

	if producer.Parent().SpanID() != requestSC.SpanID() {
		t.Fatalf(
			"producer parent=%s, want request span=%s",
			producer.Parent().SpanID(),
			requestSC.SpanID(),
		)
	}

	if injectedSC.SpanID() != producer.SpanContext().SpanID() {
		t.Fatalf(
			"carrier span_id=%s, producer span_id=%s",
			injectedSC.SpanID(),
			producer.SpanContext().SpanID(),
		)
	}
}

func TestConsumerUsesRemoteProducerAsParentAndPreservesTrace(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
	)
	defer func() {
		_ = tp.Shutdown(context.Background())
	}()

	tracer := tp.Tracer("queue-test")
	propagator := propagation.TraceContext{}
	store := &fakeStore{}

	publisher := NewPublisherWithTelemetry(
		store,
		tracer,
		propagator,
	)

	requestCtx, requestSpan := tracer.Start(
		context.Background(),
		"inbound request",
		trace.WithSpanKind(trace.SpanKindServer),
	)

	published := publisher.PublishEvent(
		requestCtx,
		"q0",
		asyncCall(),
		[]byte("payload"),
	)

	requestSpan.End()

	if !published.OK {
		t.Fatalf("publish failed: %v", published.Err)
	}

	producer := endedSpanByName(
		t,
		recorder.Ended(),
		"queue publish",
	)

	store.mu.Lock()
	raw := RawMessage{
		ID:     published.RedisID,
		Values: make(map[string]any, len(store.added[0].values)),
	}
	for key, value := range store.added[0].values {
		raw.Values[key] = value
	}
	store.mu.Unlock()

	runner := NewConsumerRunnerWithTelemetry(
		store,
		"svc-worker",
		tracer,
		propagator,
	)

	cfg := config.ConsumerConfig{
		Queue:       "orders_events",
		Concurrency: 1,
		OnError: config.OnErrConfig{
			Retry: 0,
			DLQ:   true,
		},
	}

	var handlerTraceID trace.TraceID
	var handlerSpanID trace.SpanID

	err := runner.processMessage(
		context.Background(),
		cfg,
		"svc-worker",
		raw,
		func(ctx context.Context, _ Message) error {
			consumerSC := trace.SpanFromContext(ctx).SpanContext()

			handlerTraceID = consumerSC.TraceID()
			handlerSpanID = consumerSC.SpanID()

			_, child := tracer.Start(
				ctx,
				"post-consume downstream",
				trace.WithSpanKind(trace.SpanKindClient),
			)
			child.End()

			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	spans := recorder.Ended()

	consumer := endedSpanByName(
		t,
		spans,
		"queue consume",
	)
	child := endedSpanByName(
		t,
		spans,
		"post-consume downstream",
	)

	if consumer.SpanContext().TraceID() != producer.SpanContext().TraceID() {
		t.Fatalf(
			"consumer trace_id=%s, producer trace_id=%s",
			consumer.SpanContext().TraceID(),
			producer.SpanContext().TraceID(),
		)
	}

	if consumer.Parent().SpanID() != producer.SpanContext().SpanID() {
		t.Fatalf(
			"consumer parent=%s, producer span_id=%s",
			consumer.Parent().SpanID(),
			producer.SpanContext().SpanID(),
		)
	}

	if !consumer.Parent().IsRemote() {
		t.Fatal("consumer producer-parent context is not marked remote")
	}

	if handlerTraceID != producer.SpanContext().TraceID() {
		t.Fatalf(
			"handler trace_id=%s, producer trace_id=%s",
			handlerTraceID,
			producer.SpanContext().TraceID(),
		)
	}

	if handlerSpanID != consumer.SpanContext().SpanID() {
		t.Fatalf(
			"handler active span=%s, consumer span=%s",
			handlerSpanID,
			consumer.SpanContext().SpanID(),
		)
	}

	if child.SpanContext().TraceID() != producer.SpanContext().TraceID() {
		t.Fatal("post-consume child left producer trace")
	}

	if child.Parent().SpanID() != consumer.SpanContext().SpanID() {
		t.Fatalf(
			"post-consume parent=%s, consumer span=%s",
			child.Parent().SpanID(),
			consumer.SpanContext().SpanID(),
		)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.acked) != 1 || store.acked[0] != raw.ID {
		t.Fatalf("acked=%v, want [%s]", store.acked, raw.ID)
	}
}

func TestQueueDepthUsesStore(t *testing.T) {
	store := &fakeStore{depth: 17}

	got, err := QueueDepth(
		context.Background(),
		store,
		"orders_events",
	)
	if err != nil {
		t.Fatal(err)
	}

	if got != 17 {
		t.Fatalf("queue depth=%d, want 17", got)
	}
}

func TestConsumerRetryBudgetThenDLQAndAck(t *testing.T) {
	store := &fakeStore{}

	runner := NewConsumerRunnerWithTelemetry(
		store,
		"svc-worker",
		trace.NewNoopTracerProvider().Tracer("queue-test"),
		propagation.TraceContext{},
	)

	cfg := config.ConsumerConfig{
		Queue:       "orders_events",
		Concurrency: 1,
		OnError: config.OnErrConfig{
			Retry: 2,
			DLQ:   true,
		},
	}

	raw := RawMessage{
		ID: "1-0",
		Values: map[string]any{
			fieldEventID: "evt-123",
			fieldPayload: "payload",
		},
	}

	var attempts int

	err := runner.processMessage(
		context.Background(),
		cfg,
		"svc-worker",
		raw,
		func(context.Context, Message) error {
			attempts++
			return fmt.Errorf("synthetic failure")
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	// retry=2 means exactly 1 initial attempt + 2 retries.
	if attempts != 3 {
		t.Fatalf("handler attempts=%d, want 3", attempts)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.added) != 1 {
		t.Fatalf("DLQ publishes=%d, want 1", len(store.added))
	}

	dlq := store.added[0]

	if dlq.stream != "orders_events.dlq" {
		t.Fatalf("DLQ stream=%q, want orders_events.dlq", dlq.stream)
	}

	if got := stringValue(dlq.values[fieldEventID]); got != "evt-123" {
		t.Fatalf("DLQ event_id=%q, want evt-123", got)
	}

	if got := stringValue(dlq.values["source_message_id"]); got != raw.ID {
		t.Fatalf("DLQ source_message_id=%q, want %q", got, raw.ID)
	}

	if len(store.acked) != 1 || store.acked[0] != raw.ID {
		t.Fatalf("acked=%v, want [%s]", store.acked, raw.ID)
	}
}

func TestConsumerSuccessDoesNotDLQ(t *testing.T) {
	store := &fakeStore{}

	runner := NewConsumerRunnerWithTelemetry(
		store,
		"svc-worker",
		trace.NewNoopTracerProvider().Tracer("queue-test"),
		propagation.TraceContext{},
	)

	cfg := config.ConsumerConfig{
		Queue:       "orders_events",
		Concurrency: 1,
		OnError: config.OnErrConfig{
			Retry: 3,
			DLQ:   true,
		},
	}

	raw := RawMessage{
		ID: "2-0",
		Values: map[string]any{
			fieldEventID: "evt-ok",
			fieldPayload: "payload",
		},
	}

	var attempts int

	err := runner.processMessage(
		context.Background(),
		cfg,
		"svc-worker",
		raw,
		func(context.Context, Message) error {
			attempts++
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if attempts != 1 {
		t.Fatalf("successful handler attempts=%d, want 1", attempts)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.added) != 0 {
		t.Fatalf("successful message produced %d DLQ writes", len(store.added))
	}

	if len(store.acked) != 1 || store.acked[0] != raw.ID {
		t.Fatalf("acked=%v, want [%s]", store.acked, raw.ID)
	}
}

func TestConsumerFiniteFailureWithoutDLQAcksAndStops(t *testing.T) {
	store := &fakeStore{}

	runner := NewConsumerRunnerWithTelemetry(
		store,
		"svc-worker",
		trace.NewNoopTracerProvider().Tracer("queue-test"),
		propagation.TraceContext{},
	)

	cfg := config.ConsumerConfig{
		Queue:       "orders_events",
		Concurrency: 1,
		OnError: config.OnErrConfig{
			Retry: 1,
			DLQ:   false,
		},
	}

	raw := RawMessage{
		ID: "3-0",
		Values: map[string]any{
			fieldEventID: "evt-drop",
			fieldPayload: "payload",
		},
	}

	var attempts int

	err := runner.processMessage(
		context.Background(),
		cfg,
		"svc-worker",
		raw,
		func(context.Context, Message) error {
			attempts++
			return fmt.Errorf("synthetic failure")
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if attempts != 2 {
		t.Fatalf("handler attempts=%d, want 2", attempts)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.added) != 0 {
		t.Fatalf("DLQ disabled but writes=%d", len(store.added))
	}

	if len(store.acked) != 1 || store.acked[0] != raw.ID {
		t.Fatalf("acked=%v, want [%s]", store.acked, raw.ID)
	}
}

func TestConsumerRunConcurrencyIsBounded(t *testing.T) {
	const (
		concurrency  = 3
		messageCount = 9
	)

	store := &fakeStore{}

	for i := 0; i < messageCount; i++ {
		store.messages = append(store.messages, RawMessage{
			ID: fmt.Sprintf("%d-0", i+1),
			Values: map[string]any{
				fieldEventID: fmt.Sprintf("evt-%d", i+1),
				fieldPayload: "payload",
			},
		})
	}

	runner := NewConsumerRunnerWithTelemetry(
		store,
		"svc-worker",
		trace.NewNoopTracerProvider().Tracer("queue-test"),
		propagation.TraceContext{},
	)

	cfg := config.ConsumerConfig{
		Queue:       "orders_events",
		Concurrency: concurrency,
		OnError: config.OnErrConfig{
			Retry: 0,
			DLQ:   true,
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var current int
	var maximum int
	var completed int
	var mu sync.Mutex

	release := make(chan struct{})
	reachedLimit := make(chan struct{})
	var reachedOnce sync.Once

	done := make(chan error, 1)

	go func() {
		done <- runner.Run(
			ctx,
			cfg,
			func(context.Context, Message) error {
				mu.Lock()

				current++
				if current > maximum {
					maximum = current
				}

				if current == concurrency {
					reachedOnce.Do(func() {
						close(reachedLimit)
					})
				}

				mu.Unlock()

				<-release

				mu.Lock()
				current--
				completed++
				if completed == messageCount {
					cancel()
				}
				mu.Unlock()

				return nil
			},
		)
	}()

	select {
	case <-reachedLimit:
	case <-time.After(2 * time.Second):
		cancel()
		close(release)
		<-done

		mu.Lock()
		got := maximum
		mu.Unlock()

		t.Fatalf(
			"consumer never reached configured concurrency; max=%d want=%d",
			got,
			concurrency,
		)
	}

	mu.Lock()
	if maximum > concurrency {
		got := maximum
		mu.Unlock()
		cancel()
		close(release)
		<-done

		t.Fatalf(
			"consumer exceeded configured concurrency: max=%d configured=%d",
			got,
			concurrency,
		)
	}
	mu.Unlock()

	close(release)

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("consumer runner did not stop after cancellation")
	}

	mu.Lock()
	gotMaximum := maximum
	gotCompleted := completed
	mu.Unlock()

	if gotMaximum != concurrency {
		t.Fatalf(
			"max handler concurrency=%d, want exactly %d",
			gotMaximum,
			concurrency,
		)
	}

	if gotCompleted != messageCount {
		t.Fatalf(
			"completed messages=%d, want %d",
			gotCompleted,
			messageCount,
		)
	}

	store.mu.Lock()
	acked := len(store.acked)
	store.mu.Unlock()

	if acked != messageCount {
		t.Fatalf("acked messages=%d, want %d", acked, messageCount)
	}
}
