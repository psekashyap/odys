package main

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
	arenaserver "github.com/psekashyap/odys/arena/internal/server"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type productionCausalityStore struct {
	mu       sync.Mutex
	messages []arenaqueue.RawMessage
	nextID   int
	acked    chan struct{}
	ackOnce  sync.Once
}

func newProductionCausalityStore() *productionCausalityStore {
	return &productionCausalityStore{
		acked: make(chan struct{}),
	}
}

func (s *productionCausalityStore) Add(
	_ context.Context,
	_ string,
	values map[string]any,
) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.nextID++
	id := fmt.Sprintf("%d-0", s.nextID)

	copied := make(map[string]any, len(values))
	for key, value := range values {
		copied[key] = value
	}

	s.messages = append(
		s.messages,
		arenaqueue.RawMessage{
			ID:     id,
			Values: copied,
		},
	)

	return id, nil
}

func (s *productionCausalityStore) ReadGroup(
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

func (s *productionCausalityStore) Ack(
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

func (s *productionCausalityStore) CreateGroup(
	context.Context,
	string,
	string,
	string,
) error {
	return nil
}

func (s *productionCausalityStore) Len(
	context.Context,
	string,
) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return int64(len(s.messages)), nil
}

type causalityDownstream struct {
	tracer trace.Tracer
}

func (d *causalityDownstream) Execute(
	ctx context.Context,
	calls []downstream.PlannedCall,
) downstream.BatchResult {
	results := make(
		[]downstream.Result,
		0,
		len(calls),
	)

	for _, call := range calls {
		_, span := d.tracer.Start(
			ctx,
			"continuation downstream",
			trace.WithSpanKind(trace.SpanKindClient),
		)

		span.End()

		results = append(
			results,
			downstream.Result{
				Slot:     call.Slot,
				Required: call.Config.Required,
				Outcome:  downstream.OutcomeOK,
				Reason:   downstream.ReasonOK,
				Duration: time.Millisecond,
			},
		)
	}

	return downstream.BatchResult{
		Results: results,
	}
}

func productionContinuationConfig() (
	config.Config,
	config.ConsumerConfig,
) {
	consumer := config.ConsumerConfig{
		Queue:        "queue-001",
		Concurrency:  1,
		ContinuePath: "/work",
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
	}

	cfg := config.Config{
		Service: config.ServiceConfig{
			Name:      "svc-010",
			Role:      "worker",
			Version:   "v1",
			DeploySHA: "test-sha",
		},
		Server: config.ServerConfig{
			Port:          8080,
			MaxConcurrent: 16,
		},
		Endpoints: []config.EndpointConfig{
			{
				Path:   "/work",
				Weight: 100,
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
				Calls: []config.CallConfig{
					{
						Target:    "svc-011",
						Path:      "/work",
						Kind:      "sync",
						TimeoutMs: 100,
						Required:  true,
					},
				},
				Datastore: []config.DatastoreOp{},
			},
		},
		Consumers: []config.ConsumerConfig{
			consumer,
		},
		Datastores: map[string]config.DatastoreConfig{},
		Telemetry: config.TelemetryConfig{
			OTelEndpointEnv: "OTEL_EXPORTER_OTLP_ENDPOINT",
			MetricDialect:   "canonical",
			LogFormat:       "json",
			SampleRatio:     1,
		},
		Behaviour: config.BehaviourConfig{
			QueueDepthMetric: true,
			ShedLoadAbove:    0.85,
			GracefulDegrade:  true,
		},
	}

	return cfg, consumer
}

func oneProductionSpanOfKind(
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
			"span kind %v count=%d want exactly 1",
			kind,
			count,
		)
	}

	return found
}

