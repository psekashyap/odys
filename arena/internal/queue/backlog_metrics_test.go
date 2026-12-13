package queue

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/telemetry"
)

type backlogMetricStore struct {
	backlog      int64
	backlogErr   error
	backlogCalls int
	ackCalls     int
	lenCalls     int
}

func (s *backlogMetricStore) Add(
	context.Context,
	string,
	map[string]any,
) (string, error) {
	return "1-0", nil
}

func (s *backlogMetricStore) ReadGroup(
	context.Context,
	string,
	string,
	string,
	int64,
	time.Duration,
) ([]RawMessage, error) {
	return nil, nil
}

func (s *backlogMetricStore) Ack(
	context.Context,
	string,
	string,
	...string,
) (int64, error) {
	s.ackCalls++
	return 1, nil
}

func (s *backlogMetricStore) CreateGroup(
	context.Context,
	string,
	string,
	string,
) error {
	return nil
}

func (s *backlogMetricStore) Len(
	context.Context,
	string,
) (int64, error) {
	s.lenCalls++

	// Deliberately unrelated retained-history value. It must never become
	// queue_depth after the semantic correction.
	return 999, nil
}

func (s *backlogMetricStore) GroupBacklog(
	context.Context,
	string,
	string,
) (int64, error) {
	s.backlogCalls++

	if s.backlogErr != nil {
		return 0, s.backlogErr
	}

	return s.backlog, nil
}

func TestConsumerReportsGroupBacklogByLocalSlotWithoutIdentityLeak(
	t *testing.T,
) {
	const hostileQueue = "private_orders_events"

	store := &backlogMetricStore{
		backlog: 3,
	}

	metrics, err := telemetry.NewMetrics("svc-014")
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		Consumers: []config.ConsumerConfig{
			{
				Queue:       hostileQueue,
				Concurrency: 1,
				OnError: config.OnErrConfig{
					Retry: 0,
					DLQ:   false,
				},
			},
		},
	}

	slots := config.AssignSlots(cfg)

	runner := NewConsumerRunner(
		store,
		"svc-014",
	)
	runner.SetMetrics(
		metrics,
		slots,
	)

	err = runner.processMessage(
		context.Background(),
		cfg.Consumers[0],
		"svc-014",
		RawMessage{
			ID: "1-0",
			Values: map[string]any{
				fieldEventID: "event-123",
				fieldPayload: "payload",
			},
		},
		func(context.Context, Message) error {
			return nil
		},
	)
	if err != nil {
		t.Fatalf(
			"process message: %v",
			err,
		)
	}

	if store.ackCalls != 1 {
		t.Fatalf(
			"Ack calls=%d, want 1",
			store.ackCalls,
		)
	}

	if store.backlogCalls != 1 {
		t.Fatalf(
			"backlog samples=%d, want 1",
			store.backlogCalls,
		)
	}

	if store.lenCalls != 0 {
		t.Fatalf(
			"XLEN samples=%d, want 0",
			store.lenCalls,
		)
	}

	body := scrapeQueueMetrics(
		t,
		metrics,
	)

	expected :=
		`queue_depth{queue_slot="q0",service="svc-014"} 3`

	if !strings.Contains(
		body,
		expected,
	) {
		t.Fatalf(
			"consumer backlog metric missing %q:\n%s",
			expected,
			body,
		)
	}

	if strings.Contains(
		body,
		hostileQueue,
	) {
		t.Fatalf(
			"metrics leaked queue identity %q",
			hostileQueue,
		)
	}
}

func TestQueueBacklogSamplingFailureDoesNotFailSuccessfulConsume(
	t *testing.T,
) {
	store := &backlogMetricStore{
		backlogErr: errors.New(
			"synthetic XINFO GROUPS failure",
		),
	}

	metrics, err := telemetry.NewMetrics("svc-014")
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		Consumers: []config.ConsumerConfig{
			{
				Queue:       "orders_events",
				Concurrency: 1,
			},
		},
	}

	slots := config.AssignSlots(cfg)

	runner := NewConsumerRunner(
		store,
		"svc-014",
	)
	runner.SetMetrics(
		metrics,
		slots,
	)

	err = runner.processMessage(
		context.Background(),
		cfg.Consumers[0],
		"svc-014",
		RawMessage{
			ID: "1-0",
			Values: map[string]any{
				fieldEventID: "event-123",
				fieldPayload: "payload",
			},
		},
		func(context.Context, Message) error {
			return nil
		},
	)
	if err != nil {
		t.Fatalf(
			"successful consume became failure because backlog telemetry failed: %v",
			err,
		)
	}

	if store.ackCalls != 1 {
		t.Fatalf(
			"Ack calls=%d, want 1",
			store.ackCalls,
		)
	}

	if store.backlogCalls != 1 {
		t.Fatalf(
			"backlog samples=%d, want 1",
			store.backlogCalls,
		)
	}
}
