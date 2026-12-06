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
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const (
	k3KafkaRounds = 10
	k3KafkaGroup  = "svc-k3-kafka-worker"
)

type k3LockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *k3LockedBuffer) Write(
	p []byte,
) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *k3LockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

type k3MetricsRecorder struct {
	mu           sync.Mutex
	depthSlots   []string
	consumeSlots []string
}

func (m *k3MetricsRecorder) SetQueueDepth(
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

func (m *k3MetricsRecorder) ObserveQueueConsume(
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

func (m *k3MetricsRecorder) snapshot() (
	[]string,
	[]string,
) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return append(
			[]string(nil),
			m.depthSlots...,
		),
		append(
			[]string(nil),
			m.consumeSlots...,
		)
}

func k3AttributeString(
	span sdktrace.ReadOnlySpan,
	key string,
) string {
	for _, attr := range span.Attributes() {
		if string(attr.Key) != key {
			continue
		}

		if attr.Value.Type() !=
			attribute.STRING {
			return ""
		}

		return attr.Value.AsString()
	}

	return ""
}

func k3HasAttributeKey(
	span sdktrace.ReadOnlySpan,
	key string,
) bool {
	for _, attr := range span.Attributes() {
		if string(attr.Key) == key {
			return true
		}
	}

	return false
}

func k3SpansForTrace(
	spans []sdktrace.ReadOnlySpan,
	traceID trace.TraceID,
	kind trace.SpanKind,
) []sdktrace.ReadOnlySpan {
	var result []sdktrace.ReadOnlySpan

	for _, span := range spans {
		if span.SpanKind() != kind {
			continue
		}

		if span.SpanContext().TraceID() != traceID {
			continue
		}

		result = append(
			result,
			span,
		)
	}

	return result
}

func k3DecodeLogs(
	t *testing.T,
	body string,
) []map[string]any {
	t.Helper()

	body = strings.TrimSpace(body)

	if body == "" {
		t.Fatal(
			"K3 produced no queue logs",
		)
	}

	lines := strings.Split(
		body,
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
				"K3 log line %d invalid JSON: %v\n%s",
				index+1,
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

func TestB07K3LiveKafkaPropagationTelemetryTenConsecutiveRounds(
	t *testing.T,
) {
	if os.Getenv(kafkaLiveEnv) != "1" {
		t.Skip(
			"set ARENA_KAFKA_LIVE=1 for real Kafka qualification",
		)
	}

	topic := strings.TrimSpace(
		os.Getenv(kafkaK2TopicEnv),
	)
	if topic == "" {
		t.Fatalf(
			"%s is required in explicit Kafka live mode",
			kafkaK2TopicEnv,
		)
	}

	testCtx, cancelTest :=
		context.WithTimeout(
			context.Background(),
			45*time.Second,
		)
	defer cancelTest()

	resources, err :=
		openKafkaQueueWithStartupRetry(
			testCtx,
			os.Getenv,
		)
	if err != nil {
		t.Fatalf(
			"open K3 Kafka: %v",
			err,
		)
	}
	defer func() {
		_ = resources.Close()
	}()

	assignment := make(
		chan []int32,
		1,
	)

	consumerClient, err := kgo.NewClient(
		kgo.SeedBrokers(
			resources.brokers...,
		),
		kgo.ConsumeTopics(
			topic,
		),
		kgo.ConsumerGroup(
			k3KafkaGroup,
		),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
		kgo.ConsumeResetOffset(
			kgo.NewOffset().AtEnd(),
		),
		kgo.OnPartitionsAssigned(
			func(
				_ context.Context,
				_ *kgo.Client,
				assigned map[string][]int32,
			) {
				partitions := append(
					[]int32(nil),
					assigned[topic]...,
				)

				select {
				case assignment <- partitions:
				default:
				}
			},
		),
	)
	if err != nil {
		t.Fatalf(
			"create K3 group client: %v",
			err,
		)
	}
	defer consumerClient.CloseAllowingRebalance()

	session, err :=
		arenaqueue.NewKafkaConsumeSession(
			consumerClient,
		)
	if err != nil {
		t.Fatalf(
			"create K3 consume session: %v",
			err,
		)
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
		"arena/day4b/kafka-k3",
	)

	propagator :=
		propagation.TraceContext{}

	cfg := config.Config{
		Consumers: []config.ConsumerConfig{
			{
				Queue:       topic,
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
		slots.QueueSlot(topic)
	if !ok {
		t.Fatal(
			"K3 private Kafka topic received no logical slot",
		)
	}

	if queueSlot != "q0" {
		t.Fatalf(
			"K3 queue slot=%q want=q0",
			queueSlot,
		)
	}

	var logBuffer k3LockedBuffer

	logger, err := telemetry.NewLogger(
		&logBuffer,
		"svc-k3-kafka-worker",
		"worker",
		"v1",
		"sha-k3-kafka",
	)
	if err != nil {
		t.Fatalf(
			"create K3 logger: %v",
			err,
		)
	}

	metrics :=
		&k3MetricsRecorder{}

	publisher :=
		arenaqueue.NewKafkaPublisherWithTelemetry(
			resources.publishSession,
			tracer,
			propagator,
		)

	publisher.SetLogger(
		logger,
	)

	runner :=
		arenaqueue.NewKafkaConsumerRunnerWithTelemetry(
			session,
			resources.publishSession,
			k3KafkaGroup,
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

	consumerCtx, cancelConsumer :=
		context.WithCancel(
			testCtx,
		)
	defer cancelConsumer()

	received := make(
		chan arenaqueue.Message,
		k3KafkaRounds,
	)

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
	case assigned := <-assignment:
		if len(assigned) != 1 ||
			assigned[0] != 0 {
			t.Fatalf(
				"K3 assignment=%v want partition 0 only",
				assigned,
			)
		}

	case <-time.After(
		10 * time.Second,
	):
		t.Fatal(
			"K3 Kafka consumer did not receive partition assignment",
		)
	}

	seenEvents := make(
		map[string]struct{},
		k3KafkaRounds,
	)

	for round := 1; round <= k3KafkaRounds; round++ {
		roundCtx, rootSpan :=
			tracer.Start(
				testCtx,
				fmt.Sprintf(
					"k3 qualification round %02d",
					round,
				),
				trace.WithSpanKind(
					trace.SpanKindServer,
				),
			)

		rootSC :=
			rootSpan.SpanContext()

		payload := []byte(
			fmt.Sprintf(
				"k3-real-kafka-%02d",
				round,
			),
		)

		result := publisher.PublishEvent(
			roundCtx,
			queueSlot,
			config.CallConfig{
				Kind: "async_publish",
				Target: "queue:" +
					topic,
			},
			payload,
		)

		rootSpan.End()

		if !result.OK {
			t.Fatalf(
				"K3 round %02d publish failed: %v",
				round,
				result.Err,
			)
		}

		if result.EventID == "" {
			t.Fatalf(
				"K3 round %02d empty event_id",
				round,
			)
		}

		if _, exists :=
			seenEvents[result.EventID]; exists {
			t.Fatalf(
				"K3 duplicate event_id=%s",
				result.EventID,
			)
		}

		seenEvents[result.EventID] =
			struct{}{}

		var message arenaqueue.Message

		select {
		case message = <-received:

		case <-time.After(
			10 * time.Second,
		):
			t.Fatalf(
				"K3 round %02d was not consumed",
				round,
			)
		}

		if message.EventID !=
			result.EventID {
			t.Fatalf(
				"K3 round %02d consumer event_id=%q publisher=%q",
				round,
				message.EventID,
				result.EventID,
			)
		}

		if !bytes.Equal(
			message.Payload,
			payload,
		) {
			t.Fatalf(
				"K3 round %02d payload mismatch",
				round,
			)
		}

		expectedCommit :=
			int64(round)

		commitDeadline :=
			time.Now().Add(
				5 * time.Second,
			)

		commitObserved := false

		for time.Now().Before(
			commitDeadline,
		) {
			committed :=
				consumerClient.CommittedOffsets()

			if topicOffsets, ok :=
				committed[topic]; ok {
				if offset, ok :=
					topicOffsets[0]; ok &&
					offset.Offset ==
						expectedCommit {
					commitObserved = true
					break
				}
			}

			time.Sleep(
				25 * time.Millisecond,
			)
		}

		if !commitObserved {
			t.Fatalf(
				"K3 round %02d committed offset did not reach %d",
				round,
				expectedCommit,
			)
		}

		spans :=
			recorder.Ended()

		producers :=
			k3SpansForTrace(
				spans,
				rootSC.TraceID(),
				trace.SpanKindProducer,
			)

		consumers :=
			k3SpansForTrace(
				spans,
				rootSC.TraceID(),
				trace.SpanKindConsumer,
			)

		if len(producers) != 1 {
			t.Fatalf(
				"K3 round %02d producer spans=%d want=1",
				round,
				len(producers),
			)
		}

		if len(consumers) != 1 {
			t.Fatalf(
				"K3 round %02d consumer spans=%d want=1",
				round,
				len(consumers),
			)
		}

		producer :=
			producers[0]

		consumer :=
			consumers[0]

		if producer.Parent().SpanID() !=
			rootSC.SpanID() {
			t.Fatalf(
				"K3 round %02d producer parent mismatch",
				round,
			)
		}

		if consumer.Parent().SpanID() !=
			producer.SpanContext().SpanID() {
			t.Fatalf(
				"K3 round %02d consumer parent is not producer",
				round,
			)
		}

		if !consumer.Parent().IsRemote() {
			t.Fatalf(
				"K3 round %02d consumer producer-parent is not remote",
				round,
			)
		}

		if producer.SpanContext().TraceID() !=
			consumer.SpanContext().TraceID() {
			t.Fatalf(
				"K3 round %02d producer/consumer trace mismatch",
				round,
			)
		}

		for _, span := range []sdktrace.ReadOnlySpan{
			producer,
			consumer,
		} {
			if k3AttributeString(
				span,
				"arena.queue.slot",
			) != queueSlot {
				t.Fatalf(
					"K3 round %02d trace queue slot mismatch",
					round,
				)
			}

			for _, forbidden := range []string{
				"messaging.system",
				"messaging.destination.name",
				"messaging.kafka.partition",
				"messaging.kafka.offset",
			} {
				if k3HasAttributeKey(
					span,
					forbidden,
				) {
					t.Fatalf(
						"K3 round %02d trace leaked forbidden attribute %q",
						round,
						forbidden,
					)
				}
			}

			for _, attr := range span.Attributes() {
				if attr.Value.Type() ==
					attribute.STRING &&
					attr.Value.AsString() ==
						topic {
					t.Fatalf(
						"K3 round %02d trace leaked private Kafka topic",
						round,
					)
				}
			}

			if span.InstrumentationScope().Name !=
				"arena/queue" {
				t.Fatalf(
					"K3 round %02d instrumentation scope=%q want arena/queue",
					round,
					span.InstrumentationScope().Name,
				)
			}
		}

		if producer.Name() != "queue publish" {
			t.Fatalf(
				"K3 round %02d producer span=%q want queue publish",
				round,
				producer.Name(),
			)
		}

		if consumer.Name() != "queue consume" {
			t.Fatalf(
				"K3 round %02d consumer span=%q want queue consume",
				round,
				consumer.Name(),
			)
		}

		if k3AttributeString(
			consumer,
			"messaging.message.id",
		) != result.EventID {
			t.Fatalf(
				"K3 round %02d consumer trace lost event_id",
				round,
			)
		}

		t.Logf(
			"K3_ROUND_%02d=PASS event_id=%s trace_id=%s committed=%d",
			round,
			result.EventID,
			rootSC.TraceID(),
			expectedCommit,
		)
	}

	cancelConsumer()

	select {
	case err := <-consumerDone:
		if err != nil {
			t.Fatalf(
				"K3 consumer shutdown failed: %v",
				err,
			)
		}

	case <-time.After(
		5 * time.Second,
	):
		t.Fatal(
			"K3 Kafka consumer did not stop",
		)
	}

	depthSlots, consumeSlots :=
		metrics.snapshot()

	if len(depthSlots) == 0 {
		t.Fatal(
			"K3 Kafka emitted no canonical queue-depth samples",
		)
	}

	for index, slot := range depthSlots {
		if slot != "q0" {
			t.Fatalf(
				"K3 depth metric %d slot=%q want=q0",
				index,
				slot,
			)
		}
	}

	if len(consumeSlots) !=
		k3KafkaRounds {
		t.Fatalf(
			"K3 consume metrics=%d want=%d",
			len(consumeSlots),
			k3KafkaRounds,
		)
	}

	for _, slot := range consumeSlots {
		if slot != "q0" {
			t.Fatalf(
				"K3 metric leaked non-slot identity=%q",
				slot,
			)
		}
	}

	logBody :=
		logBuffer.String()

	if strings.Contains(
		logBody,
		topic,
	) {
		t.Fatalf(
			"K3 logs leaked private Kafka topic %q",
			topic,
		)
	}

	if strings.Contains(
		logBody,
		"9092",
	) {
		t.Fatal(
			"K3 logs leaked Kafka broker address",
		)
	}

	logs :=
		k3DecodeLogs(
			t,
			logBody,
		)

	if len(logs) !=
		k3KafkaRounds*2 {
		t.Fatalf(
			"K3 logs=%d want=%d",
			len(logs),
			k3KafkaRounds*2,
		)
	}

	publishLogs := 0
	consumeLogs := 0

	for index, record := range logs {
		event, _ :=
			record["event"].(string)

		slot, _ :=
			record["queue_slot"].(string)

		eventID, _ :=
			record["event_id"].(string)

		outcome, _ :=
			record["outcome"].(string)

		if slot != "q0" {
			t.Fatalf(
				"K3 log %d queue_slot=%q want=q0",
				index+1,
				slot,
			)
		}

		if eventID == "" {
			t.Fatalf(
				"K3 log %d has empty event_id",
				index+1,
			)
		}

		if _, ok :=
			seenEvents[eventID]; !ok {
			t.Fatalf(
				"K3 log %d unknown event_id=%q",
				index+1,
				eventID,
			)
		}

		if outcome != "ok" {
			t.Fatalf(
				"K3 log %d outcome=%q want=ok",
				index+1,
				outcome,
			)
		}

		switch event {
		case "queue_publish":
			publishLogs++

		case "queue_consume":
			consumeLogs++

		default:
			t.Fatalf(
				"K3 unexpected queue log event=%q",
				event,
			)
		}
	}

	if publishLogs !=
		k3KafkaRounds {
		t.Fatalf(
			"K3 publish logs=%d want=%d",
			publishLogs,
			k3KafkaRounds,
		)
	}

	if consumeLogs !=
		k3KafkaRounds {
		t.Fatalf(
			"K3 consume logs=%d want=%d",
			consumeLogs,
			k3KafkaRounds,
		)
	}

	spans :=
		recorder.Ended()

	producers := 0
	consumers := 0

	for _, span := range spans {
		switch span.SpanKind() {
		case trace.SpanKindProducer:
			producers++

		case trace.SpanKindConsumer:
			consumers++
		}
	}

	if producers != k3KafkaRounds {
		t.Fatalf(
			"K3 producer spans=%d want=%d",
			producers,
			k3KafkaRounds,
		)
	}

	if consumers != k3KafkaRounds {
		t.Fatalf(
			"K3 consumer spans=%d want=%d",
			consumers,
			k3KafkaRounds,
		)
	}

	t.Logf(
		"K3_KAFKA_QUALIFICATION=PASS rounds=%d publishes=%d consumes=%d logs=%d metrics=%d",
		k3KafkaRounds,
		producers,
		consumers,
		len(logs),
		len(consumeSlots),
	)
}
