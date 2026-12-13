package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type causalityStore struct {
	mu       sync.Mutex
	messages []arenaqueue.RawMessage
	nextID   int
	acked    chan struct{}
	ackOnce  sync.Once
}

func newCausalityStore() *causalityStore {
	return &causalityStore{
		acked: make(chan struct{}),
	}
}

func (s *causalityStore) Add(
	_ context.Context,
	_ string,
	values map[string]any,
) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.nextID++
	id := fmt.Sprintf("%d-0", s.nextID)

	copyValues := make(map[string]any, len(values))
	for key, value := range values {
		copyValues[key] = value
	}

	s.messages = append(
		s.messages,
		arenaqueue.RawMessage{
			ID:     id,
			Values: copyValues,
		},
	)

	return id, nil
}

func (s *causalityStore) ReadGroup(
	ctx context.Context,
	_ string,
	_ string,
	_ string,
	_ int64,
	_ time.Duration,
) ([]arenaqueue.RawMessage, error) {
	for {
		s.mu.Lock()

		if len(s.messages) > 0 {
			message := s.messages[0]
			s.messages = s.messages[1:]
			s.mu.Unlock()

			return []arenaqueue.RawMessage{
				message,
			}, nil
		}

		s.mu.Unlock()

		select {
		case <-ctx.Done():
			return nil, ctx.Err()

		case <-time.After(time.Millisecond):
		}
	}
}

func (s *causalityStore) Ack(
	_ context.Context,
	_ string,
	_ string,
	ids ...string,
) (int64, error) {
	s.ackOnce.Do(func() {
		close(s.acked)
	})

	return int64(len(ids)), nil
}

func (s *causalityStore) CreateGroup(
	context.Context,
	string,
	string,
	string,
) error {
	return nil
}

func (s *causalityStore) Len(
	context.Context,
	string,
) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return int64(len(s.messages)), nil
}

func oneSpanOfKind(
	t *testing.T,
	spans []sdktrace.ReadOnlySpan,
	kind trace.SpanKind,
) sdktrace.ReadOnlySpan {
	t.Helper()

	var found sdktrace.ReadOnlySpan
	count := 0

	for _, span := range spans {
		if span.SpanKind() != kind {
			continue
		}

		found = span
		count++
	}

	if count != 1 {
		t.Fatalf(
			"span kind %v count=%d, want exactly 1",
			kind,
			count,
		)
	}

	return found
}

