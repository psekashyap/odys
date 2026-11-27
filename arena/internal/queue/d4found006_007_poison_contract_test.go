package queue

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/twmb/franz-go/pkg/kgo"
)

type d4PoisonRabbitPublisher struct {
	normalCalls int
	poisonCalls int
	poisonQueue string
	headers     amqp.Table
	payload     []byte
	err         error
}

func (p *d4PoisonRabbitPublisher) PublishConfirmed(
	_ context.Context,
	_ string,
	_ string,
	_ amqp.Table,
	_ []byte,
) error {
	p.normalCalls++
	return p.err
}

func (p *d4PoisonRabbitPublisher) PublishPoisonConfirmed(
	_ context.Context,
	queue string,
	headers amqp.Table,
	payload []byte,
) error {
	p.poisonCalls++
	p.poisonQueue = queue
	p.headers = cloneAMQPTable(headers)
	p.payload = append(
		[]byte(nil),
		payload...,
	)

	return p.err
}

func TestD4Found006HandlerPanicIsSanitized(
	t *testing.T,
) {
	err := callQueueHandler(
		context.Background(),
		Message{
			EventID: "evt-panic",
		},
		func(
			context.Context,
			Message,
		) error {
			panic(
				"PRIVATE-PANIC-PAYLOAD",
			)
		},
	)

	if !errors.Is(
		err,
		errQueueHandlerPanicked,
	) {
		t.Fatalf(
			"panic error=%v want stable sentinel",
			err,
		)
	}

	if strings.Contains(
		err.Error(),
		"PRIVATE-PANIC-PAYLOAD",
	) {
		t.Fatal(
			"recovered panic payload leaked through error",
		)
	}
}

func TestD4Found006KafkaPanicUsesFiniteRetryAndDLQ(
	t *testing.T,
) {
	record := &kgo.Record{
		Topic:     "orders-events",
		Partition: 0,
		Offset:    41,
		Headers: []kgo.RecordHeader{
			{
				Key: kafkaEventIDHeader,
				Value: []byte(
					"evt-kafka-panic",
				),
			},
		},
		Value: []byte("payload"),
	}

	session := &fakeKafkaConsumeSession{}
	dlq := &fakeKafkaPublishSession{}

	runner := NewKafkaConsumerRunner(
		session,
		dlq,
		"svc-worker",
	)

	attempts := 0

	err := runner.processRecord(
		context.Background(),
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 1,
			OnError: config.OnErrConfig{
				Retry: 2,
				DLQ:   true,
			},
		},
		record,
		func(
			context.Context,
			Message,
		) error {
			attempts++
			panic("private-kafka-panic")
		},
	)

	if err != nil {
		t.Fatalf(
			"Kafka panic settlement: %v",
			err,
		)
	}

	if attempts != 3 {
		t.Fatalf(
			"Kafka panic attempts=%d want=3",
			attempts,
		)
	}

	dlq.mu.Lock()
	dlqCount := len(dlq.records)
	dlq.mu.Unlock()

	if dlqCount != 1 {
		t.Fatalf(
			"Kafka panic DLQ writes=%d want=1",
			dlqCount,
		)
	}

	session.mu.Lock()
	commitCount := len(session.commits)
	session.mu.Unlock()

	if commitCount != 1 {
		t.Fatalf(
			"Kafka panic commits=%d want=1",
			commitCount,
		)
	}
}

func TestD4Found006RabbitPanicUsesFiniteRetryAndDLQ(
	t *testing.T,
) {
	consumer := &fakeRabbitConsumeSession{}
	dlq := &fakeRabbitPublishSession{}

	runner := NewRabbitConsumerRunner(
		consumer,
		dlq,
		"svc-worker",
	)

	attempts := 0

	err := runner.processDelivery(
		context.Background(),
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 1,
			OnError: config.OnErrConfig{
				Retry: 2,
				DLQ:   true,
			},
		},
		RabbitDelivery{
			deliveryTag: 12,
			EventID:     "evt-rabbit-panic",
			MessageID:   "evt-rabbit-panic",
			Headers: amqp.Table{
				rabbitEventIDHeader: "evt-rabbit-panic",
			},
			Payload: []byte("payload"),
		},
		func(
			context.Context,
			Message,
		) error {
			attempts++
			panic("private-rabbit-panic")
		},
	)

	if err != nil {
		t.Fatalf(
			"Rabbit panic settlement: %v",
			err,
		)
	}

	if attempts != 3 {
		t.Fatalf(
			"Rabbit panic attempts=%d want=3",
			attempts,
		)
	}

	dlq.mu.Lock()
	dlqCalls := dlq.calls
	dlq.mu.Unlock()

	if dlqCalls != 1 {
		t.Fatalf(
			"Rabbit panic DLQ writes=%d want=1",
			dlqCalls,
		)
	}

	consumer.mu.Lock()
	acks := consumer.acks
	consumer.mu.Unlock()

	if acks != 1 {
		t.Fatalf(
			"Rabbit panic ACKs=%d want=1",
			acks,
		)
	}
}

