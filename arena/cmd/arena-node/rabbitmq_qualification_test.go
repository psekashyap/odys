package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	amqp "github.com/rabbitmq/amqp091-go"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const r4QualificationRounds = 10

type r4LockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *r4LockedBuffer) Write(
	p []byte,
) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *r4LockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

type r4MetricsRecorder struct {
	mu sync.Mutex

	consumeSlots []string
	depthSlots   []string
}

func (m *r4MetricsRecorder) SetQueueDepth(
	queueSlot string,
	_ float64,
) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.depthSlots = append(
		m.depthSlots,
		queueSlot,
	)
}

func (m *r4MetricsRecorder) ObserveQueueConsume(
	queueSlot string,
	_ time.Duration,
) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.consumeSlots = append(
		m.consumeSlots,
		queueSlot,
	)
}

func (m *r4MetricsRecorder) snapshot() (
	[]string,
	[]string,
) {
	m.mu.Lock()
	defer m.mu.Unlock()

	consume := append(
		[]string(nil),
		m.consumeSlots...,
	)
	depth := append(
		[]string(nil),
		m.depthSlots...,
	)

	return consume, depth
}

type r4CountingPublishSession struct {
	delegate *arenaqueue.AMQPPublishSession

	mu        sync.Mutex
	confirmed int
}

func (s *r4CountingPublishSession) PublishConfirmed(
	ctx context.Context,
	queueName string,
	eventID string,
	headers amqp.Table,
	payload []byte,
) error {
	if s == nil || s.delegate == nil {
		return fmt.Errorf(
			"R4 publish delegate is required",
		)
	}

	err := s.delegate.PublishConfirmed(
		ctx,
		queueName,
		eventID,
		headers,
		payload,
	)
	if err != nil {
		return err
	}

	s.mu.Lock()
	s.confirmed++
	s.mu.Unlock()

	return nil
}

func (s *r4CountingPublishSession) PublishPoisonConfirmed(
	ctx context.Context,
	queueName string,
	headers amqp.Table,
	payload []byte,
) error {
	if s == nil || s.delegate == nil {
		return fmt.Errorf(
			"R4 publish delegate is required",
		)
	}

	return s.delegate.PublishPoisonConfirmed(
		ctx,
		queueName,
		headers,
		payload,
	)
}

func (s *r4CountingPublishSession) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.confirmed
}

type r4CountingConsumeSession struct {
	delegate *arenaqueue.AMQPConsumeSession

	prepareOnce sync.Once
	prepared    chan struct{}
	acked       chan struct{}

	mu   sync.Mutex
	acks int
}

func newR4CountingConsumeSession(
	delegate *arenaqueue.AMQPConsumeSession,
) *r4CountingConsumeSession {
	return &r4CountingConsumeSession{
		delegate: delegate,
		prepared: make(chan struct{}),
		acked: make(
			chan struct{},
			r4QualificationRounds,
		),
	}
}

func (s *r4CountingConsumeSession) Prepare(
	queueName string,
	prefetch int,
) error {
	if s == nil || s.delegate == nil {
		return fmt.Errorf(
			"R4 consume delegate is required",
		)
	}

	if err := s.delegate.Prepare(
		queueName,
		prefetch,
	); err != nil {
		return err
	}

	s.prepareOnce.Do(func() {
		close(s.prepared)
	})

	return nil
}

func (s *r4CountingConsumeSession) Consume(
	ctx context.Context,
	queueName string,
	consumerName string,
) (<-chan arenaqueue.RabbitDelivery, error) {
	return s.delegate.Consume(
		ctx,
		queueName,
		consumerName,
	)
}

func (s *r4CountingConsumeSession) Ack(
	delivery arenaqueue.RabbitDelivery,
) error {
	if err := s.delegate.Ack(delivery); err != nil {
		return err
	}

	s.mu.Lock()
	s.acks++
	s.mu.Unlock()

	select {
	case s.acked <- struct{}{}:
	default:
	}

	return nil
}

