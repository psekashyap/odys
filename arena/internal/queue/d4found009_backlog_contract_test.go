package queue

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/twmb/franz-go/pkg/kadm"
)

type d4Found009Metrics struct {
	mu     sync.Mutex
	slots  []string
	depths []float64
}

func (m *d4Found009Metrics) SetQueueDepth(
	slot string,
	depth float64,
) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.slots = append(
		m.slots,
		slot,
	)

	m.depths = append(
		m.depths,
		depth,
	)
}

func (m *d4Found009Metrics) ObserveQueueConsume(
	string,
	time.Duration,
) {
}

type d4Found009Backlog struct {
	depth int64
	err   error
	calls int
}

func (b *d4Found009Backlog) Backlog(
	context.Context,
	string,
) (int64, error) {
	b.calls++

	if b.err != nil {
		return 0, b.err
	}

	return b.depth, nil
}

func d4Found009Slots(
	queue string,
) config.SlotAssignments {
	return config.AssignSlots(
		config.Config{
			Consumers: []config.ConsumerConfig{
				{
					Queue:       queue,
					Concurrency: 1,
				},
			},
		},
	)
}

func TestD4Found009CanonicalBacklogUsesOnlyLocalSlot(
	t *testing.T,
) {
	const queueName = "private-orders-topic"

	metrics :=
		&d4Found009Metrics{}

	backlog :=
		&d4Found009Backlog{
			depth: 7,
		}

	ok := observeCanonicalQueueDepth(
		context.Background(),
		metrics,
		d4Found009Slots(
			queueName,
		),
		queueName,
		backlog,
	)

	if !ok {
		t.Fatal(
			"canonical queue depth was not emitted",
		)
	}

	if backlog.calls != 1 {
		t.Fatalf(
			"backlog calls=%d want=1",
			backlog.calls,
		)
	}

	metrics.mu.Lock()
	defer metrics.mu.Unlock()

	if len(metrics.slots) != 1 ||
		metrics.slots[0] != "q0" {
		t.Fatalf(
			"slots=%v want [q0]",
			metrics.slots,
		)
	}

	if len(metrics.depths) != 1 ||
		metrics.depths[0] != 7 {
		t.Fatalf(
			"depths=%v want [7]",
			metrics.depths,
		)
	}
}

func TestD4Found009BacklogFailureIsBestEffort(
	t *testing.T,
) {
	const queueName = "private-orders-topic"

	metrics :=
		&d4Found009Metrics{}

	backlog :=
		&d4Found009Backlog{
			err: errors.New(
				"synthetic backlog failure",
			),
		}

	if observeCanonicalQueueDepth(
		context.Background(),
		metrics,
		d4Found009Slots(
			queueName,
		),
		queueName,
		backlog,
	) {
		t.Fatal(
			"failed observation emitted queue depth",
		)
	}

	metrics.mu.Lock()
	defer metrics.mu.Unlock()

	if len(metrics.depths) != 0 {
		t.Fatalf(
			"unexpected depth samples=%v",
			metrics.depths,
		)
	}
}

func TestD4Found009DisabledMetricSkipsBrokerObservation(
	t *testing.T,
) {
	const queueName = "private-orders-topic"

	rawMetrics :=
		&d4Found009Metrics{}

	metrics :=
		FilterQueueDepthMetrics(
			rawMetrics,
			false,
		)

	backlog :=
		&d4Found009Backlog{
			depth: 9,
		}

	if observeCanonicalQueueDepth(
		context.Background(),
		metrics,
		d4Found009Slots(
			queueName,
		),
		queueName,
		backlog,
	) {
		t.Fatal(
			"disabled metric emitted observation",
		)
	}

	if backlog.calls != 0 {
		t.Fatalf(
			"disabled metric broker queries=%d want=0",
			backlog.calls,
		)
	}
}

func TestD4Found009KafkaTopicLagUsesRequestedTopicOnly(
	t *testing.T,
) {
	totals := kadm.GroupTopicsLag{
		"orders-private": {
			Topic: "orders-private",
			Lag:   11,
		},
		"other-private": {
			Topic: "other-private",
			Lag:   99,
		},
	}

	got, err :=
		kafkaTopicLagFromTotals(
			totals,
			"orders-private",
		)
	if err != nil {
		t.Fatalf(
			"Kafka topic lag: %v",
			err,
		)
	}

	if got != 11 {
		t.Fatalf(
			"Kafka lag=%d want=11",
			got,
		)
	}
}

func TestD4Found009KafkaUnknownLagFailsSample(
	t *testing.T,
) {
	totals := kadm.GroupTopicsLag{
		"orders-private": {
			Topic: "orders-private",
			Lag:   -1,
		},
	}

	if _, err :=
		kafkaTopicLagFromTotals(
			totals,
			"orders-private",
		); err == nil {
		t.Fatal(
			"negative Kafka lag accepted",
		)
	}
}

func TestD4Found009RabbitOutstandingIncludesUnacked(
	t *testing.T,
) {
	got, err :=
		rabbitOutstandingWork(
			4,
			3,
		)
	if err != nil {
		t.Fatalf(
			"Rabbit outstanding work: %v",
			err,
		)
	}

	if got != 7 {
		t.Fatalf(
			"Rabbit outstanding=%d want=7",
			got,
		)
	}
}

func TestD4Found009RabbitOutstandingRejectsNegative(
	t *testing.T,
) {
	if _, err :=
		rabbitOutstandingWork(
			-1,
			0,
		); err == nil {
		t.Fatal(
			"negative Rabbit ready count accepted",
		)
	}
}

func TestD4Found009RabbitOutstandingRejectsOverflow(
	t *testing.T,
) {
	if _, err :=
		rabbitOutstandingWork(
			math.MaxInt64,
			1,
		); err == nil {
		t.Fatal(
			"Rabbit backlog overflow accepted",
		)
	}
}

func TestD4Found009RabbitUnackedAccounting(
	t *testing.T,
) {
	session :=
		&AMQPConsumeSession{}

	session.markRabbitDelivered()
	session.markRabbitDelivered()

	if got :=
		session.rabbitUnacked(); got != 2 {
		t.Fatalf(
			"Rabbit unacked=%d want=2",
			got,
		)
	}

	session.markRabbitAcknowledged()

	if got :=
		session.rabbitUnacked(); got != 1 {
		t.Fatalf(
			"Rabbit unacked=%d want=1",
			got,
		)
	}

	session.markRabbitAcknowledged()
	session.markRabbitAcknowledged()

	if got :=
		session.rabbitUnacked(); got != 0 {
		t.Fatalf(
			"Rabbit unacked=%d want=0",
			got,
		)
	}
}
