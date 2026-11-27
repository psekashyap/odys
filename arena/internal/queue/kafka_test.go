package queue

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type fakeKafkaPublishSession struct {
	mu      sync.Mutex
	records []*kgo.Record
	err     error
}

func (s *fakeKafkaPublishSession) PublishSync(
	_ context.Context,
	record *kgo.Record,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.err != nil {
		return s.err
	}

	copyRecord := &kgo.Record{
		Topic:     record.Topic,
		Partition: record.Partition,
		Offset:    record.Offset,
		Key:       bytes.Clone(record.Key),
		Value:     bytes.Clone(record.Value),
	}

	for _, header := range record.Headers {
		copyRecord.Headers = append(
			copyRecord.Headers,
			kgo.RecordHeader{
				Key: header.Key,
				Value: bytes.Clone(
					header.Value,
				),
			},
		)
	}

	s.records = append(
		s.records,
		copyRecord,
	)

	return nil
}

type fakeKafkaConsumeSession struct {
	mu sync.Mutex

	records []*kgo.Record
	index   int

	commits []*kgo.Record
	allows  int

	commitErr error
	onCommit  func()
}

func (s *fakeKafkaConsumeSession) Poll(
	ctx context.Context,
) (*kgo.Record, error) {
	s.mu.Lock()

	if s.index < len(s.records) {
		record := s.records[s.index]
		s.index++
		s.mu.Unlock()

		return record, nil
	}

	s.mu.Unlock()

	<-ctx.Done()

	return nil, ctx.Err()
}

func (s *fakeKafkaConsumeSession) Commit(
	_ context.Context,
	record *kgo.Record,
) error {
	s.mu.Lock()

	if s.commitErr != nil {
		err := s.commitErr
		s.mu.Unlock()
		return err
	}

	s.commits = append(
		s.commits,
		record,
	)

	onCommit := s.onCommit

	s.mu.Unlock()

	if onCommit != nil {
		onCommit()
	}

	return nil
}

func (s *fakeKafkaConsumeSession) AllowRebalance() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.allows++
}

func kafkaTestHeader(
	headers []kgo.RecordHeader,
	name string,
) string {
	for _, header := range headers {
		if header.Key == name {
			return string(header.Value)
		}
	}

	return ""
}

func TestB06K1KafkaPublisherSatisfiesServerPublishShape(
	t *testing.T,
) {
	var _ interface {
		Publish(
			context.Context,
			string,
			config.CallConfig,
			[]byte,
		) bool
	} = (*KafkaPublisher)(nil)
}

func TestB07K1KafkaPublisherInjectsProducerContext(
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
		"kafka-publisher-test",
	)

	propagator :=
		propagation.TraceContext{}

	parentCtx, parentSpan :=
		tracer.Start(
			context.Background(),
			"parent",
		)

	parentSpanContext :=
		parentSpan.SpanContext()

	session :=
		&fakeKafkaPublishSession{}

	publisher :=
		NewKafkaPublisherWithTelemetry(
			session,
			tracer,
			propagator,
		)

	result := publisher.PublishEvent(
		parentCtx,
		"q0",
		config.CallConfig{
			Kind:   "async_publish",
			Target: "queue:orders-events",
		},
		[]byte("payload"),
	)

	parentSpan.End()

	if !result.OK {
		t.Fatalf(
			"Kafka publish failed: %v",
			result.Err,
		)
	}

	if result.EventID == "" {
		t.Fatal(
			"Kafka publisher returned empty event_id",
		)
	}

	session.mu.Lock()
	defer session.mu.Unlock()

	if len(session.records) != 1 {
		t.Fatalf(
			"Kafka records=%d want=1",
			len(session.records),
		)
	}

	record := session.records[0]

	if record.Topic != "orders-events" {
		t.Fatalf(
			"Kafka topic=%q",
			record.Topic,
		)
	}

	if kafkaTestHeader(
		record.Headers,
		kafkaEventIDHeader,
	) != result.EventID {
		t.Fatal(
			"Kafka record lost event_id",
		)
	}

	if kafkaTestHeader(
		record.Headers,
		"traceparent",
	) == "" {
		t.Fatal(
			"Kafka record missing traceparent",
		)
	}

	foundProducer := false

	for _, span := range recorder.Ended() {
		if span.Name() != "queue publish" {
			continue
		}

		foundProducer = true

		if span.SpanKind() !=
			trace.SpanKindProducer {
			t.Fatalf(
				"Kafka span kind=%v want PRODUCER",
				span.SpanKind(),
			)
		}

		if span.Parent().SpanID() !=
			parentSpanContext.SpanID() {
			t.Fatalf(
				"Kafka producer parent=%s want=%s",
				span.Parent().SpanID(),
				parentSpanContext.SpanID(),
			)
		}
	}

	if !foundProducer {
		t.Fatal(
			"Kafka PRODUCER span not recorded",
		)
	}
}