func TestPrimarySyncAsyncCausalityContract(
	t *testing.T,
) {
	const (
		targetService = "svc-021"
		queueName     = "orders_events"
	)

	dependency := httptest.NewServer(
		http.HandlerFunc(func(
			w http.ResponseWriter,
			_ *http.Request,
		) {
			w.WriteHeader(http.StatusOK)
		}),
	)
	defer dependency.Close()

	cfg := serverTestConfig()

	cfg.Endpoints[0].Calls = append(
		cfg.Endpoints[0].Calls,
		config.CallConfig{
			Target:       "queue:" + queueName,
			Kind:         "async_publish",
			PayloadBytes: 32,
			Required:     true,
		},
	)

	cfg.Consumers = []config.ConsumerConfig{
		{
			Queue:       queueName,
			Concurrency: 1,
			Work: config.WorkConfig{
				CPUMs: config.Dist{
					Kind:  "fixed",
					Value: 0,
				},
				AllocKB: config.Dist{
					Kind:  "fixed",
					Value: 0,
				},
			},
			OnError: config.OnErrConfig{
				Retry: 0,
				DLQ:   false,
			},
		},
	}

	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
	)
	defer func() {
		_ = tp.Shutdown(context.Background())
	}()

	store := newCausalityStore()

	publisher := arenaqueue.NewPublisherWithTelemetry(
		store,
		tp.Tracer("arena/queue"),
		propagation.TraceContext{},
	)

	downstreamClient := downstream.New(
		config.NewSampler(480),
		downstream.StaticResolver{
			targetService: dependency.URL,
		},
	)

	srv, err := New(
		cfg,
		config.NewSampler(481),
		Dependencies{
			Work:       noWork,
			Downstream: downstreamClient,
			Queue:      publisher,
			Tracer:     tp.Tracer("arena/server"),
			Propagator: propagation.TraceContext{},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(
		http.MethodGet,
		"/work",
		nil,
	)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf(
			"request status=%d, want 200",
			rec.Code,
		)
	}

	runner := arenaqueue.NewConsumerRunnerWithTelemetry(
		store,
		"svc-worker",
		tp.Tracer("arena/queue"),
		propagation.TraceContext{},
	)

	runCtx, cancelRun := context.WithCancel(
		context.Background(),
	)
	defer cancelRun()

	handlerComplete := make(chan struct{}, 1)

	runErr := make(chan error, 1)

	go func() {
		runErr <- runner.Run(
			runCtx,
			cfg.Consumers[0],
			func(
				ctx context.Context,
				message arenaqueue.Message,
			) error {
				if message.EventID == "" {
					return fmt.Errorf(
						"consumer event_id is empty",
					)
				}

				result := downstreamClient.Call(
					ctx,
					"c0",
					config.CallConfig{
						Target:    targetService,
						Path:      "/dependency",
						Kind:      "sync",
						TimeoutMs: 100,
						Required:  true,
					},
					nil,
				)

				if result.Outcome != downstream.OutcomeOK {
					return fmt.Errorf(
						"post-consume downstream outcome=%s reason=%s",
						result.Outcome,
						result.Reason,
					)
				}

				handlerComplete <- struct{}{}
				return nil
			},
		)
	}()

	select {
	case <-handlerComplete:
	case <-time.After(2 * time.Second):
		t.Fatal("consumer handler did not complete")
	}

	select {
	case <-store.acked:
	case <-time.After(2 * time.Second):
		t.Fatal("consumer message was not ACKed")
	}

	cancelRun()

	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf(
				"consumer runner returned error: %v",
				err,
			)
		}

	case <-time.After(2 * time.Second):
		t.Fatal("consumer runner did not stop")
	}

	spans := recorder.Ended()

	if len(spans) != 5 {
		t.Fatalf(
			"ended spans=%d, want exactly 5",
			len(spans),
		)
	}

	serverSpan := oneSpanOfKind(
		t,
		spans,
		trace.SpanKindServer,
	)

	producerSpan := oneSpanOfKind(
		t,
		spans,
		trace.SpanKindProducer,
	)

	consumerSpan := oneSpanOfKind(
		t,
		spans,
		trace.SpanKindConsumer,
	)

	var syncClient sdktrace.ReadOnlySpan
	var postConsumeClient sdktrace.ReadOnlySpan
	clientCount := 0

	for _, span := range spans {
		if span.SpanKind() != trace.SpanKindClient {
			continue
		}

		clientCount++

		switch span.Parent().SpanID() {
		case serverSpan.SpanContext().SpanID():
			syncClient = span

		case consumerSpan.SpanContext().SpanID():
			postConsumeClient = span
		}
	}

	if clientCount != 2 {
		t.Fatalf(
			"CLIENT spans=%d, want exactly 2",
			clientCount,
		)
	}

	if syncClient == nil {
		t.Fatal("sync CLIENT child of SERVER not found")
	}

	if postConsumeClient == nil {
		t.Fatal(
			"post-consume CLIENT child of CONSUMER not found",
		)
	}

	traceID := serverSpan.SpanContext().TraceID()

	for _, span := range []sdktrace.ReadOnlySpan{
		serverSpan,
		syncClient,
		producerSpan,
		consumerSpan,
		postConsumeClient,
	} {
		if span.SpanContext().TraceID() != traceID {
			t.Fatalf(
				"span %q trace=%s, want %s",
				span.Name(),
				span.SpanContext().TraceID(),
				traceID,
			)
		}
	}

	if serverSpan.Parent().IsValid() {
		t.Fatalf(
			"SERVER unexpectedly has parent=%s",
			serverSpan.Parent().SpanID(),
		)
	}

	if syncClient.Parent().SpanID() !=
		serverSpan.SpanContext().SpanID() {
		t.Fatalf(
			"sync CLIENT parent=%s, SERVER=%s",
			syncClient.Parent().SpanID(),
			serverSpan.SpanContext().SpanID(),
		)
	}

	if producerSpan.Parent().SpanID() !=
		serverSpan.SpanContext().SpanID() {
		t.Fatalf(
			"PRODUCER parent=%s, SERVER=%s",
			producerSpan.Parent().SpanID(),
			serverSpan.SpanContext().SpanID(),
		)
	}

	if consumerSpan.Parent().SpanID() !=
		producerSpan.SpanContext().SpanID() {
		t.Fatalf(
			"CONSUMER parent=%s, PRODUCER=%s",
			consumerSpan.Parent().SpanID(),
			producerSpan.SpanContext().SpanID(),
		)
	}

	if !consumerSpan.Parent().IsRemote() {
		t.Fatal(
			"CONSUMER parent is not the remote PRODUCER context",
		)
	}

	if postConsumeClient.Parent().SpanID() !=
		consumerSpan.SpanContext().SpanID() {
		t.Fatalf(
			"post-consume CLIENT parent=%s, CONSUMER=%s",
			postConsumeClient.Parent().SpanID(),
			consumerSpan.SpanContext().SpanID(),
		)
	}

	queueSlot, ok := spanStringAttribute(
		producerSpan,
		"arena.queue.slot",
	)
	if !ok {
		t.Fatal(
			"PRODUCER span missing arena.queue.slot",
		)
	}

	if queueSlot != "q0" {
		t.Fatalf(
			"PRODUCER arena.queue.slot=%q, want q0",
			queueSlot,
		)
	}

	if queueIdentity, ok := spanStringAttribute(
		producerSpan,
		"messaging.destination.name",
	); ok {
		t.Fatalf(
			"PRODUCER leaked private queue identity=%q",
			queueIdentity,
		)
	}

}
