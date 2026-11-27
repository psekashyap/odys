package queue

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/telemetry"
)

type queueMetricStore struct {
	depth    int64
	lenErr   error
	addCalls int
	ackCalls int
}

func (s *queueMetricStore) Add(
	_ context.Context,
	_ string,
	_ map[string]any,
) (string, error) {
	s.addCalls++
	return "1-0", nil
}

func (s *queueMetricStore) ReadGroup(
	context.Context,
	string,
	string,
	string,
	int64,
	time.Duration,
) ([]RawMessage, error) {
	return nil, nil
}

func (s *queueMetricStore) Ack(
	_ context.Context,
	_ string,
	_ string,
	_ ...string,
) (int64, error) {
	s.ackCalls++
	return 1, nil
}

func (s *queueMetricStore) CreateGroup(
	context.Context,
	string,
	string,
	string,
) error {
	return nil
}

func (s *queueMetricStore) Len(
	context.Context,
	string,
) (int64, error) {
	if s.lenErr != nil {
		return 0, s.lenErr
	}
	return s.depth, nil
}

func scrapeQueueMetrics(
	t *testing.T,
	metrics *telemetry.Metrics,
) string {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()

	metrics.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf(
			"metrics status=%d body=%q",
			rec.Code,
			rec.Body.String(),
		)
	}

	return rec.Body.String()
}

func TestPublisherDoesNotReportRetainedStreamLengthAsQueueDepth(
	t *testing.T,
) {
	const hostileQueue = "orders_super_secret_events"

	store := &queueMetricStore{
		depth: 7,
	}

	metrics, err := telemetry.NewMetrics("svc-014")
	if err != nil {
		t.Fatal(err)
	}

	publisher := NewPublisher(store)
	publisher.SetMetrics(metrics)

	result := publisher.PublishEvent(
		context.Background(),
		"q0",
		config.CallConfig{
			Target: "queue:" + hostileQueue,
			Kind:   "async_publish",
		},
		[]byte("payload"),
	)
	if !result.OK {
		t.Fatalf(
			"publish failed: %v",
			result.Err,
		)
	}

	if store.addCalls != 1 {
		t.Fatalf(
			"Add calls=%d, want 1",
			store.addCalls,
		)
	}

	body := scrapeQueueMetrics(t, metrics)

	if strings.Contains(
		body,
		`queue_depth{queue_slot="q0",service="svc-014"}`,
	) {
		t.Fatalf(
			"producer-only publish incorrectly exported retained stream length as queue backlog:\n%s",
			body,
		)
	}

	if strings.Contains(body, hostileQueue) {
		t.Fatalf(
			"metrics leaked queue identity %q",
			hostileQueue,
		)
	}
}

func TestConsumerMovesDurationByExplicitLocalSlotWithoutIdentityLeak(
	t *testing.T,
) {
	const hostileQueue = "consumer_private_stream"

	store := &queueMetricStore{}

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

	slot, ok := slots.QueueSlot(hostileQueue)
	if !ok {
		t.Fatal("queue slot not assigned")
	}
	if slot != "q0" {
		t.Fatalf(
			"queue slot=%q, want q0",
			slot,
		)
	}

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
				fieldPayload: "hello",
			},
		},
		func(context.Context, Message) error {
			time.Sleep(2 * time.Millisecond)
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

	body := scrapeQueueMetrics(t, metrics)

	expected := `queue_consume_duration_seconds_count{queue_slot="q0",service="svc-014"} 1`
	if !strings.Contains(body, expected) {
		t.Fatalf(
			"queue consume duration metric missing %q:\n%s",
			expected,
			body,
		)
	}

	if strings.Contains(body, hostileQueue) {
		t.Fatalf(
			"metrics leaked consumer queue identity %q",
			hostileQueue,
		)
	}
}

func TestQueueDepthMetricFailureDoesNotFailSuccessfulPublish(
	t *testing.T,
) {
	store := &queueMetricStore{
		lenErr: errors.New("synthetic XLEN failure"),
	}

	metrics, err := telemetry.NewMetrics("svc-014")
	if err != nil {
		t.Fatal(err)
	}

	publisher := NewPublisher(store)
	publisher.SetMetrics(metrics)

	result := publisher.PublishEvent(
		context.Background(),
		"q0",
		config.CallConfig{
			Target: "queue:orders_events",
			Kind:   "async_publish",
		},
		[]byte("payload"),
	)

	if !result.OK {
		t.Fatalf(
			"successful XADD became failure because metric sampling failed: %v",
			result.Err,
		)
	}

	if store.addCalls != 1 {
		t.Fatalf(
			"Add calls=%d, want 1",
			store.addCalls,
		)
	}
}