func TestB07K1KafkaConsumerExtractsRemoteProducerParent(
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
		"kafka-consumer-test",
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

	carrier := propagation.MapCarrier{}

	propagator.Inject(
		producerCtx,
		carrier,
	)

	producerSpanContext :=
		producerSpan.SpanContext()

	producerSpan.End()

	headers := []kgo.RecordHeader{
		{
			Key:   kafkaEventIDHeader,
			Value: []byte("event-001"),
		},
	}

	for key, value := range carrier {
		headers = append(
			headers,
			kgo.RecordHeader{
				Key:   key,
				Value: []byte(value),
			},
		)
	}

	ctx, cancel :=
		context.WithCancel(
			context.Background(),
		)
	defer cancel()

	session :=
		&fakeKafkaConsumeSession{
			records: []*kgo.Record{
				{
					Topic:     "orders-events",
					Partition: 0,
					Offset:    12,
					Headers:   headers,
					Value:     []byte("payload"),
				},
			},
			onCommit: cancel,
		}

	runner :=
		NewKafkaConsumerRunnerWithTelemetry(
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
		},
		func(
			_ context.Context,
			message Message,
		) error {
			if message.EventID !=
				"event-001" {
				t.Fatalf(
					"Kafka event_id=%q",
					message.EventID,
				)
			}

			return nil
		},
	)
	if err != nil {
		t.Fatalf(
			"Kafka consumer run: %v",
			err,
		)
	}

	session.mu.Lock()

	if len(session.commits) != 1 {
		t.Fatalf(
			"Kafka commits=%d want=1",
			len(session.commits),
		)
	}

	session.mu.Unlock()

	foundConsumer := false

	for _, span := range recorder.Ended() {
		if span.Name() != "queue consume" {
			continue
		}

		foundConsumer = true

		if span.SpanKind() !=
			trace.SpanKindConsumer {
			t.Fatalf(
				"Kafka span kind=%v want CONSUMER",
				span.SpanKind(),
			)
		}

		parent := span.Parent()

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
				"Kafka consumer producer parent is not remote",
			)
		}
	}

	if !foundConsumer {
		t.Fatal(
			"Kafka CONSUMER span not recorded",
		)
	}
}

