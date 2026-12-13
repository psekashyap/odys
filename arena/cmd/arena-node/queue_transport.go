package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
	amqp "github.com/rabbitmq/amqp091-go"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	queueTransportEnv          = "ARENA_ASYNC_TRANSPORT"
	queueTransportRedisStreams = "redis_streams"
	queueTransportRabbitMQ     = "rabbitmq"
	queueRabbitMQURLEnv        = "ARENA_RABBITMQ_URL"
)

type queueConsumerRunner interface {
	Run(
		context.Context,
		config.ConsumerConfig,
		arenaqueue.Handler,
	) error
}

func resolveQueueTransport(
	getenv func(string) string,
) (string, error) {
	if getenv == nil {
		return "", fmt.Errorf(
			"queue environment resolver is required",
		)
	}

	value := strings.ToLower(
		strings.TrimSpace(
			getenv(queueTransportEnv),
		),
	)

	// Preserve the complete original (Redis Streams) runtime contract.
	// Worlds without the transport variable remain Redis Streams.
	if value == "" {
		return queueTransportRedisStreams, nil
	}

	switch value {
	case queueTransportRedisStreams:
		return queueTransportRedisStreams, nil

	case queueTransportRabbitMQ:
		return queueTransportRabbitMQ, nil

	case queueTransportKafka:
		return queueTransportKafka, nil

	default:
		return "", fmt.Errorf(
			"%s=%q is unsupported",
			queueTransportEnv,
			value,
		)
	}
}

const rabbitCloseTimeout = 2 * time.Second

type rabbitQueueResources struct {
	connection     *amqp.Connection
	publishChannel *amqp.Channel
	publishSession *arenaqueue.AMQPPublishSession
}

func (r *rabbitQueueResources) Close() error {
	if r == nil || r.connection == nil {
		return nil
	}

	if r.connection.IsClosed() {
		return nil
	}

	if err := r.connection.CloseDeadline(
		time.Now().Add(
			rabbitCloseTimeout,
		),
	); err != nil {
		return fmt.Errorf(
			"close RabbitMQ connection within %s: %w",
			rabbitCloseTimeout,
			err,
		)
	}

	return nil
}

type rabbitOpenResult struct {
	resources *rabbitQueueResources
	err       error
}

func openRabbitQueueBlocking(
	url string,
	dialTimeout time.Duration,
) (*rabbitQueueResources, error) {
	conn, err := amqp.DialConfig(
		url,
		amqp.Config{
			Dial: amqp.DefaultDial(
				dialTimeout,
			),
		},
	)
	if err != nil {
		return nil, fmt.Errorf(
			"dial RabbitMQ: %w",
			err,
		)
	}

	publishChannel, err := conn.Channel()
	if err != nil {
		_ = conn.Close()

		return nil, fmt.Errorf(
			"open RabbitMQ publish channel: %w",
			err,
		)
	}

	publishSession, err :=
		arenaqueue.NewAMQPPublishSession(
			publishChannel,
		)
	if err != nil {
		_ = publishChannel.Close()
		_ = conn.Close()

		return nil, err
	}

	return &rabbitQueueResources{
		connection:     conn,
		publishChannel: publishChannel,
		publishSession: publishSession,
	}, nil
}

func openRabbitQueue(
	ctx context.Context,
	getenv func(string) string,
) (*rabbitQueueResources, error) {
	if ctx == nil {
		return nil, fmt.Errorf(
			"RabbitMQ context is required",
		)
	}
	if getenv == nil {
		return nil, fmt.Errorf(
			"RabbitMQ environment resolver is required",
		)
	}

	url := strings.TrimSpace(
		getenv(queueRabbitMQURLEnv),
	)
	if url == "" {
		return nil, fmt.Errorf(
			"%s is required when RabbitMQ is configured",
			queueRabbitMQURLEnv,
		)
	}

	dialTimeout := time.Second
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, ctx.Err()
		}
		dialTimeout = remaining
	}

	result := make(
		chan rabbitOpenResult,
	)

	// amqp091-go does not expose context.Context on DialConfig itself.
	// Keep the arena startup attempt bounded even if an AMQP handshake stalls.
	go func() {
		resources, err :=
			openRabbitQueueBlocking(
				url,
				dialTimeout,
			)

		select {
		case result <- rabbitOpenResult{
			resources: resources,
			err:       err,
		}:

		case <-ctx.Done():
			if resources != nil {
				_ = resources.Close()
			}
		}
	}()

	select {
	case <-ctx.Done():
		return nil, fmt.Errorf(
			"open RabbitMQ: %w",
			ctx.Err(),
		)

	case opened := <-result:
		if err := ctx.Err(); err != nil {
			if opened.resources != nil {
				_ = opened.resources.Close()
			}
			return nil, err
		}

		return opened.resources, opened.err
	}
}

