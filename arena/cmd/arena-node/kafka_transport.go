package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/kafkapause"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	queueTransportKafka  = "kafka"
	queueKafkaBrokersEnv = "ARENA_KAFKA_BROKERS"
)

type kafkaQueueResources struct {
	client            *kgo.Client
	dlqClient         *kgo.Client
	publishSession    *arenaqueue.KafkaPublishSession
	dlqPublishSession *arenaqueue.KafkaPublishSession
	brokers           []string
}

func (r *kafkaQueueResources) Close() error {
	if r == nil {
		return nil
	}

	if r.dlqClient != nil {
		r.dlqClient.Close()
	}

	if r.client != nil {
		r.client.Close()
	}

	return nil
}

func resolveKafkaBrokers(
	getenv func(string) string,
) ([]string, error) {
	if getenv == nil {
		return nil, fmt.Errorf(
			"Kafka environment resolver is required",
		)
	}

	raw := strings.TrimSpace(
		getenv(queueKafkaBrokersEnv),
	)

	if raw == "" {
		return nil, fmt.Errorf(
			"%s is required when Kafka is configured",
			queueKafkaBrokersEnv,
		)
	}

	parts := strings.Split(
		raw,
		",",
	)

	brokers := make(
		[]string,
		0,
		len(parts),
	)

	for _, part := range parts {
		broker := strings.TrimSpace(part)

		if broker == "" {
			return nil, fmt.Errorf(
				"%s must contain only non-empty broker addresses",
				queueKafkaBrokersEnv,
			)
		}

		brokers = append(
			brokers,
			broker,
		)
	}

	return brokers, nil
}

func openKafkaQueue(
	ctx context.Context,
	getenv func(string) string,
) (*kafkaQueueResources, error) {
	if ctx == nil {
		return nil, fmt.Errorf(
			"Kafka context is required",
		)
	}

	brokers, err := resolveKafkaBrokers(
		getenv,
	)
	if err != nil {
		return nil, err
	}

	client, err := kgo.NewClient(
		kgo.SeedBrokers(
			brokers...,
		),
	)
	if err != nil {
		return nil, fmt.Errorf(
			"create Kafka producer client: %w",
			err,
		)
	}

	if err := client.Ping(ctx); err != nil {
		client.Close()

		return nil, fmt.Errorf(
			"Kafka broker ping failed: %w",
			err,
		)
	}

	publishSession, err :=
		arenaqueue.NewKafkaPublishSession(
			client,
		)
	if err != nil {
		client.Close()

		return nil, err
	}

	dlqClient, dlqPublishSession, err :=
		openKafkaDLQPublisher(
			ctx,
			brokers,
		)
	if err != nil {
		client.Close()

		return nil, err
	}

	return &kafkaQueueResources{
		client:            client,
		dlqClient:         dlqClient,
		publishSession:    publishSession,
		dlqPublishSession: dlqPublishSession,
		brokers: append(
			[]string(nil),
			brokers...,
		),
	}, nil
}

type kafkaQueueOpener func(
	context.Context,
	func(string) string,
) (*kafkaQueueResources, error)

func openKafkaQueueWithRetryPolicy(
	ctx context.Context,
	getenv func(string) string,
	policy startupRetryPolicy,
	opener kafkaQueueOpener,
) (*kafkaQueueResources, error) {
	if opener == nil {
		return nil, fmt.Errorf(
			"Kafka opener is required",
		)
	}

	var resources *kafkaQueueResources

	err := retryStartupDependency(
		ctx,
		policy,
		func(attemptCtx context.Context) error {
			opened, openErr := opener(
				attemptCtx,
				getenv,
			)
			if openErr != nil {
				if opened != nil {
					_ = opened.Close()
				}

				return openErr
			}

			resources = opened

			return nil
		},
	)
	if err != nil {
		return nil, err
	}

	if resources == nil {
		return nil, fmt.Errorf(
			"Kafka startup completed without resources",
		)
	}

	return resources, nil
}

func openKafkaQueueWithStartupRetry(
	ctx context.Context,
	getenv func(string) string,
) (*kafkaQueueResources, error) {
	return openKafkaQueueWithRetryPolicy(
		ctx,
		getenv,
		productionStartupRetryPolicy(),
		openKafkaQueue,
	)
}

func openKafkaDLQPublisher(
	ctx context.Context,
	brokers []string,
) (
	*kgo.Client,
	*arenaqueue.KafkaPublishSession,
	error,
) {
	if ctx == nil {
		return nil,
			nil,
			fmt.Errorf(
				"Kafka DLQ context is required",
			)
	}

	if len(brokers) == 0 {
		return nil,
			nil,
			fmt.Errorf(
				"Kafka DLQ brokers are required",
			)
	}

	// This client is dedicated exclusively to the consumer
	// failure path. The ordinary application publisher keeps
	// Kafka topic auto-creation disabled.
	//
	// Healthy worlds therefore retain the K6 contract: no
	// DLQ topic exists until a failed message actually needs
	// preservation.
	client, err := kgo.NewClient(
		kgo.SeedBrokers(
			brokers...,
		),
		kgo.AllowAutoTopicCreation(),
	)
	if err != nil {
		return nil,
			nil,
			fmt.Errorf(
				"create Kafka DLQ publisher client: %w",
				err,
			)
	}

	if err := client.Ping(ctx); err != nil {
		client.Close()

		return nil,
			nil,
			fmt.Errorf(
				"Kafka DLQ publisher broker ping failed: %w",
				err,
			)
	}

	session, err :=
		arenaqueue.NewKafkaPublishSession(
			client,
		)
	if err != nil {
		client.Close()

		return nil,
			nil,
			err
	}

	return client,
		session,
		nil
}