func (s *r4CountingConsumeSession) Backlog(
	ctx context.Context,
	queueName string,
) (int64, error) {
	if s == nil || s.delegate == nil {
		return 0, fmt.Errorf(
			"R4 consume delegate is required",
		)
	}

	return s.delegate.Backlog(
		ctx,
		queueName,
	)
}

func (s *r4CountingConsumeSession) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.acks
}

func r4DecodeLogLines(
	t *testing.T,
	raw string,
) []map[string]any {
	t.Helper()

	raw = strings.TrimSpace(raw)
	if raw == "" {
		t.Fatal(
			"R4 qualification emitted no queue logs",
		)
	}

	lines := strings.Split(
		raw,
		"\n",
	)

	result := make(
		[]map[string]any,
		0,
		len(lines),
	)

	for index, line := range lines {
		var record map[string]any

		if err := json.Unmarshal(
			[]byte(line),
			&record,
		); err != nil {
			t.Fatalf(
				"R4 log %d is invalid JSON: %v\n%s",
				index,
				err,
				line,
			)
		}

		result = append(
			result,
			record,
		)
	}

	return result
}

func r4StringField(
	record map[string]any,
	name string,
) string {
	value, _ := record[name].(string)
	return value
}

func TestB03R4LiveRabbitMQQualificationTenConsecutiveRounds(
	t *testing.T,
) {
	if os.Getenv("ARENA_RABBITMQ_LIVE") != "1" {
		t.Skip(
			"set ARENA_RABBITMQ_LIVE=1 for real RabbitMQ qualification",
		)
	}

	if strings.TrimSpace(
		os.Getenv(queueRabbitMQURLEnv),
	) == "" {
		t.Fatalf(
			"%s is required in explicit live mode",
			queueRabbitMQURLEnv,
		)
	}

	testCtx, cancelTest := context.WithTimeout(
		context.Background(),
		45*time.Second,
	)
	defer cancelTest()

	resources, err :=
		openRabbitQueueWithStartupRetry(
			testCtx,
			os.Getenv,
		)
	if err != nil {
		t.Fatalf(
			"open real RabbitMQ: %v",
			err,
		)
	}
	defer func() {
		started := time.Now()
		err := resources.Close()
		elapsed := time.Since(started)

		if err != nil {
			t.Errorf(
				"R4 RabbitMQ bounded cleanup failed: %v",
				err,
			)
			return
		}

		if elapsed > rabbitCloseTimeout+time.Second {
			t.Errorf(
				"R4 RabbitMQ cleanup duration=%s exceeds bound",
				elapsed,
			)
			return
		}

		t.Logf(
			"R4_RABBITMQ_CLEANUP=PASS duration=%s",
			elapsed,
		)
	}()

	consumerChannel, err :=
		resources.connection.Channel()
	if err != nil {
		t.Fatalf(
			"open qualification consumer channel: %v",
			err,
		)
	}
	baseConsumeSession, err :=
		arenaqueue.NewAMQPConsumeSession(
			consumerChannel,
		)
	if err != nil {
		t.Fatalf(
			"create AMQP consume session: %v",
			err,
		)
	}

	consumeSession :=
		newR4CountingConsumeSession(
			baseConsumeSession,
		)

	publishSession :=
		&r4CountingPublishSession{
			delegate: resources.publishSession,
		}

	dlqSession :=
		&r4CountingPublishSession{
			delegate: resources.publishSession,
		}

	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(
			recorder,
		),
	)
	defer func() {
		_ = tp.Shutdown(
			context.Background(),
		)
	}()

	tracer := tp.Tracer(
		"arena/day4b/rabbitmq-r4",
	)
	propagator :=
		propagation.TraceContext{}

	privateQueue := fmt.Sprintf(
		"orders-private-r4-%d",
		time.Now().UnixNano(),
	)

	cfg := config.Config{
		Consumers: []config.ConsumerConfig{
			{
				Queue:       privateQueue,
				Concurrency: 1,
				OnError: config.OnErrConfig{
					Retry: 1,
					DLQ:   true,
				},
			},
		},
	}

	slots := config.AssignSlots(cfg)

	queueSlot, ok :=
		slots.QueueSlot(privateQueue)
	if !ok {
		t.Fatal(
			"R4 private queue received no logical slot",
		)
	}

	if queueSlot != "q0" {
		t.Fatalf(
			"R4 queue slot=%q want=q0",
			queueSlot,
		)
	}

	var logBuffer r4LockedBuffer

	logger, err := telemetry.NewLogger(
		&logBuffer,
		"svc-r4-rabbit-worker",
		"worker",
		"v1",
		"sha-r4-rabbitmq",
	)
	if err != nil {
		t.Fatalf(
			"create R4 logger: %v",
			err,
		)
	}

	metrics := &r4MetricsRecorder{}

	publisher :=
		arenaqueue.NewRabbitPublisherWithTelemetry(
			publishSession,
			tracer,
			propagator,
		)
	publisher.SetLogger(logger)

	runner :=
		arenaqueue.NewRabbitConsumerRunnerWithTelemetry(
			consumeSession,
			dlqSession,
			"svc-r4-rabbit-worker",
			tracer,
			propagator,
		)
	runner.SetLogger(
		logger,
		slots,
	)
	runner.SetMetrics(
		metrics,
		slots,
	)

	received := make(
		chan arenaqueue.Message,
		r4QualificationRounds,
	)

	consumerCtx, cancelConsumer :=
		context.WithCancel(testCtx)
	defer cancelConsumer()

	consumerDone := make(
		chan error,
		1,
	)

	go func() {
		consumerDone <- runner.Run(
			consumerCtx,
			cfg.Consumers[0],
			func(
				_ context.Context,
				message arenaqueue.Message,
			) error {
				select {
				case received <- message:
				case <-consumerCtx.Done():
					return consumerCtx.Err()
				}

				return nil
			},
		)
	}()

	select {
	case <-consumeSession.prepared:
	case <-time.After(5 * time.Second):
		t.Fatal(
			"R4 RabbitMQ consumer did not prepare in time",
		)
	}

	expectedTraceByEvent :=
		make(map[string]string)

	for round := 1; round <= r4QualificationRounds; round++ {
		roundCtx, roundSpan :=
			tracer.Start(
				testCtx,
				fmt.Sprintf(
					"r4 qualification round %02d",
					round,
				),
				trace.WithSpanKind(
					trace.SpanKindServer,
				),
			)

		expectedTraceID :=
			roundSpan.
				SpanContext().
				TraceID().
				String()

		payload := []byte(
			fmt.Sprintf(
				"rabbitmq-r4-round-%02d",
				round,
			),
		)

		published :=
			publisher.PublishEvent(
				roundCtx,
				queueSlot,
				config.CallConfig{
					Kind: "async_publish",
					Target: "queue:" +
						privateQueue,
					Required: true,
				},
				payload,
			)

		roundSpan.End()

		if !published.OK {
			t.Fatalf(
				"R4 round %d publish failed: %v",
				round,
				published.Err,
			)
		}

		if published.EventID == "" {
			t.Fatalf(
				"R4 round %d returned empty event_id",
				round,
			)
		}

		expectedTraceByEvent[published.EventID] = expectedTraceID

		select {
		case message := <-received:
			if message.EventID !=
				published.EventID {
				t.Fatalf(
					"R4 round %d event_id=%q want=%q",
					round,
					message.EventID,
					published.EventID,
				)
			}

			if !bytes.Equal(
				message.Payload,
				payload,
			) {
				t.Fatalf(
					"R4 round %d payload=%q want=%q",
					round,
					message.Payload,
					payload,
				)
			}

		case <-time.After(5 * time.Second):
			t.Fatalf(
				"R4 round %d was not consumed",
				round,
			)
		}

		select {
		case <-consumeSession.acked:
		case <-time.After(5 * time.Second):
			t.Fatalf(
				"R4 round %d was not ACKed",
				round,
			)
		}

		t.Logf(
			"R4_ROUND_%02d=PASS event_id=%s trace_id=%s",
			round,
			published.EventID,
			expectedTraceID,
		)
	}

	cancelConsumer()

	select {
	case err := <-consumerDone:
		if err != nil {
			t.Fatalf(
				"R4 consumer shutdown failed: %v",
				err,
			)

		}

	case <-time.After(5 * time.Second):
		t.Fatal(
			"R4 consumer did not stop after cancellation",
		)
	}

	if got := publishSession.count(); got != r4QualificationRounds {
		t.Fatalf(
			"R4 confirmed publishes=%d want=%d",
			got,
			r4QualificationRounds,
		)
	}

	if got := consumeSession.count(); got != r4QualificationRounds {
		t.Fatalf(
			"R4 ACK count=%d want=%d",
			got,
			r4QualificationRounds,
		)
	}

	if got := dlqSession.count(); got != 0 {
		t.Fatalf(
			"R4 healthy baseline DLQ publishes=%d want=0",
			got,
		)
	}

	consumeSlots, depthSlots :=
		metrics.snapshot()

	if len(consumeSlots) !=
		r4QualificationRounds {
		t.Fatalf(
			"R4 consume metric observations=%d want=%d",
			len(consumeSlots),
			r4QualificationRounds,
		)
	}

	for index, slot := range consumeSlots {
		if slot != "q0" {
			t.Fatalf(
				"R4 consume metric %d slot=%q want=q0",
				index,
				slot,
			)
		}

		if strings.Contains(
			slot,
			privateQueue,
		) {
			t.Fatalf(
				"R4 metrics leaked private queue identity",
			)
		}
	}

	if len(depthSlots) == 0 {
		t.Fatal(
			"R4 RabbitMQ emitted no canonical queue-depth samples",
		)
	}

	for index, slot := range depthSlots {
		if slot != "q0" {
			t.Fatalf(
				"R4 depth metric %d slot=%q want=q0",
				index,
				slot,
			)
		}
	}

	rawLogs := logBuffer.String()

	if strings.Contains(
		rawLogs,
		privateQueue,
	) {
		t.Fatalf(
			"R4 logs leaked private queue identity %q",
			privateQueue,
		)
	}

	records := r4DecodeLogLines(
		t,
		rawLogs,
	)

	if len(records) !=
		r4QualificationRounds*2 {
		t.Fatalf(
			"R4 queue logs=%d want=%d",
			len(records),
			r4QualificationRounds*2,
		)
	}

	logCountByEvent :=
		make(map[string]int)

	logTraceByEvent :=
		make(map[string]string)

	for index, record := range records {
		event :=
			r4StringField(
				record,
				"event",
			)

		if event != "queue_publish" &&
			event != "queue_consume" {
			t.Fatalf(
				"R4 log %d event=%q",
				index,
				event,
			)
		}

		if got :=
			r4StringField(
				record,
				"queue_slot",
			); got != "q0" {
			t.Fatalf(
				"R4 log %d queue_slot=%q want=q0",
				index,
				got,
			)
		}

		eventID :=
			r4StringField(
				record,
				"event_id",
			)

		expectedTraceID, exists :=
			expectedTraceByEvent[eventID]
		if !exists {
			t.Fatalf(
				"R4 log %d has unknown event_id=%q",
				index,
				eventID,
			)
		}

		traceID :=
			r4StringField(
				record,
				"trace_id",
			)

		if traceID == "" {
			t.Fatalf(
				"R4 log %d event_id=%q has empty trace_id",
				index,
				eventID,
			)
		}

		if traceID != expectedTraceID {
			t.Fatalf(
				"R4 event_id=%q log trace_id=%q want=%q",
				eventID,
				traceID,
				expectedTraceID,
			)
		}

		logCountByEvent[eventID]++

		if existing :=
			logTraceByEvent[eventID]; existing != "" &&
			existing != traceID {
			t.Fatalf(
				"R4 event_id=%q changed trace across logs",
				eventID,
			)
		}

		logTraceByEvent[eventID] =
			traceID
	}

	for eventID := range expectedTraceByEvent {
		if logCountByEvent[eventID] != 2 {
			t.Fatalf(
				"R4 event_id=%q log count=%d want=2",
				eventID,
				logCountByEvent[eventID],
			)
		}
	}

	type tracePair struct {
		producer sdktrace.ReadOnlySpan
		consumer sdktrace.ReadOnlySpan
	}

	pairs :=
		make(map[string]*tracePair)

	for _, span := range recorder.Ended() {
		switch span.Name() {
		case "queue publish":
			traceID :=
				span.SpanContext().
					TraceID().
					String()

			pair := pairs[traceID]
			if pair == nil {
				pair = &tracePair{}
				pairs[traceID] = pair
			}

			if pair.producer != nil {
				t.Fatalf(
					"R4 trace %s has multiple PRODUCER spans",
					traceID,
				)
			}

			pair.producer = span

		case "queue consume":
			traceID :=
				span.SpanContext().
					TraceID().
					String()

			pair := pairs[traceID]
			if pair == nil {
				pair = &tracePair{}
				pairs[traceID] = pair
			}

			if pair.consumer != nil {
				t.Fatalf(
					"R4 trace %s has multiple CONSUMER spans",
					traceID,
				)
			}

			pair.consumer = span
		}
	}

	if len(pairs) !=
		r4QualificationRounds {
		t.Fatalf(
			"R4 messaging traces=%d want=%d",
			len(pairs),
			r4QualificationRounds,
		)
	}

	for eventID, expectedTraceID := range expectedTraceByEvent {
		pair := pairs[expectedTraceID]

		if pair == nil ||
			pair.producer == nil ||
			pair.consumer == nil {
			t.Fatalf(
				"R4 event_id=%q trace=%s missing producer/consumer pair",
				eventID,
				expectedTraceID,
			)
		}

		if pair.producer.SpanKind() !=
			trace.SpanKindProducer {
			t.Fatalf(
				"R4 trace %s producer kind=%v",
				expectedTraceID,
				pair.producer.SpanKind(),
			)
		}

		if pair.consumer.SpanKind() !=
			trace.SpanKindConsumer {
			t.Fatalf(
				"R4 trace %s consumer kind=%v",
				expectedTraceID,
				pair.consumer.SpanKind(),
			)
		}

		parent :=
			pair.consumer.Parent()

		if parent.TraceID() !=
			pair.producer.
				SpanContext().
				TraceID() {
			t.Fatalf(
				"R4 trace %s consumer left producer trace",
				expectedTraceID,
			)
		}

		if parent.SpanID() !=
			pair.producer.
				SpanContext().
				SpanID() {
			t.Fatalf(
				"R4 trace %s consumer parent=%s producer=%s",
				expectedTraceID,
				parent.SpanID(),
				pair.producer.
					SpanContext().
					SpanID(),
			)
		}

		if !parent.IsRemote() {
			t.Fatalf(
				"R4 trace %s consumer parent is not remote",
				expectedTraceID,
			)
		}
	}

	t.Logf(
		"R4_RABBITMQ_QUALIFICATION=PASS rounds=%d confirms=%d acks=%d dlq=0 logs=%d metrics=%d",
		r4QualificationRounds,
		publishSession.count(),
		consumeSession.count(),
		len(records),
		len(consumeSlots),
	)
}