type rabbitQueueOpener func(
	context.Context,
	func(string) string,
) (*rabbitQueueResources, error)

func openRabbitQueueWithRetryPolicy(
	ctx context.Context,
	getenv func(string) string,
	policy startupRetryPolicy,
	opener rabbitQueueOpener,
) (*rabbitQueueResources, error) {
	if opener == nil {
		return nil, fmt.Errorf(
			"RabbitMQ opener is required",
		)
	}

	var resources *rabbitQueueResources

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
			"RabbitMQ startup completed without resources",
		)
	}

	return resources, nil
}

func openRabbitQueueWithStartupRetry(
	ctx context.Context,
	getenv func(string) string,
) (*rabbitQueueResources, error) {
	return openRabbitQueueWithRetryPolicy(
		ctx,
		getenv,
		productionStartupRetryPolicy(),
		openRabbitQueue,
	)
}

// rabbitConsumerConnection is the part of *amqp.Connection the runtime
// consumer uses.
type rabbitConsumerConnection interface {
	Channel() (*amqp.Channel, error)
	IsClosed() bool
}

// errRabbitConsumerConnectionLost marks a consumer that stopped because its
// AMQP connection is gone (for example after a broker replacement). There is
// no in-process consumer reconnect: the consumer returns this error, run
// returns "consumer runtime failed", the process exits non-zero, and the
// container restart reopens the connection through the startup retry path.
// Unacknowledged deliveries are requeued by the broker when the connection
// closes, so the restarted consumer receives them again (at least once).
var errRabbitConsumerConnectionLost = errors.New(
	"RabbitMQ consumer connection lost; no in-process consumer reconnect, the process exits for restart",
)

// classifyRabbitConsumerExit makes the restart contract explicit: a consumer
// error while the context is still live and the connection is closed is a
// connection loss. Cancellation and nil stay as they are.
func classifyRabbitConsumerExit(
	ctx context.Context,
	connection rabbitConsumerConnection,
	err error,
) error {
	if err == nil || ctx.Err() != nil {
		return err
	}
	if connection == nil || !connection.IsClosed() {
		return err
	}

	return fmt.Errorf(
		"%w: %w",
		errRabbitConsumerConnectionLost,
		err,
	)
}

// rabbitRuntimeConsumer intentionally opens a dedicated AMQP channel for
// each ConsumerConfig.
//
// QoS and consumer tags are channel scoped. Sharing one channel across
// independent configured consumers would make their concurrency limits
// interfere with each other.
type rabbitRuntimeConsumer struct {
	connection rabbitConsumerConnection
	// dlqPublisher is the application publisher's recovering session in
	// production, so the DLQ path follows publisher reconnects.
	dlqPublisher rabbitDLQPublisher

	serviceName string
	tracer      trace.Tracer
	propagator  propagation.TextMapPropagator

	metrics arenaqueue.MetricsRecorder
	logger  arenaqueue.QueueLogger
	slots   config.SlotAssignments
}

func newRabbitRuntimeConsumer(
	connection *amqp.Connection,
	dlqPublisher rabbitDLQPublisher,
	serviceName string,
	tracer trace.Tracer,
	propagator propagation.TextMapPropagator,
	metrics arenaqueue.MetricsRecorder,
	logger arenaqueue.QueueLogger,
	slots config.SlotAssignments,
) *rabbitRuntimeConsumer {
	var conn rabbitConsumerConnection
	if connection != nil {
		conn = connection
	}

	return &rabbitRuntimeConsumer{
		connection:   conn,
		dlqPublisher: dlqPublisher,
		serviceName:  serviceName,
		tracer:       tracer,
		propagator:   propagator,
		metrics:      metrics,
		logger:       logger,
		slots:        slots,
	}
}

func (r *rabbitRuntimeConsumer) Run(
	ctx context.Context,
	cfg config.ConsumerConfig,
	handler arenaqueue.Handler,
) error {
	if r == nil || r.connection == nil {
		return fmt.Errorf(
			"RabbitMQ runtime connection is required",
		)
	}

	if ctx == nil {
		return fmt.Errorf(
			"RabbitMQ consumer context is required",
		)
	}

	channel, err := r.connection.Channel()
	if err != nil {
		return classifyRabbitConsumerExit(
			ctx,
			r.connection,
			fmt.Errorf(
				"open RabbitMQ consumer channel: %w",
				err,
			),
		)
	}
	session, err :=
		arenaqueue.NewAMQPConsumeSession(
			channel,
		)
	if err != nil {
		return err
	}

	runner :=
		arenaqueue.NewRabbitConsumerRunnerWithTelemetry(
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

	return classifyRabbitConsumerExit(
		ctx,
		r.connection,
		runner.Run(
			ctx,
			cfg,
			handler,
		),
	)
}
