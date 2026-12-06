package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
)

func TestB06K1BQueueTransportAcceptsKafka(
	t *testing.T,
) {
	got, err := resolveQueueTransport(
		func(name string) string {
			if name == queueTransportEnv {
				return queueTransportKafka
			}

			return ""
		},
	)
	if err != nil {
		t.Fatalf(
			"Kafka transport rejected: %v",
			err,
		)
	}

	if got != queueTransportKafka {
		t.Fatalf(
			"transport=%q want=%q",
			got,
			queueTransportKafka,
		)
	}
}

func TestB06K1BMissingKafkaBrokersRejectedBeforeOpen(
	t *testing.T,
) {
	_, err := openKafkaQueue(
		context.Background(),
		func(string) string {
			return ""
		},
	)

	if err == nil {
		t.Fatal(
			"missing Kafka brokers unexpectedly accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		queueKafkaBrokersEnv,
	) {
		t.Fatalf(
			"error=%q missing env contract %q",
			err,
			queueKafkaBrokersEnv,
		)
	}
}

func TestB06K1BKafkaBrokerListIsTrimmedAndValidated(
	t *testing.T,
) {
	brokers, err := resolveKafkaBrokers(
		func(name string) string {
			if name == queueKafkaBrokersEnv {
				return " kafka-a:9092 , kafka-b:9092 "
			}

			return ""
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if len(brokers) != 2 {
		t.Fatalf(
			"brokers=%v want 2",
			brokers,
		)
	}

	if brokers[0] != "kafka-a:9092" ||
		brokers[1] != "kafka-b:9092" {
		t.Fatalf(
			"normalized brokers=%v",
			brokers,
		)
	}

	_, err = resolveKafkaBrokers(
		func(name string) string {
			if name == queueKafkaBrokersEnv {
				return "kafka-a:9092,,kafka-b:9092"
			}

			return ""
		},
	)

	if err == nil {
		t.Fatal(
			"Kafka broker list with empty element accepted",
		)
	}
}

func TestB06K1BKafkaStartupRetryIsBounded(
	t *testing.T,
) {
	attempts := 0

	_, err := openKafkaQueueWithRetryPolicy(
		context.Background(),
		func(string) string {
			return "unused"
		},
		startupRetryPolicy{
			MaxAttempts:    3,
			AttemptTimeout: 20 * time.Millisecond,
			Backoff:        0,
		},
		func(
			context.Context,
			func(string) string,
		) (*kafkaQueueResources, error) {
			attempts++

			return nil, errors.New(
				"synthetic Kafka unavailable",
			)
		},
	)

	if err == nil {
		t.Fatal(
			"permanently unavailable Kafka unexpectedly opened",
		)
	}

	if attempts != 3 {
		t.Fatalf(
			"startup attempts=%d want=3",
			attempts,
		)
	}

	if !strings.Contains(
		err.Error(),
		"after 3 attempts",
	) {
		t.Fatalf(
			"error=%q missing bounded retry evidence",
			err,
		)
	}
}

func TestB09K1BKafkaRuntimeRejectsUnsafeConcurrencyBeforeBrokerAccess(
	t *testing.T,
) {
	runner := newKafkaRuntimeConsumer(
		[]string{
			"127.0.0.1:1",
		},
		nil,
		"svc-worker",
		nil,
		nil,
		nil,
		nil,
		config.SlotAssignments{},
	)

	err := runner.Run(
		context.Background(),
		config.ConsumerConfig{
			Queue:       "orders-events",
			Concurrency: 2,
		},
		func(
			context.Context,
			arenaqueue.Message,
		) error {
			return nil
		},
	)

	if err == nil {
		t.Fatal(
			"unsafe Kafka runtime concurrency accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		"exactly 1",
	) {
		t.Fatalf(
			"concurrency rejection=%q",
			err,
		)
	}
}