func TestD4Found006RedisPanicUsesFiniteRetryAndDLQ(
	t *testing.T,
) {
	store := &fakeStore{}

	runner := NewConsumerRunner(
		store,
		"svc-worker",
	)

	raw := RawMessage{
		ID: "1-0",
		Values: map[string]any{
			fieldEventID: "evt-redis-panic",
			fieldPayload: "payload",
		},
	}

	attempts := 0

	err := runner.processMessage(
		context.Background(),
		config.ConsumerConfig{
			Queue:       "orders_events",
			Concurrency: 1,
			OnError: config.OnErrConfig{
				Retry: 2,
				DLQ:   true,
			},
		},
		"svc-worker",
		raw,
		func(
			context.Context,
			Message,
		) error {
			attempts++
			panic("private-redis-panic")
		},
	)

	if err != nil {
		t.Fatalf(
			"Redis panic settlement: %v",
			err,
		)
	}

	if attempts != 3 {
		t.Fatalf(
			"Redis panic attempts=%d want=3",
			attempts,
		)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.added) != 1 {
		t.Fatalf(
			"Redis panic DLQ writes=%d want=1",
			len(store.added),
		)
	}

	if len(store.acked) != 1 ||
		store.acked[0] != raw.ID {
		t.Fatalf(
			"Redis panic ACKs=%v want=[%s]",
			store.acked,
			raw.ID,
		)
	}
}

func TestD4Found007KafkaMissingEventIDPoisonDLQThenCommit(
	t *testing.T,
) {
	record := &kgo.Record{
		Topic:     "orders-events",
		Partition: 2,
		Offset:    17,
		Value:     []byte("poison"),
	}

	session := &fakeKafkaConsumeSession{}
	dlq := &fakeKafkaPublishSession{}

	runner := NewKafkaConsumerRunner(
		session,
		dlq,
		"svc-worker",
	)

	handlerCalls := 0

	err := runner.processRecord(
		context.Background(),
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 1,
			OnError: config.OnErrConfig{
				Retry: 99,
				DLQ:   true,
			},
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

	dlq.mu.Lock()

	if len(dlq.records) != 1 {
		dlq.mu.Unlock()
		t.Fatalf(
			"Kafka poison DLQ writes=%d want=1",
			len(dlq.records),
		)
	}

	poison := dlq.records[0]

	if kafkaTestHeader(
		poison.Headers,
		kafkaEventIDHeader,
	) != "" {
		dlq.mu.Unlock()
		t.Fatal(
			"Kafka poison DLQ fabricated event_id",
		)
	}

	if kafkaTestHeader(
		poison.Headers,
		queuePoisonReasonField,
	) != queuePoisonInvalidEventID {
		dlq.mu.Unlock()
		t.Fatal(
			"Kafka poison reason missing",
		)
	}

	dlq.mu.Unlock()

	session.mu.Lock()
	commitCount := len(session.commits)
	session.mu.Unlock()

	if commitCount != 1 {
		t.Fatalf(
			"Kafka poison commits=%d want=1",
			commitCount,
		)
	}
}

func TestD4Found007KafkaPoisonDLQFailureDoesNotCommit(
	t *testing.T,
) {
	record := &kgo.Record{
		Topic:     "orders-events",
		Partition: 0,
		Offset:    99,
		Value:     []byte("poison"),
	}

	session := &fakeKafkaConsumeSession{}
	dlq := &fakeKafkaPublishSession{
		err: errors.New(
			"synthetic DLQ failure",
		),
	}

	runner := NewKafkaConsumerRunner(
		session,
		dlq,
		"svc-worker",
	)

	err := runner.processRecord(
		context.Background(),
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 1,
			OnError: config.OnErrConfig{
				DLQ: true,
			},
		},
		record,
		func(
			context.Context,
			Message,
		) error {
			t.Fatal(
				"poison reached handler",
			)
			return nil
		},
	)

	if err == nil {
		t.Fatal(
			"Kafka poison DLQ failure accepted",
		)
	}

	session.mu.Lock()
	defer session.mu.Unlock()

	if len(session.commits) != 0 {
		t.Fatalf(
			"Kafka poison commits=%d want=0",
			len(session.commits),
		)
	}
}

