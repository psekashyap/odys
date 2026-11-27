package queue

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	amqp "github.com/rabbitmq/amqp091-go"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type fakeRabbitPublishSession struct {
	mu      sync.Mutex
	calls   int
	queue   string
	eventID string
	headers amqp.Table
	payload []byte
	err     error
}

func (f *fakeRabbitPublishSession) PublishConfirmed(
	_ context.Context,
	queue string,
	eventID string,
	headers amqp.Table,
	payload []byte,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++
	f.queue = queue
	f.eventID = eventID
	f.headers = cloneAMQPTable(headers)
	f.payload = append([]byte(nil), payload...)

	return f.err
}

func (f *fakeRabbitPublishSession) PublishPoisonConfirmed(
	_ context.Context,
	queue string,
	headers amqp.Table,
	payload []byte,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++
	f.queue = queue
	f.eventID = ""
	f.headers = cloneAMQPTable(headers)
	f.payload = append([]byte(nil), payload...)

	return f.err
}

type fakeRabbitConsumeSession struct {
	deliveries chan RabbitDelivery

	mu       sync.Mutex
	prepared int
	queue    string
	prefetch int
	acks     int
	ackErr   error
	onAck    func()
}

func (f *fakeRabbitConsumeSession) Prepare(
	queue string,
	prefetch int,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.prepared++
	f.queue = queue
	f.prefetch = prefetch
	return nil
}

func (f *fakeRabbitConsumeSession) Consume(
	_ context.Context,
	_ string,
	_ string,
) (<-chan RabbitDelivery, error) {
	return f.deliveries, nil
}

func (f *fakeRabbitConsumeSession) Ack(
	_ RabbitDelivery,
) error {
	f.mu.Lock()
	f.acks++
	ackErr := f.ackErr
	onAck := f.onAck
	f.mu.Unlock()

	if onAck != nil {
		onAck()
	}

	return ackErr
}

func testTraceIDs() (
	trace.TraceID,
	trace.SpanID,
) {
	return trace.TraceID{
			0x01, 0x02, 0x03, 0x04,
			0x05, 0x06, 0x07, 0x08,
			0x09, 0x0a, 0x0b, 0x0c,
			0x0d, 0x0e, 0x0f, 0x10,
		},
		trace.SpanID{
			0x11, 0x12, 0x13, 0x14,
			0x15, 0x16, 0x17, 0x18,
		}
}

func TestB02R2RabbitPublisherSatisfiesServerPublishShape(
	t *testing.T,
) {
	var _ interface {
		Publish(
			context.Context,
			string,
			config.CallConfig,
			[]byte,
		) bool
	} = (*RabbitPublisher)(nil)
}

