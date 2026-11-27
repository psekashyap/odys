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

type d4Found012RedisCancelStore struct {
	*fakeStore
	cancel  context.CancelFunc
	finalID string
}

func (s *d4Found012RedisCancelStore) Ack(
	ctx context.Context,
	stream string,
	group string,
	ids ...string,
) (int64, error) {
	n, err := s.fakeStore.Ack(
		ctx,
		stream,
		group,
		ids...,
	)
	if err != nil {
		return n, err
	}

	for _, id := range ids {
		if id == s.finalID &&
			s.cancel != nil {
			s.cancel()
			break
		}
	}

	return n, nil
}

func TestD4Found012RedisPoisonThenValidContinues(
	t *testing.T,
) {
	for _, dlqEnabled := range []bool{
		false,
		true,
	} {
		dlqEnabled := dlqEnabled

		t.Run(
			map[bool]string{
				false: "dlq-disabled",
				true:  "dlq-enabled",
			}[dlqEnabled],
			func(t *testing.T) {
				ctx, cancel :=
					context.WithCancel(
						context.Background(),
					)
				defer cancel()

				base := &fakeStore{
					messages: []RawMessage{
						{
							ID: "1-0",
							Values: map[string]any{
								fieldPayload: "poison",
							},
						},
						{
							ID: "2-0",
							Values: map[string]any{
								fieldEventID: "evt-valid-redis",
								fieldPayload: "valid",
							},
						},
					},
				}

				store :=
					&d4Found012RedisCancelStore{
						fakeStore: base,
						cancel:    cancel,
						finalID:   "2-0",
					}

				runner := NewConsumerRunner(
					store,
					"svc-worker",
				)

				handlerCalls := 0

				err := runner.Run(
					ctx,
					config.ConsumerConfig{
						Queue:       "orders_events",
						Concurrency: 1,
						OnError: config.OnErrConfig{
							Retry: 3,
							DLQ:   dlqEnabled,
						},
					},
					func(
						_ context.Context,
						message Message,
					) error {
						handlerCalls++

						if message.EventID !=
							"evt-valid-redis" {
							return errors.New(
								"poison reached Redis handler",
							)
						}

						return nil
					},
				)

				if err != nil {
					t.Fatalf(
						"Redis Run after poison: %v",
						err,
					)
				}

				if handlerCalls != 1 {
					t.Fatalf(
						"Redis handler calls=%d want=1",
						handlerCalls,
					)
				}

				base.mu.Lock()
				acked := append(
					[]string(nil),
					base.acked...,
				)
				dlqWrites :=
					len(base.added)
				base.mu.Unlock()

				if len(acked) != 2 ||
					acked[0] != "1-0" ||
					acked[1] != "2-0" {
					t.Fatalf(
						"Redis ACK sequence=%v",
						acked,
					)
				}

				wantDLQ := 0
				if dlqEnabled {
					wantDLQ = 1
				}

				if dlqWrites != wantDLQ {
					t.Fatalf(
						"Redis DLQ writes=%d want=%d",
						dlqWrites,
						wantDLQ,
					)
				}
			},
		)
	}
}

func TestD4Found012KafkaPoisonThenValidContinues(
	t *testing.T,
) {
	for _, dlqEnabled := range []bool{
		false,
		true,
	} {
		dlqEnabled := dlqEnabled

		t.Run(
			map[bool]string{
				false: "dlq-disabled",
				true:  "dlq-enabled",
			}[dlqEnabled],
			func(t *testing.T) {
				ctx, cancel :=
					context.WithCancel(
						context.Background(),
					)
				defer cancel()

				poison := &kgo.Record{
					Topic:     "orders-events",
					Partition: 0,
					Offset:    10,
					Value:     []byte("poison"),
				}

				valid := &kgo.Record{
					Topic:     "orders-events",
					Partition: 0,
					Offset:    11,
					Headers: []kgo.RecordHeader{
						{
							Key: kafkaEventIDHeader,
							Value: []byte(
								"evt-valid-kafka",
							),
						},
					},
					Value: []byte("valid"),
				}

				session :=
					&fakeKafkaConsumeSession{
						records: []*kgo.Record{
							poison,
							valid,
						},
					}

				commitCount := 0
				session.onCommit = func() {
					commitCount++
					if commitCount == 2 {
						cancel()
					}
				}

				dlq :=
					&fakeKafkaPublishSession{}

				runner :=
					NewKafkaConsumerRunner(
						session,
						dlq,
						"svc-worker",
					)

				handlerCalls := 0

				err := runner.Run(
					ctx,
					config.ConsumerConfig{
						Queue:       "orders-events",
						Concurrency: 1,
						OnError: config.OnErrConfig{
							Retry: 3,
							DLQ:   dlqEnabled,
						},
					},
					func(
						_ context.Context,
						message Message,
					) error {
						handlerCalls++

						if message.EventID !=
							"evt-valid-kafka" {
							return errors.New(
								"poison reached Kafka handler",
							)
						}

						return nil
					},
				)

				if err != nil {
					t.Fatalf(
						"Kafka Run after poison: %v",
						err,
					)
				}

				if handlerCalls != 1 {
					t.Fatalf(
						"Kafka handler calls=%d want=1",
						handlerCalls,
					)
				}

				session.mu.Lock()
				commits := append(
					[]*kgo.Record(nil),
					session.commits...,
				)
				session.mu.Unlock()

				if len(commits) != 2 ||
					commits[0] != poison ||
					commits[1] != valid {
					t.Fatalf(
						"Kafka commit sequence invalid",
					)
				}

				dlq.mu.Lock()
				dlqWrites :=
					len(dlq.records)
				dlq.mu.Unlock()

				wantDLQ := 0
				if dlqEnabled {
					wantDLQ = 1
				}

				if dlqWrites != wantDLQ {
					t.Fatalf(
						"Kafka DLQ writes=%d want=%d",
						dlqWrites,
						wantDLQ,
					)
				}
			},
		)
	}
}