func TestB08K1KafkaRetryBudgetFiniteDLQThenCommit(
	t *testing.T,
) {
	ctx, cancel :=
		context.WithCancel(
			context.Background(),
		)
	defer cancel()

	record := &kgo.Record{
		Topic:     "orders-events",
		Partition: 0,
		Offset:    42,
		Headers: []kgo.RecordHeader{
			{
				Key:   kafkaEventIDHeader,
				Value: []byte("event-retry"),
			},
		},
		Value: []byte("payload"),
	}

	session :=
		&fakeKafkaConsumeSession{
			records: []*kgo.Record{
				record,
			},
			onCommit: cancel,
		}

	dlq :=
		&fakeKafkaPublishSession{}

	runner :=
		NewKafkaConsumerRunner(
			session,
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
			"Kafka retry run: %v",
			err,
		)
	}

	if attempts != 3 {
		t.Fatalf(
			"Kafka attempts=%d want=3",
			attempts,
		)
	}

	dlq.mu.Lock()

	if len(dlq.records) != 1 {
		t.Fatalf(
			"Kafka DLQ publishes=%d want=1",
			len(dlq.records),
		)
	}

	dlqRecord := dlq.records[0]

	if dlqRecord.Topic !=
		"orders-events.dlq" {
		t.Fatalf(
			"Kafka DLQ topic=%q",
			dlqRecord.Topic,
		)
	}

	if kafkaTestHeader(
		dlqRecord.Headers,
		kafkaEventIDHeader,
	) != "event-retry" {
		t.Fatal(
			"Kafka DLQ lost event_id",
		)
	}

	if kafkaTestHeader(
		dlqRecord.Headers,
		kafkaSourceTopicHeader,
	) != "orders-events" {
		t.Fatal(
			"Kafka DLQ lost source topic",
		)
	}

	if kafkaTestHeader(
		dlqRecord.Headers,
		kafkaSourcePartitionHeader,
	) != "0" {
		t.Fatal(
			"Kafka DLQ lost source partition",
		)
	}

	if kafkaTestHeader(
		dlqRecord.Headers,
		kafkaSourceOffsetHeader,
	) != "42" {
		t.Fatal(
			"Kafka DLQ lost source offset",
		)
	}

	dlq.mu.Unlock()

	session.mu.Lock()
	defer session.mu.Unlock()

	if len(session.commits) != 1 {
		t.Fatalf(
			"Kafka original commits=%d want=1",
			len(session.commits),
		)
	}
}

func TestB08K1KafkaDoesNotCommitWhenDLQPublishFails(
	t *testing.T,
) {
	session :=
		&fakeKafkaConsumeSession{
			records: []*kgo.Record{
				{
					Topic:     "orders-events",
					Partition: 0,
					Offset:    7,
					Headers: []kgo.RecordHeader{
						{
							Key:   kafkaEventIDHeader,
							Value: []byte("event-fail"),
						},
					},
					Value: []byte("payload"),
				},
			},
		}

	dlq :=
		&fakeKafkaPublishSession{
			err: errors.New(
				"broker unavailable",
			),
		}

	runner :=
		NewKafkaConsumerRunner(
			session,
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
			"Kafka DLQ publish failure unexpectedly accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		"publish Kafka DLQ",
	) {
		t.Fatalf(
			"Kafka error=%q lacks DLQ evidence",
			err,
		)
	}

	session.mu.Lock()
	defer session.mu.Unlock()

	if len(session.commits) != 0 {
		t.Fatalf(
			"Kafka commits=%d want=0 after DLQ failure",
			len(session.commits),
		)
	}
}

func TestB09K1KafkaRejectsUnsafeConsumerConcurrency(
	t *testing.T,
) {
	runner :=
		NewKafkaConsumerRunner(
			&fakeKafkaConsumeSession{},
			nil,
			"svc-worker",
		)

	err := runner.Run(
		context.Background(),
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 2,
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
			"Kafka concurrency >1 unexpectedly accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		"exactly 1",
	) {
		t.Fatalf(
			"Kafka concurrency rejection=%q",
			err,
		)
	}
}

func TestB09K1KafkaMissingEventIDSettlesWithoutHandler(
	t *testing.T,
) {
	record := &kgo.Record{
		Topic:     "orders-events",
		Partition: 0,
		Offset:    5,
		Value:     []byte("payload"),
	}

	session := &fakeKafkaConsumeSession{}

	runner := NewKafkaConsumerRunner(
		session,
		nil,
		"svc-worker",
	)

	handlerCalls := 0

	err := runner.processRecord(
		context.Background(),
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 1,
		},
		record,
		func(
			context.Context,
			Message,
		) error {
			handlerCalls++
			return nil
		},
	)

	if err != nil {
		t.Fatalf(
			"Kafka poison settlement: %v",
			err,
		)
	}

	if handlerCalls != 0 {
		t.Fatalf(
			"Kafka poison handler calls=%d want=0",
			handlerCalls,
		)
	}

	session.mu.Lock()
	defer session.mu.Unlock()

	if len(session.commits) != 1 {
		t.Fatalf(
			"Kafka poison commits=%d want=1",
			len(session.commits),
		)
	}

	if session.commits[0] != record {
		t.Fatal(
			"Kafka poison committed wrong record",
		)
	}
}