func TestD4Found007RabbitMessageIDIsNotEventIDFallback(
	t *testing.T,
) {
	consumer := &fakeRabbitConsumeSession{}
	dlq := &d4PoisonRabbitPublisher{}

	runner := NewRabbitConsumerRunner(
		consumer,
		dlq,
		"svc-worker",
	)

	handlerCalls := 0

	err := runner.processDelivery(
		context.Background(),
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 1,
			OnError: config.OnErrConfig{
				Retry: 7,
				DLQ:   true,
			},
		},
		RabbitDelivery{
			deliveryTag: 21,
			EventID:     "",
			MessageID:   "legacy-message-id",
			Headers:     amqp.Table{},
			Payload:     []byte("poison"),
		},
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
			"Rabbit poison settlement: %v",
			err,
		)
	}

	if handlerCalls != 0 {
		t.Fatalf(
			"Rabbit poison handler calls=%d want=0",
			handlerCalls,
		)
	}

	if dlq.normalCalls != 0 {
		t.Fatalf(
			"Rabbit poison used normal publisher calls=%d",
			dlq.normalCalls,
		)
	}

	if dlq.poisonCalls != 1 {
		t.Fatalf(
			"Rabbit poison writes=%d want=1",
			dlq.poisonCalls,
		)
	}

	if rabbitHeaderString(
		dlq.headers,
		rabbitEventIDHeader,
	) != "" {
		t.Fatal(
			"Rabbit poison DLQ fabricated event_id",
		)
	}

	if rabbitHeaderString(
		dlq.headers,
		queuePoisonReasonField,
	) != queuePoisonInvalidEventID {
		t.Fatal(
			"Rabbit poison reason missing",
		)
	}

	consumer.mu.Lock()
	acks := consumer.acks
	consumer.mu.Unlock()

	if acks != 1 {
		t.Fatalf(
			"Rabbit poison ACKs=%d want=1",
			acks,
		)
	}
}

func TestD4Found007RabbitMessageIDMismatchIsPoison(
	t *testing.T,
) {
	consumer := &fakeRabbitConsumeSession{}
	dlq := &d4PoisonRabbitPublisher{}

	runner := NewRabbitConsumerRunner(
		consumer,
		dlq,
		"svc-worker",
	)

	err := runner.processDelivery(
		context.Background(),
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 1,
			OnError: config.OnErrConfig{
				DLQ: true,
			},
		},
		RabbitDelivery{
			deliveryTag: 22,
			EventID:     "event-a",
			MessageID:   "event-b",
			Headers: amqp.Table{
				rabbitEventIDHeader: "event-a",
			},
			Payload: []byte("poison"),
		},
		func(
			context.Context,
			Message,
		) error {
			t.Fatal(
				"mismatched Rabbit identity reached handler",
			)
			return nil
		},
	)

	if err != nil {
		t.Fatalf(
			"Rabbit mismatch settlement: %v",
			err,
		)
	}

	if rabbitHeaderString(
		dlq.headers,
		queuePoisonReasonField,
	) != queuePoisonEventIDMismatch {
		t.Fatal(
			"Rabbit mismatch poison reason missing",
		)
	}
}

func TestD4Found007RabbitPoisonReturnOverridesConfirm(
	t *testing.T,
) {
	returns := make(
		chan amqp.Return,
		1,
	)

	returns <- amqp.Return{
		ReplyCode:  amqp.NoRoute,
		ReplyText:  "NO_ROUTE",
		RoutingKey: "orders-events.dlq",
	}

	session := &AMQPPublishSession{
		returns: returns,
		declared: map[string]struct{}{
			"orders-events.dlq": {},
		},
	}

	err := session.settleConfirmedPoisonPublish(
		true,
		"orders-events.dlq",
	)

	if !errors.Is(
		err,
		errRabbitMandatoryPublishReturned,
	) {
		t.Fatalf(
			"Rabbit poison return error=%v",
			err,
		)
	}

	if _, ok := session.declared["orders-events.dlq"]; ok {
		t.Fatal(
			"returned poison queue remained cached",
		)
	}
}