func TestProductionConsumerContinuationPreservesAsyncCausality(
	t *testing.T,
) {
	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
	)
	defer func() {
		_ = tp.Shutdown(context.Background())
	}()

	tracer := tp.Tracer("arena/production-continuation-test")
	propagator := propagation.TraceContext{}

	store := newProductionCausalityStore()

	publisher := arenaqueue.NewPublisherWithTelemetry(
		store,
		tracer,
		propagator,
	)

	requestCtx, requestSpan := tracer.Start(
		context.Background(),
		"inbound request",
		trace.WithSpanKind(trace.SpanKindServer),
	)

	published := publisher.PublishEvent(
		requestCtx,
		"q0",
		config.CallConfig{
			Target:       "queue:queue-001",
			Kind:         "async_publish",
			PayloadBytes: 32,
			Required:     true,
		},
		[]byte("causality"),
	)

	requestSpan.End()

	if !published.OK {
		t.Fatalf(
			"publish failed: %v",
			published.Err,
		)
	}

	if published.EventID == "" {
		t.Fatal("published event_id is empty")
	}

	cfg, consumerCfg := productionContinuationConfig()

	downstreamExecutor := &causalityDownstream{
		tracer: tracer,
	}

	srv, err := arenaserver.New(
		cfg,
		config.NewSampler(9931),
		arenaserver.Dependencies{
			Downstream: downstreamExecutor,
		},
	)
	if err != nil {
		t.Fatalf(
			"create continuation server: %v",
			err,
		)
	}

	runner := arenaqueue.NewConsumerRunnerWithTelemetry(
		store,
		cfg.Service.Name,
		tracer,
		propagator,
	)

	runCtx, cancelRun := context.WithCancel(
		context.Background(),
	)
	defer cancelRun()

	runDone := make(chan error, 1)

	go func() {
		runDone <- runner.Run(
			runCtx,
			consumerCfg,
			consumerRuntimeHandler(
				config.NewSampler(9932),
				consumerCfg,
				srv,
			),
		)
	}()

	select {
	case <-store.acked:

	case <-time.After(2 * time.Second):
		t.Fatal(
			"consumer continuation did not complete and ACK message",
		)
	}

	cancelRun()

	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf(
				"consumer runner returned error: %v",
				err,
			)
		}

	case <-time.After(2 * time.Second):
		t.Fatal(
			"consumer runner did not stop",
		)
	}

	spans := recorder.Ended()

	serverSpan := oneProductionSpanOfKind(
		t,
		spans,
		trace.SpanKindServer,
	)

	producerSpan := oneProductionSpanOfKind(
		t,
		spans,
		trace.SpanKindProducer,
	)

	consumerSpan := oneProductionSpanOfKind(
		t,
		spans,
		trace.SpanKindConsumer,
	)

	clientSpan := oneProductionSpanOfKind(
		t,
		spans,
		trace.SpanKindClient,
	)

	traceID := serverSpan.SpanContext().TraceID()

	for _, span := range []sdktrace.ReadOnlySpan{
		serverSpan,
		producerSpan,
		consumerSpan,
		clientSpan,
	} {
		if span.SpanContext().TraceID() != traceID {
			t.Fatalf(
				"span %q trace_id=%s want=%s",
				span.Name(),
				span.SpanContext().TraceID(),
				traceID,
			)
		}
	}

	if producerSpan.Parent().SpanID() !=
		serverSpan.SpanContext().SpanID() {
		t.Fatalf(
			"PRODUCER parent=%s want SERVER=%s",
			producerSpan.Parent().SpanID(),
			serverSpan.SpanContext().SpanID(),
		)
	}

	if consumerSpan.Parent().SpanID() !=
		producerSpan.SpanContext().SpanID() {
		t.Fatalf(
			"CONSUMER parent=%s want PRODUCER=%s",
			consumerSpan.Parent().SpanID(),
			producerSpan.SpanContext().SpanID(),
		)
	}

	if !consumerSpan.Parent().IsRemote() {
		t.Fatal(
			"CONSUMER parent is not the propagated remote PRODUCER context",
		)
	}

	if clientSpan.Parent().SpanID() !=
		consumerSpan.SpanContext().SpanID() {
		t.Fatalf(
			"continuation CLIENT parent=%s want CONSUMER=%s",
			clientSpan.Parent().SpanID(),
			consumerSpan.SpanContext().SpanID(),
		)
	}
}