func TestB03R2RabbitPublisherInjectsProducerContext(
	t *testing.T,
) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(
			recorder,
		),
	)
	defer func() {
		_ = provider.Shutdown(
			context.Background(),
		)
	}()

	tracer := provider.Tracer(
		"rabbit-test",
	)
	propagator :=
		propagation.TraceContext{}

	traceID, spanID :=
		testTraceIDs()

	parent := trace.NewSpanContext(
		trace.SpanContextConfig{
			TraceID:    traceID,
			SpanID:     spanID,
			TraceFlags: trace.FlagsSampled,
		},
	)

	ctx := trace.ContextWithSpanContext(
		context.Background(),
		parent,
	)

	session :=
		&fakeRabbitPublishSession{}

	publisher :=
		NewRabbitPublisherWithTelemetry(
			session,
			tracer,
			propagator,
		)

	result := publisher.PublishEvent(
		ctx,
		"q0",
		config.CallConfig{
			Target: "queue:orders-events",
			Kind:   "async_publish",
		},
		[]byte("hello"),
	)
	if !result.OK {
		t.Fatalf(
			"publish failed: %v",
			result.Err,
		)
	}
	if result.EventID == "" {
		t.Fatal(
			"publisher returned empty event id",
		)
	}

	session.mu.Lock()
	defer session.mu.Unlock()

	if session.calls != 1 {
		t.Fatalf(
			"publish calls=%d want=1",
			session.calls,
		)
	}
	if session.queue !=
		"orders-events" {
		t.Fatalf(
			"queue=%q want orders-events",
			session.queue,
		)
	}
	if session.eventID !=
		result.EventID {
		t.Fatalf(
			"session event_id=%q want=%q",
			session.eventID,
			result.EventID,
		)
	}
	if rabbitHeaderString(
		session.headers,
		rabbitEventIDHeader,
	) != result.EventID {
		t.Fatal(
			"RabbitMQ headers lost event_id",
		)
	}

	traceparent :=
		rabbitHeaderString(
			session.headers,
			"traceparent",
		)
	if traceparent == "" {
		t.Fatal(
			"RabbitMQ headers missing traceparent",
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
	if span.SpanKind() !=
		trace.SpanKindProducer {
		t.Fatalf(
			"span kind=%v want PRODUCER",
			span.SpanKind(),
		)
	}
	if span.Parent().SpanID() != spanID {
		t.Fatalf(
			"producer parent=%s want=%s",
			span.Parent().SpanID(),
			spanID,
		)
	}
}

func TestB03R2RabbitConsumerExtractsRemoteProducerParent(
	t *testing.T,
) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(
			recorder,
		),
	)
	defer func() {
		_ = provider.Shutdown(
			context.Background(),
		)
	}()

	tracer := provider.Tracer(
		"rabbit-consumer-test",
	)
	propagator :=
		propagation.TraceContext{}

	producerCtx, producerSpan :=
		tracer.Start(
			context.Background(),
			"producer-parent",
			trace.WithSpanKind(
				trace.SpanKindProducer,
			),
		)

	carrier :=
		propagation.MapCarrier{}
	propagator.Inject(
		producerCtx,
		carrier,
	)

	headers := amqp.Table{
		rabbitEventIDHeader: "event-001",
	}
	for key, value := range carrier {
		headers[key] = value
	}

	producerSpanContext :=
		producerSpan.SpanContext()
	producerSpan.End()

	deliveries :=
		make(
			chan RabbitDelivery,
			1,
		)
	deliveries <- RabbitDelivery{
		deliveryTag: 1,
		EventID:     "event-001",
		MessageID:   "event-001",
		Headers:     headers,
		Payload:     []byte("payload"),
	}

	ctx, cancel := context.WithCancel(

		context.Background(),
	)

	defer cancel()

	session :=
		&fakeRabbitConsumeSession{
			deliveries: deliveries,

			onAck: cancel,
		}

	runner :=
		NewRabbitConsumerRunnerWithTelemetry(
			session,
			nil,
			"svc-worker",
			tracer,
			propagator,
		)

	err := runner.Run(
		ctx,
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 1,
			OnError: config.OnErrConfig{
				Retry: 0,
				DLQ:   false,
			},
		},
		func(
			_ context.Context,
			message Message,
		) error {
			if message.EventID !=
				"event-001" {
				t.Fatalf(
					"event_id=%q",
					message.EventID,
				)
			}
			return nil
		},
	)
	if err != nil {
		t.Fatalf(
			"consumer run: %v",
			err,
		)
	}

	session.mu.Lock()
	if session.acks != 1 {
		t.Fatalf(
			"acks=%d want=1",
			session.acks,
		)
	}
	session.mu.Unlock()

	var consumerSpanFound bool

	for _, span := range recorder.Ended() {
		if span.Name() !=
			"queue consume" {
			continue
		}

		consumerSpanFound = true

		if span.SpanKind() !=
			trace.SpanKindConsumer {
			t.Fatalf(
				"span kind=%v want CONSUMER",
				span.SpanKind(),
			)
		}

		parent :=
			span.Parent()

		if parent.TraceID() !=
			producerSpanContext.TraceID() {
			t.Fatalf(
				"consumer trace=%s producer trace=%s",
				parent.TraceID(),
				producerSpanContext.TraceID(),
			)
		}

		if parent.SpanID() !=
			producerSpanContext.SpanID() {
			t.Fatalf(
				"consumer parent=%s producer=%s",
				parent.SpanID(),
				producerSpanContext.SpanID(),
			)
		}

		if !parent.IsRemote() {
			t.Fatal(
				"consumer producer parent is not remote",
			)
		}
	}

	if !consumerSpanFound {
		t.Fatal(
			"rabbitmq CONSUMER span not recorded",
		)
	}
}

func TestB04R2RabbitConsumerRetryBudgetIsFiniteAndDLQThenAck(
	t *testing.T,
) {
	deliveries :=
		make(
			chan RabbitDelivery,
			1,
		)

	deliveries <- RabbitDelivery{
		deliveryTag: 42,
		EventID:     "event-retry",
		MessageID:   "event-retry",
		Headers: amqp.Table{
			rabbitEventIDHeader: "event-retry",
		},
		Payload: []byte("payload"),
	}

	ctx, cancel := context.WithCancel(

		context.Background(),
	)

	defer cancel()

	consumer :=
		&fakeRabbitConsumeSession{
			deliveries: deliveries,

			onAck: cancel,
		}

	dlq :=
		&fakeRabbitPublishSession{}

	runner :=
		NewRabbitConsumerRunner(
			consumer,
			dlq,
			"svc-worker",
		)

	attempts := 0

	err := runner.Run(
		ctx,
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 1,
			OnError: config.OnErrConfig{
				Retry: 2,
				DLQ:   true,
			},
		},
		func(
			context.Context,
			Message,
		) error {
			attempts++
			return errors.New(
				"synthetic handler failure",
			)
		},
	)
	if err != nil {
		t.Fatalf(
			"consumer run: %v",
			err,
		)
	}

	if attempts != 3 {
		t.Fatalf(
			"handler attempts=%d want=3",
			attempts,
		)
	}

	dlq.mu.Lock()
	if dlq.calls != 1 {
		t.Fatalf(
			"DLQ publishes=%d want=1",
			dlq.calls,
		)
	}
	if dlq.queue !=
		"orders-events.dlq" {
		t.Fatalf(
			"DLQ queue=%q",
			dlq.queue,
		)
	}
	if dlq.eventID !=
		"event-retry" {
		t.Fatalf(
			"DLQ event_id=%q",
			dlq.eventID,
		)
	}
	dlq.mu.Unlock()

	consumer.mu.Lock()
	defer consumer.mu.Unlock()

	if consumer.acks != 1 {
		t.Fatalf(
			"original ACK count=%d want=1",
			consumer.acks,
		)
	}
}