func TestD4Found012RabbitPoisonThenValidContinues(
	t *testing.T,
) {
	tests := []struct {
		name    string
		dlq     bool
		poison  RabbitDelivery
		wantDLQ int
	}{
		{
			name: "missing-id-dlq-disabled",
			dlq:  false,
			poison: RabbitDelivery{
				deliveryTag: 20,
				Payload:     []byte("poison"),
			},
		},
		{
			name: "missing-id-dlq-enabled",
			dlq:  true,
			poison: RabbitDelivery{
				deliveryTag: 21,
				Payload:     []byte("poison"),
			},
			wantDLQ: 1,
		},
		{
			name: "mismatch-dlq-disabled",
			dlq:  false,
			poison: RabbitDelivery{
				deliveryTag: 22,
				EventID:     "event-a",
				MessageID:   "event-b",
				Headers: amqp.Table{
					rabbitEventIDHeader: "event-a",
				},
				Payload: []byte("poison"),
			},
		},
		{
			name: "mismatch-dlq-enabled",
			dlq:  true,
			poison: RabbitDelivery{
				deliveryTag: 23,
				EventID:     "event-a",
				MessageID:   "event-b",
				Headers: amqp.Table{
					rabbitEventIDHeader: "event-a",
				},
				Payload: []byte("poison"),
			},
			wantDLQ: 1,
		},
	}

	for _, tc := range tests {
		tc := tc

		t.Run(
			tc.name,
			func(t *testing.T) {
				ctx, cancel :=
					context.WithCancel(
						context.Background(),
					)
				defer cancel()

				deliveries := make(
					chan RabbitDelivery,
					2,
				)

				deliveries <- tc.poison
				deliveries <- RabbitDelivery{
					deliveryTag: 30,
					EventID:     "evt-valid-rabbit",
					MessageID:   "evt-valid-rabbit",
					Headers: amqp.Table{
						rabbitEventIDHeader: "evt-valid-rabbit",
					},
					Payload: []byte("valid"),
				}

				session :=
					&fakeRabbitConsumeSession{
						deliveries: deliveries,
					}

				ackCount := 0
				session.onAck = func() {
					ackCount++
					if ackCount == 2 {
						cancel()
					}
				}

				dlq :=
					&d4PoisonRabbitPublisher{}

				runner :=
					NewRabbitConsumerRunner(
						session,
						dlq,
						"svc-worker",
					)

				handlerCalls := 0

				err := runner.Run(
					ctx,
					config.ConsumerConfig{
						Queue:       "orders-events",
						Concurrency: 1,
						OnError: config.OnErrConfig{
							Retry: 3,
							DLQ:   tc.dlq,
						},
					},
					func(
						_ context.Context,
						message Message,
					) error {
						handlerCalls++

						if message.EventID !=
							"evt-valid-rabbit" {
							return errors.New(
								"poison reached Rabbit handler",
							)
						}

						return nil
					},
				)

				if err != nil {
					t.Fatalf(
						"Rabbit Run after poison: %v",
						err,
					)
				}

				if handlerCalls != 1 {
					t.Fatalf(
						"Rabbit handler calls=%d want=1",
						handlerCalls,
					)
				}

				session.mu.Lock()
				acks := session.acks
				session.mu.Unlock()

				if acks != 2 {
					t.Fatalf(
						"Rabbit ACKs=%d want=2",
						acks,
					)
				}

				if dlq.poisonCalls !=
					tc.wantDLQ {
					t.Fatalf(
						"Rabbit poison DLQ calls=%d want=%d",
						dlq.poisonCalls,
						tc.wantDLQ,
					)
				}

				if dlq.normalCalls != 0 {
					t.Fatalf(
						"Rabbit poison used normal publisher",
					)
				}
			},
		)
	}
}

