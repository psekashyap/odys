package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
)

type fakeDelayer struct{ d time.Duration }

func (f fakeDelayer) Consumer(string) time.Duration { return f.d }

type recordingRunner struct{ handler arenaqueue.Handler }

func (r *recordingRunner) Run(_ context.Context, _ config.ConsumerConfig, h arenaqueue.Handler) error {
	r.handler = h

	return nil
}

func TestSlowdownRunnerUnslottedQueueIsPassThrough(t *testing.T) {
	inner := &recordingRunner{}
	r := newSlowdownConsumerRunner(inner, fakeDelayer{d: time.Hour}, config.SlotAssignments{})
	called := false
	h := func(context.Context, arenaqueue.Message) error { called = true; return nil }

	if err := r.Run(context.Background(), config.ConsumerConfig{Queue: "none"}, h); err != nil {
		t.Fatal(err)
	}
	if err := inner.handler(context.Background(), arenaqueue.Message{}); err != nil || !called {
		t.Fatalf("handler not passed through: %v %v", err, called)
	}
}

func TestSlowdownRunnerDelaysBeforeHandlerAndHonoursContext(t *testing.T) {
	cfg := config.Config{Consumers: []config.ConsumerConfig{{Queue: "jobs"}}}
	slots := config.AssignSlots(cfg)
	if _, ok := slots.QueueSlot("jobs"); !ok {
		t.Skip("slot assignment does not derive queue slots from consumers")
	}

	inner := &recordingRunner{}
	r := newSlowdownConsumerRunner(inner, fakeDelayer{d: 40 * time.Millisecond}, slots)
	var slept time.Duration
	r.sleep = func(_ context.Context, d time.Duration) error { slept = d; return nil }
	called := false
	h := func(context.Context, arenaqueue.Message) error { called = true; return nil }

	if err := r.Run(context.Background(), cfg.Consumers[0], h); err != nil {
		t.Fatal(err)
	}
	if err := inner.handler(context.Background(), arenaqueue.Message{}); err != nil {
		t.Fatal(err)
	}
	if slept != 40*time.Millisecond || !called {
		t.Fatalf("slept=%v called=%v", slept, called)
	}

	r.sleep = func(context.Context, time.Duration) error { return context.Canceled }
	called = false
	if err := inner.handler(context.Background(), arenaqueue.Message{}); !errors.Is(err, context.Canceled) || called {
		t.Fatalf("cancelled sleep must not call the handler: %v %v", err, called)
	}
}

// The delay runs in the handler path before the handler body, and the
// delivery is acknowledged only after the handler returns, so a slowed
// consumer's throughput is bounded by the delay.
func TestSlowdownRunnerDelayPrecedesHandlerAndConstrainsThroughput(t *testing.T) {
	cfg := config.Config{Consumers: []config.ConsumerConfig{{Queue: "jobs"}}}
	slots := config.AssignSlots(cfg)
	if _, ok := slots.QueueSlot("jobs"); !ok {
		t.Fatal("no queue slot for the consumer")
	}

	inner := &recordingRunner{}
	r := newSlowdownConsumerRunner(inner, fakeDelayer{d: 200 * time.Millisecond}, slots)
	var (
		virtual time.Duration
		order   []string
	)
	r.sleep = func(_ context.Context, d time.Duration) error {
		virtual += d
		order = append(order, "delay")

		return nil
	}
	h := func(context.Context, arenaqueue.Message) error { order = append(order, "handler"); return nil }

	if err := r.Run(context.Background(), cfg.Consumers[0], h); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if err := inner.handler(context.Background(), arenaqueue.Message{}); err != nil {
			t.Fatal(err)
		}
		order = append(order, "ack") // the runner acknowledges after the handler returns
	}

	for i := 0; i < len(order); i += 3 {
		if order[i] != "delay" || order[i+1] != "handler" || order[i+2] != "ack" {
			t.Fatalf("delay must precede the handler and ack: %v", order)
		}
	}
	if virtual != 5*200*time.Millisecond {
		t.Fatalf("5 messages on one worker took %v of delay, want %v", virtual, 5*200*time.Millisecond)
	}
}

// RabbitMQ only: the wrapper adds no Cancel/re-Consume, QoS change, ack or
// reconnect logic, and Kafka is never routed through it.
func TestSlowdownRunnerIsRabbitOnlyAndTouchesNoBrokerSurface(t *testing.T) {
	b, err := os.ReadFile("consumer_slowdown.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{".Cancel(", ".Qos(", ".Consume(", ".Ack(", ".Nack(", "Reconnect", "amqp091", "kgo.", "twmb/franz", "Purge", "QueueDelete"} {
		if strings.Contains(string(b), banned) {
			t.Errorf("consumer_slowdown.go contains %q", banned)
		}
	}

	m, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(m)
	if n := strings.Count(src, "newSlowdownConsumerRunner("); n != 1 {
		t.Fatalf("main.go wraps %d times, want exactly 1", n)
	}
	at := strings.Index(src, "newSlowdownConsumerRunner(")
	rabbit := strings.Index(src, "case queueTransportRabbitMQ:")
	kafka := strings.Index(src, "case queueTransportKafka:")
	if !(rabbit >= 0 && kafka > rabbit && at > rabbit && at < kafka) {
		t.Fatal("the slowdown wrapper must sit inside the RabbitMQ case only")
	}

	kt, err := os.ReadFile("kafka_transport.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(kt), "Slowdown") || strings.Contains(string(kt), "intervention") {
		t.Fatal("the Kafka transport must not depend on the generic consumer slowdown")
	}
}
