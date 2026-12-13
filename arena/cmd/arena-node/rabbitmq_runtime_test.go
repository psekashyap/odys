package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestB02R3QueueTransportDefaultsToRedisStreams(
	t *testing.T,
) {
	got, err := resolveQueueTransport(
		func(string) string {
			return ""
		},
	)
	if err != nil {
		t.Fatalf(
			"default transport resolution failed: %v",
			err,
		)
	}

	if got != queueTransportRedisStreams {
		t.Fatalf(
			"default transport=%q want=%q",
			got,
			queueTransportRedisStreams,
		)
	}
}

func TestB02R3QueueTransportAcceptsRabbitMQ(
	t *testing.T,
) {
	got, err := resolveQueueTransport(
		func(name string) string {
			if name == queueTransportEnv {
				return queueTransportRabbitMQ
			}
			return ""
		},
	)
	if err != nil {
		t.Fatalf(
			"RabbitMQ transport rejected: %v",
			err,
		)
	}

	if got != queueTransportRabbitMQ {
		t.Fatalf(
			"transport=%q want=%q",
			got,
			queueTransportRabbitMQ,
		)
	}
}

func TestB02R3QueueTransportRejectsUnknownValue(
	t *testing.T,
) {
	_, err := resolveQueueTransport(
		func(name string) string {
			if name == queueTransportEnv {
				return "unknown-provider"
			}
			return ""
		},
	)
	if err == nil {
		t.Fatal(
			"unknown async transport unexpectedly accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		queueTransportEnv,
	) {
		t.Fatalf(
			"error=%q missing transport env contract",
			err,
		)
	}
}

func TestB02R3RabbitMQMissingURLRejectedBeforeDial(
	t *testing.T,
) {
	_, err := openRabbitQueue(
		context.Background(),
		func(string) string {
			return ""
		},
	)
	if err == nil {
		t.Fatal(
			"missing RabbitMQ URL unexpectedly accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		queueRabbitMQURLEnv,
	) {
		t.Fatalf(
			"error=%q want env contract %q",
			err,
			queueRabbitMQURLEnv,
		)
	}
}

func TestB02R3RabbitMQStartupRetryIsBounded(
	t *testing.T,
) {
	attempts := 0

	_, err := openRabbitQueueWithRetryPolicy(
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
		) (*rabbitQueueResources, error) {
			attempts++
			return nil, errors.New(
				"synthetic RabbitMQ unavailable",
			)
		},
	)

	if err == nil {
		t.Fatal(
			"permanently unavailable RabbitMQ unexpectedly opened",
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
