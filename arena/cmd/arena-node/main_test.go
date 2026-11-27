package main

import (
	"context"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
)

func TestRequiresQueueForAsyncProducerOrConsumer(
	t *testing.T,
) {
	base := config.Config{}

	if requiresQueue(base) {
		t.Fatal("empty config unexpectedly requires queue")
	}

	producer := base
	producer.Endpoints = []config.EndpointConfig{
		{
			Calls: []config.CallConfig{
				{
					Kind:   "async_publish",
					Target: "queue:orders_events",
				},
			},
		},
	}

	if !requiresQueue(producer) {
		t.Fatal("async producer did not require queue")
	}

	consumer := base
	consumer.Consumers = []config.ConsumerConfig{
		{
			Queue:       "orders_events",
			Concurrency: 1,
		},
	}

	if !requiresQueue(consumer) {
		t.Fatal("consumer did not require queue")
	}
}

func TestOpenQueueStoreRejectsMissingAddressBeforeDial(
	t *testing.T,
) {
	_, _, err := openQueueStore(
		context.Background(),
		func(string) string {
			return ""
		},
	)
	if err == nil {
		t.Fatal(
			"missing queue Redis address unexpectedly accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		queueRedisAddrEnv,
	) {
		t.Fatalf(
			"error=%q, want env contract %q",
			err,
			queueRedisAddrEnv,
		)
	}
}

func TestConsumerWorkHandlerExecutesConfiguredWork(
	t *testing.T,
) {
	sampler := config.NewSampler(900)

	handler := consumerWorkHandler(
		sampler,
		config.ConsumerConfig{
			Queue: "orders_events",
			Work: config.WorkConfig{
				CPUMs: config.Dist{
					Kind:  "fixed",
					Value: 0,
				},
				AllocKB: config.Dist{
					Kind:  "fixed",
					Value: 1,
				},
			},
		},
	)

	err := handler(
		context.Background(),
		arenaqueue.Message{
			EventID: "event-1",
		},
	)
	if err != nil {
		t.Fatalf(
			"valid consumer work failed: %v",
			err,
		)
	}

	badHandler := consumerWorkHandler(
		sampler,
		config.ConsumerConfig{
			Queue: "orders_events",
			Work: config.WorkConfig{
				CPUMs: config.Dist{
					Kind: "unsupported",
				},
				AllocKB: config.Dist{
					Kind:  "fixed",
					Value: 0,
				},
			},
		},
	)

	if err := badHandler(
		context.Background(),
		arenaqueue.Message{},
	); err == nil {
		t.Fatal(
			"invalid configured consumer work unexpectedly succeeded",
		)
	}
}
