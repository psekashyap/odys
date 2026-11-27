package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

func TestB02R3LiveRabbitMQRoundTrip(
	t *testing.T,
) {
	if os.Getenv("ARENA_RABBITMQ_LIVE") != "1" {
		t.Skip(
			"set ARENA_RABBITMQ_LIVE=1 for real broker qualification",
		)
	}

	if os.Getenv(queueRabbitMQURLEnv) == "" {
		t.Fatalf(
			"%s is required in explicit live mode",
			queueRabbitMQURLEnv,
		)
	}

	ctx, cancel := context.WithTimeout(
		context.Background(),
		15*time.Second,
	)
	defer cancel()

	resources, err :=
		openRabbitQueueWithStartupRetry(
			ctx,
			os.Getenv,
		)
	if err != nil {
		t.Fatalf(
			"open real RabbitMQ: %v",
			err,
		)
	}
	defer func() {
		_ = resources.Close()
	}()

	tracer := otel.Tracer(
		"arena/day4b/rabbitmq-live-r3",
	)
	propagator := propagation.TraceContext{}

	publisher :=
		arenaqueue.NewRabbitPublisherWithTelemetry(
			resources.publishSession,
			tracer,
			propagator,
		)

	slots := config.AssignSlots(
		config.Config{},
	)

	consumer :=
		newRabbitRuntimeConsumer(
			resources.connection,
			resources.publishSession,
			"r3-live-worker",
			tracer,
			propagator,
			nil,
			nil,
			slots,
		)

	queueName := fmt.Sprintf(
		"arena-day4b-r3-%d",
		time.Now().UnixNano(),
	)

	consumerCtx, cancelConsumer :=
		context.WithCancel(ctx)

	received := make(
		chan arenaqueue.Message,
		1,
	)
	consumerErr := make(
		chan error,
		1,
	)

	go func() {
		consumerErr <- consumer.Run(
			consumerCtx,
			config.ConsumerConfig{
				Queue:       queueName,
				Concurrency: 1,
				OnError: config.OnErrConfig{
					Retry: 1,
					DLQ:   true,
				},
			},
			func(
				_ context.Context,
				message arenaqueue.Message,
			) error {
				select {
				case received <- message:
				default:
				}
				return nil
			},
		)
	}()

	payload := []byte(
		"day4b-r3-real-rabbitmq",
	)

	result := publisher.PublishEvent(
		ctx,
		"q0",
		config.CallConfig{
			Kind: "async_publish",
			Target: "queue:" +
				queueName,
		},
		payload,
	)

	if !result.OK {
		cancelConsumer()
		t.Fatalf(
			"real RabbitMQ publish failed: %v",
			result.Err,
		)
	}

	select {
	case message := <-received:
		if message.EventID != result.EventID {
			cancelConsumer()
			t.Fatalf(
				"consumer event_id=%q publisher event_id=%q",
				message.EventID,
				result.EventID,
			)
		}

		if !bytes.Equal(
			message.Payload,
			payload,
		) {
			cancelConsumer()
			t.Fatalf(
				"consumer payload=%q want=%q",
				message.Payload,
				payload,
			)
		}

	case <-ctx.Done():
		cancelConsumer()
		t.Fatalf(
			"real RabbitMQ message not consumed: %v",
			ctx.Err(),
		)
	}

	cancelConsumer()

	select {
	case err := <-consumerErr:
		if err != nil {
			t.Fatalf(
				"RabbitMQ consumer shutdown failed: %v",
				err,
			)
		}

	case <-time.After(5 * time.Second):
		t.Fatal(
			"RabbitMQ consumer did not stop after cancellation",
		)
	}

	t.Logf(
		"R3_REAL_RABBITMQ_ROUNDTRIP=PASS event_id=%s",
		result.EventID,
	)
}