func TestB04R2RabbitConsumerDoesNotAckIfDLQPublishFails(
	t *testing.T,
) {
	deliveries :=
		make(
			chan RabbitDelivery,
			1,
		)

	deliveries <- RabbitDelivery{
		deliveryTag: 7,
		EventID:     "event-dlq-fail",
		MessageID:   "event-dlq-fail",
		Headers: amqp.Table{
			rabbitEventIDHeader: "event-dlq-fail",
		},
		Payload: []byte("payload"),
	}
	close(deliveries)

	consumer :=
		&fakeRabbitConsumeSession{
			deliveries: deliveries,
		}

	dlq :=
		&fakeRabbitPublishSession{
			err: errors.New(
				"broker unavailable",
			),
		}

	runner :=
		NewRabbitConsumerRunner(
			consumer,
			dlq,
			"svc-worker",
		)

	err := runner.Run(
		context.Background(),
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 1,
			OnError: config.OnErrConfig{
				Retry: 0,
				DLQ:   true,
			},
		},
		func(
			context.Context,
			Message,
		) error {
			return errors.New(
				"handler failure",
			)
		},
	)
	if err == nil {
		t.Fatal(
			"DLQ publish failure unexpectedly accepted",
		)
	}

	consumer.mu.Lock()
	defer consumer.mu.Unlock()

	if consumer.acks != 0 {
		t.Fatalf(
			"original ACK count=%d want=0 after DLQ failure",
			consumer.acks,
		)
	}
}

func TestB04R2RabbitConsumerPrefetchMatchesBoundedConcurrency(
	t *testing.T,
) {
	deliveries :=
		make(
			chan RabbitDelivery,
		)

	ctx, cancel := context.WithCancel(

		context.Background(),
	)

	cancel()

	session :=
		&fakeRabbitConsumeSession{
			deliveries: deliveries,
		}

	runner :=
		NewRabbitConsumerRunner(
			session,
			nil,
			"svc-worker",
		)

	err := runner.Run(
		ctx,
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 4,
			OnError: config.OnErrConfig{
				Retry: 0,
				DLQ:   false,
			},
		},
		func(
			context.Context,
			Message,
		) error {
			return nil
		},
	)
	if err != nil {
		t.Fatalf(
			"consumer run: %v",
			err,
		)
	}

	session.mu.Lock()
	defer session.mu.Unlock()

	if session.prepared != 1 {
		t.Fatalf(
			"prepare calls=%d want=1",
			session.prepared,
		)
	}
	if session.prefetch != 4 {
		t.Fatalf(
			"prefetch=%d want concurrency=4",
			session.prefetch,
		)
	}
}

func TestB04R3RabbitUnexpectedDeliveryClosureFails(
	t *testing.T,
) {
	deliveries := make(
		chan RabbitDelivery,
	)
	close(deliveries)

	session := &fakeRabbitConsumeSession{
		deliveries: deliveries,
	}

	runner := NewRabbitConsumerRunner(
		session,
		nil,
		"svc-worker",
	)

	err := runner.Run(
		context.Background(),
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 1,
			OnError: config.OnErrConfig{
				Retry: 0,
				DLQ:   false,
			},
		},
		func(
			context.Context,
			Message,
		) error {
			return nil
		},
	)

	if err == nil {
		t.Fatal(
			"unexpected RabbitMQ delivery closure " +
				"was treated as clean shutdown",
		)
	}
}

func TestB04R3RabbitDeliveryClosureDuringShutdownIsClean(
	t *testing.T,
) {
	deliveries := make(
		chan RabbitDelivery,
	)
	close(deliveries)

	session := &fakeRabbitConsumeSession{
		deliveries: deliveries,
	}

	runner := NewRabbitConsumerRunner(
		session,
		nil,
		"svc-worker",
	)

	ctx, cancel := context.WithCancel(
		context.Background(),
	)
	cancel()

	err := runner.Run(
		ctx,
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 1,
			OnError: config.OnErrConfig{
				Retry: 0,
				DLQ:   false,
			},
		},
		func(
			context.Context,
			Message,
		) error {
			return nil
		},
	)

	if err != nil {
		t.Fatalf(
			"requested RabbitMQ shutdown failed: %v",
			err,
		)
	}
}