type kafkaRuntimeConsumer struct {
	brokers      []string
	dlqPublisher *arenaqueue.KafkaPublishSession
	serviceName  string
	tracer       trace.Tracer
	propagator   propagation.TextMapPropagator
	metrics      arenaqueue.MetricsRecorder
	logger       arenaqueue.QueueLogger
	slots        config.SlotAssignments

	// pauses, when set, makes this consumer's fetch pause capability
	// reachable through the private loopback control transport. It is set only
	// when runtime control is explicitly enabled.
	pauses *kafkapause.Hub
}

// SetPauseHub attaches the in-process KAFKA_FETCH_PAUSE hub. The hub only
// routes to the pause capability of the session created below; it never
// creates a client.
func (r *kafkaRuntimeConsumer) SetPauseHub(h *kafkapause.Hub) {
	if r != nil {
		r.pauses = h
	}
}

func newKafkaRuntimeConsumer(
	brokers []string,
	dlqPublisher *arenaqueue.KafkaPublishSession,
	serviceName string,
	tracer trace.Tracer,
	propagator propagation.TextMapPropagator,
	metrics arenaqueue.MetricsRecorder,
	logger arenaqueue.QueueLogger,
	slots config.SlotAssignments,
) *kafkaRuntimeConsumer {
	return &kafkaRuntimeConsumer{
		brokers:      append([]string(nil), brokers...),
		dlqPublisher: dlqPublisher,
		serviceName:  serviceName,
		tracer:       tracer,
		propagator:   propagator,
		metrics:      metrics,
		logger:       logger,
		slots:        slots,
	}
}

func (r *kafkaRuntimeConsumer) Run(
	ctx context.Context,
	cfg config.ConsumerConfig,
	handler arenaqueue.Handler,
) error {
	if r == nil {
		return fmt.Errorf(
			"Kafka runtime consumer is required",
		)
	}

	if len(r.brokers) == 0 {
		return fmt.Errorf(
			"Kafka runtime brokers are required",
		)
	}

	if strings.TrimSpace(r.serviceName) == "" {
		return fmt.Errorf(
			"Kafka runtime service name is required",
		)
	}

	// K1 deliberately processes one record at a time so manual commits
	// cannot advance beyond an earlier unfinished record in a partition.
	if cfg.Concurrency != 1 {
		return fmt.Errorf(
			"Kafka consumer concurrency must be exactly 1 during Day4B qualification",
		)
	}

	if strings.TrimSpace(cfg.Queue) == "" {
		return fmt.Errorf(
			"Kafka consumer topic is required",
		)
	}

	client, err := kgo.NewClient(
		kgo.SeedBrokers(
			r.brokers...,
		),
		kgo.ConsumeTopics(
			cfg.Queue,
		),
		// franz-go does not request broker-side topic creation by
		// default. This client is already restricted to cfg.Queue,
		// so only the configured consumer topic may be established.
		// The shared publisher client intentionally keeps auto-create
		// disabled.
		kgo.AllowAutoTopicCreation(),
		kgo.ConsumerGroup(
			r.serviceName,
		),
		// Backlog uses the retained log start when a partition has no
		// committed offset or an out-of-range commit.
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
	)
	if err != nil {
		return fmt.Errorf(
			"create Kafka group consumer client: %w",
			err,
		)
	}
	defer client.Close()

	session, err :=
		arenaqueue.NewKafkaConsumeSession(
			client,
			r.serviceName,
		)
	if err != nil {
		return err
	}

	// UNVERIFIED(F-KAFKA-CONSUMER-SLOWDOWN): provider plumbing implemented but never
	// executed against a real broker. Registry-disabled until post-DAY4_FINAL qualification.
	if r.pauses != nil {
		r.pauses.Register(cfg.Queue, session.FetchPauser())
		defer r.pauses.Unregister(cfg.Queue, session.FetchPauser())
	}

	runner :=
		arenaqueue.NewKafkaConsumerRunnerWithTelemetry(
			session,
			r.dlqPublisher,
			r.serviceName,
			r.tracer,
			r.propagator,
		)

	runner.SetMetrics(
		r.metrics,
		r.slots,
	)

	runner.SetLogger(
		r.logger,
		r.slots,
	)

	return runner.Run(
		ctx,
		cfg,
		handler,
	)
}