type d4Found012RedisDLQFailureStore struct {
	*fakeStore
}

func (s *d4Found012RedisDLQFailureStore) Add(
	ctx context.Context,
	stream string,
	values map[string]any,
) (string, error) {
	if strings.HasSuffix(
		stream,
		".dlq",
	) {
		return "",
			errors.New(
				"synthetic Redis DLQ failure",
			)
	}

	return s.fakeStore.Add(
		ctx,
		stream,
		values,
	)
}

func TestD4Found012RedisPoisonDLQFailureDoesNotAck(
	t *testing.T,
) {
	base := &fakeStore{}

	runner := NewConsumerRunner(
		&d4Found012RedisDLQFailureStore{
			fakeStore: base,
		},
		"svc-worker",
	)

	handlerCalls := 0

	err := runner.processMessage(
		context.Background(),
		config.ConsumerConfig{
			Queue:       "orders_events",
			Concurrency: 1,
			OnError: config.OnErrConfig{
				DLQ: true,
			},
		},
		"svc-worker",
		RawMessage{
			ID: "failure-1",
			Values: map[string]any{
				fieldPayload: "poison",
			},
		},
		func(
			context.Context,
			Message,
		) error {
			handlerCalls++
			return nil
		},
	)

	if err == nil {
		t.Fatal(
			"Redis poison DLQ failure accepted",
		)
	}

	if handlerCalls != 0 {
		t.Fatalf(
			"Redis handler calls=%d want=0",
			handlerCalls,
		)
	}

	base.mu.Lock()
	defer base.mu.Unlock()

	if len(base.acked) != 0 {
		t.Fatalf(
			"Redis ACKs=%v want none",
			base.acked,
		)
	}
}

func TestD4Found012KafkaPoisonDLQFailureDoesNotCommit(
	t *testing.T,
) {
	record := &kgo.Record{
		Topic:     "orders-events",
		Partition: 0,
		Offset:    77,
		Value:     []byte("poison"),
	}

	session :=
		&fakeKafkaConsumeSession{}

	dlq :=
		&fakeKafkaPublishSession{
			err: errors.New(
				"synthetic Kafka DLQ failure",
			),
		}

	runner :=
		NewKafkaConsumerRunner(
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
				DLQ: true,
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

	if err == nil {
		t.Fatal(
			"Kafka poison DLQ failure accepted",
		)
	}

	if handlerCalls != 0 {
		t.Fatalf(
			"Kafka handler calls=%d want=0",
			handlerCalls,
		)
	}

	session.mu.Lock()
	defer session.mu.Unlock()

	if len(session.commits) != 0 {
		t.Fatalf(
			"Kafka commits=%d want=0",
			len(session.commits),
		)
	}
}

func TestD4Found012RabbitPoisonDLQFailureDoesNotAck(
	t *testing.T,
) {
	tests := []RabbitDelivery{
		{
			deliveryTag: 80,
			Payload:     []byte("poison"),
		},
		{
			deliveryTag: 81,
			EventID:     "event-a",
			MessageID:   "event-b",
			Headers: amqp.Table{
				rabbitEventIDHeader: "event-a",
			},
			Payload: []byte("poison"),
		},
	}

	for _, delivery := range tests {
		session :=
			&fakeRabbitConsumeSession{}

		dlq :=
			&d4PoisonRabbitPublisher{
				err: errors.New(
					"synthetic Rabbit DLQ failure",
				),
			}

		runner :=
			NewRabbitConsumerRunner(
				session,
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
					DLQ: true,
				},
			},
			delivery,
			func(
				context.Context,
				Message,
			) error {
				handlerCalls++
				return nil
			},
		)

		if err == nil {
			t.Fatal(
				"Rabbit poison DLQ failure accepted",
			)
		}

		if handlerCalls != 0 {
			t.Fatalf(
				"Rabbit handler calls=%d want=0",
				handlerCalls,
			)
		}

		session.mu.Lock()
		acks := session.acks
		session.mu.Unlock()

		if acks != 0 {
			t.Fatalf(
				"Rabbit ACKs=%d want=0",
				acks,
			)
		}
	}
}