func TestD4Found007RedisMissingEventIDPoisonDLQThenAck(
	t *testing.T,
) {
	store := &fakeStore{}

	runner := NewConsumerRunner(
		store,
		"svc-worker",
	)

	raw := RawMessage{
		ID: "9-1",
		Values: map[string]any{
			fieldPayload: "poison",
		},
	}

	handlerCalls := 0

	err := runner.processMessage(
		context.Background(),
		config.ConsumerConfig{
			Queue:       "orders_events",
			Concurrency: 1,
			OnError: config.OnErrConfig{
				Retry: 10,
				DLQ:   true,
			},
		},
		"svc-worker",
		raw,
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
			"Redis poison settlement: %v",
			err,
		)
	}

	if handlerCalls != 0 {
		t.Fatalf(
			"Redis poison handler calls=%d want=0",
			handlerCalls,
		)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.added) != 1 {
		t.Fatalf(
			"Redis poison DLQ writes=%d want=1",
			len(store.added),
		)
	}

	dlq := store.added[0]

	if dlq.stream !=
		"orders_events.dlq" {
		t.Fatalf(
			"Redis poison DLQ=%q",
			dlq.stream,
		)
	}

	if _, ok := dlq.values[fieldEventID]; ok {
		t.Fatal(
			"Redis poison DLQ fabricated event_id",
		)
	}

	if stringValue(
		dlq.values[queuePoisonReasonField],
	) != queuePoisonInvalidEventID {
		t.Fatal(
			"Redis poison reason missing",
		)
	}

	if len(store.acked) != 1 ||
		store.acked[0] != raw.ID {
		t.Fatalf(
			"Redis poison ACKs=%v want=[%s]",
			store.acked,
			raw.ID,
		)
	}
}

func TestD4Found007RedisEventIDParserRejectsMalformedValues(
	t *testing.T,
) {
	t.Parallel()

	tests := []struct {
		name   string
		values map[string]any
	}{
		{
			name:   "nil-map",
			values: nil,
		},
		{
			name: "missing",
			values: map[string]any{
				fieldPayload: "payload",
			},
		},
		{
			name: "empty-string",
			values: map[string]any{
				fieldEventID: "",
			},
		},
		{
			name: "whitespace-string",
			values: map[string]any{
				fieldEventID: "   ",
			},
		},
		{
			name: "empty-bytes",
			values: map[string]any{
				fieldEventID: []byte{},
			},
		},
		{
			name: "whitespace-bytes",
			values: map[string]any{
				fieldEventID: []byte("   "),
			},
		},
		{
			name: "integer",
			values: map[string]any{
				fieldEventID: 12345,
			},
		},
		{
			name: "boolean",
			values: map[string]any{
				fieldEventID: true,
			},
		},
	}

	for _, tc := range tests {
		tc := tc

		t.Run(
			tc.name,
			func(t *testing.T) {
				t.Parallel()

				got, err :=
					redisRequiredEventID(
						tc.values,
					)

				if !errors.Is(
					err,
					errQueueInvalidEventID,
				) {
					t.Fatalf(
						"error=%v want invalid event_id",
						err,
					)
				}

				if got != "" {
					t.Fatalf(
						"event_id=%q want empty",
						got,
					)
				}
			},
		)
	}
}

func TestD4Found007RedisEventIDParserAcceptsTextValues(
	t *testing.T,
) {
	t.Parallel()

	tests := []struct {
		name   string
		value  any
		expect string
	}{
		{
			name:   "string",
			value:  "event-redis-1",
			expect: "event-redis-1",
		},
		{
			name:   "trimmed-string",
			value:  "  event-redis-2  ",
			expect: "event-redis-2",
		},
		{
			name:   "bytes",
			value:  []byte("event-redis-3"),
			expect: "event-redis-3",
		},
	}

	for _, tc := range tests {
		tc := tc

		t.Run(
			tc.name,
			func(t *testing.T) {
				t.Parallel()

				got, err :=
					redisRequiredEventID(
						map[string]any{
							fieldEventID: tc.value,
						},
					)

				if err != nil {
					t.Fatalf(
						"redis event_id parse: %v",
						err,
					)
				}

				if got != tc.expect {
					t.Fatalf(
						"event_id=%q want=%q",
						got,
						tc.expect,
					)
				}
			},
		)
	}
}
