package queue

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/retrybudget"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	amqp "github.com/rabbitmq/amqp091-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"
)

const (
	rabbitEventIDHeader         = "event_id"
	rabbitSourceMessageIDHeader = "source_message_id"
)

var (
	errRabbitPublishSettlementIndeterminate = errors.New(
		"RabbitMQ publish settlement is indeterminate",
	)
	errRabbitMandatoryPublishReturned = errors.New(
		"RabbitMQ mandatory publish was returned by broker",
	)
	errRabbitReturnCorrelation = errors.New(
		"RabbitMQ returned publish could not be correlated",
	)
)

type rabbitPublishSession interface {
	PublishConfirmed(
		context.Context,
		string,
		string,
		amqp.Table,
		[]byte,
	) error
}

type rabbitPoisonPublishSession interface {
	PublishPoisonConfirmed(
		context.Context,
		string,
		amqp.Table,
		[]byte,
	) error
}

type rabbitDLQPublishSession interface {
	rabbitPublishSession
	rabbitPoisonPublishSession
}

var _ rabbitDLQPublishSession = (*AMQPPublishSession)(nil)

type AMQPPublishSession struct {
	channel     *amqp.Channel
	returns     <-chan amqp.Return
	mu          sync.Mutex
	declared    map[string]struct{}
	terminalErr error
}

func NewAMQPPublishSession(
	channel *amqp.Channel,
) (*AMQPPublishSession, error) {
	if channel == nil {
		return nil, fmt.Errorf(
			"RabbitMQ publish channel is required",
		)
	}

	if err := channel.Confirm(false); err != nil {
		return nil, fmt.Errorf(
			"enable RabbitMQ publisher confirms: %w",
			err,
		)
	}

	returns := channel.NotifyReturn(
		make(chan amqp.Return, 1),
	)

	if returns == nil {
		return nil, fmt.Errorf(
			"register RabbitMQ mandatory-return listener",
		)
	}

	return &AMQPPublishSession{
		channel:  channel,
		returns:  returns,
		declared: make(map[string]struct{}),
	}, nil
}

func (s *AMQPPublishSession) NeedsReconnect() bool {
	if s == nil || s.channel == nil {
		return true
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.terminalErr != nil ||
		s.channel.IsClosed()
}

func (s *AMQPPublishSession) ensureReturnStateClean() error {
	if s == nil || s.returns == nil {
		return errRabbitPublishSettlementIndeterminate
	}

	select {
	case _, ok := <-s.returns:
		if !ok {
			return errRabbitPublishSettlementIndeterminate
		}

		// A return before a new publish means the prior publish
		// did not reach a determinate settlement while this
		// session was still reusable. Correlation is no longer
		// trustworthy, so fail closed.
		return errRabbitReturnCorrelation

	default:
		return nil
	}
}

func (s *AMQPPublishSession) returnedConfirmedPublish(
	queueName string,
	eventID string,
) (bool, error) {
	if s == nil || s.returns == nil {
		return false,
			errRabbitPublishSettlementIndeterminate
	}

	select {
	case returned, ok := <-s.returns:
		if !ok {
			return false,
				errRabbitPublishSettlementIndeterminate
		}

		if returned.MessageId != eventID ||
			returned.RoutingKey != queueName ||
			rabbitHeaderString(
				returned.Headers,
				rabbitEventIDHeader,
			) != eventID {
			return false,
				errRabbitReturnCorrelation
		}

		return true, nil

	default:
		return false, nil
	}
}

func (s *AMQPPublishSession) settleConfirmedPublish(
	acked bool,
	queueName string,
	eventID string,
) error {
	returned, err :=
		s.returnedConfirmedPublish(
			queueName,
			eventID,
		)
	if err != nil {
		s.terminalErr =
			errRabbitPublishSettlementIndeterminate
		return err
	}

	if returned {
		// The queue may have disappeared after the cached
		// declaration. Force a fresh declaration on retry.
		delete(
			s.declared,
			queueName,
		)

		return errRabbitMandatoryPublishReturned
	}

	if !acked {
		return fmt.Errorf(
			"RabbitMQ broker negatively acknowledged publish",
		)
	}

	return nil
}

func (s *AMQPPublishSession) settleConfirmedPoisonPublish(
	acked bool,
	queueName string,
) error {
	if s == nil || s.returns == nil {
		return errRabbitPublishSettlementIndeterminate
	}

	select {
	case returned, ok := <-s.returns:
		if !ok {
			s.terminalErr =
				errRabbitPublishSettlementIndeterminate

			return errRabbitPublishSettlementIndeterminate
		}

		// PublishSession.mu guarantees exactly one publish is in
		// flight. A poison publish intentionally has no canonical
		// event_id, so routing key is the correlation key here.
		if returned.RoutingKey != queueName {
			s.terminalErr =
				errRabbitPublishSettlementIndeterminate

			return errRabbitReturnCorrelation
		}

		delete(
			s.declared,
			queueName,
		)

		return errRabbitMandatoryPublishReturned

	default:
	}

	if !acked {
		return fmt.Errorf(
			"RabbitMQ broker negatively acknowledged publish",
		)
	}

	return nil
}

func (s *AMQPPublishSession) PublishPoisonConfirmed(
	ctx context.Context,
	queueName string,
	headers amqp.Table,
	payload []byte,
) error {
	if s == nil || s.channel == nil {
		return fmt.Errorf(
			"RabbitMQ publish session is required",
		)
	}

	if ctx == nil {
		return fmt.Errorf(
			"RabbitMQ publish context is required",
		)
	}

	if strings.TrimSpace(queueName) == "" {
		return fmt.Errorf(
			"RabbitMQ queue name is required",
		)
	}

	if strings.TrimSpace(
		rabbitHeaderString(
			headers,
			queuePoisonReasonField,
		),
	) == "" {
		return fmt.Errorf(
			"RabbitMQ poison reason is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"RabbitMQ publish context ended before publish: %w",
			err,
		)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.terminalErr != nil {
		return errRabbitPublishSettlementIndeterminate
	}

	if err := s.ensureReturnStateClean(); err != nil {
		s.terminalErr =
			errRabbitPublishSettlementIndeterminate

		return err
	}

	if _, ok := s.declared[queueName]; !ok {
		if _, err := s.channel.QueueDeclare(
			queueName,
			true,
			false,
			false,
			false,
			nil,
		); err != nil {
			return fmt.Errorf(
				"declare RabbitMQ queue: %w",
				err,
			)
		}

		s.declared[queueName] = struct{}{}
	}

	// Preserve malformed source headers exactly. In particular,
	// do not inject or synthesize event_id / MessageId.
	publishingHeaders := cloneAMQPTable(
		headers,
	)

	confirmation, err :=
		s.channel.PublishWithDeferredConfirmWithContext(
			ctx,
			"",
			queueName,
			true,
			false,
			amqp.Publishing{
				Headers:      publishingHeaders,
				ContentType:  amqp.MimeApplicationOctetStream,
				DeliveryMode: amqp.Persistent,
				Body: bytes.Clone(
					payload,
				),
			},
		)

	if err != nil {
		s.terminalErr =
			errRabbitPublishSettlementIndeterminate

		return fmt.Errorf(
			"publish RabbitMQ poison message: %w",
			err,
		)
	}

	if confirmation == nil {
		s.terminalErr =
			errRabbitPublishSettlementIndeterminate

		return fmt.Errorf(
			"RabbitMQ publisher confirm was not created",
		)
	}

	acked, err := confirmation.WaitContext(
		ctx,
	)
	if err != nil {
		s.terminalErr =
			errRabbitPublishSettlementIndeterminate

		return fmt.Errorf(
			"wait for RabbitMQ publisher confirm: %w",
			err,
		)
	}

	return s.settleConfirmedPoisonPublish(
		acked,
		queueName,
	)
}

func (s *AMQPPublishSession) PublishConfirmed(
	ctx context.Context,
	queueName string,
	eventID string,
	headers amqp.Table,
	payload []byte,
) error {
	if s == nil || s.channel == nil {
		return fmt.Errorf(
			"RabbitMQ publish session is required",
		)
	}
	if ctx == nil {
		return fmt.Errorf(
			"RabbitMQ publish context is required",
		)
	}
	if strings.TrimSpace(queueName) == "" {
		return fmt.Errorf(
			"RabbitMQ queue name is required",
		)
	}
	if strings.TrimSpace(eventID) == "" {
		return fmt.Errorf(
			"RabbitMQ event id is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"RabbitMQ publish context ended before publish: %w",
			err,
		)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.terminalErr != nil {
		return errRabbitPublishSettlementIndeterminate
	}

	if err := s.ensureReturnStateClean(); err != nil {
		s.terminalErr =
			errRabbitPublishSettlementIndeterminate
		return err
	}

	if _, ok := s.declared[queueName]; !ok {
		if _, err := s.channel.QueueDeclare(
			queueName,
			true,
			false,
			false,
			false,
			nil,
		); err != nil {
			return fmt.Errorf(
				"declare RabbitMQ queue: %w",
				err,
			)
		}
		s.declared[queueName] = struct{}{}
	}

	publishingHeaders := cloneAMQPTable(headers)
	publishingHeaders[rabbitEventIDHeader] = eventID

	confirmation, err :=
		s.channel.PublishWithDeferredConfirmWithContext(
			ctx,
			"",
			queueName,
			true,
			false,
			amqp.Publishing{
				Headers:      publishingHeaders,
				ContentType:  amqp.MimeApplicationOctetStream,
				DeliveryMode: amqp.Persistent,
				MessageId:    eventID,
				Body:         bytes.Clone(payload),
			},
		)
	if err != nil {
		s.terminalErr =
			errRabbitPublishSettlementIndeterminate

		return fmt.Errorf(
			"publish RabbitMQ message: %w",
			err,
		)
	}

	if confirmation == nil {
		s.terminalErr =
			errRabbitPublishSettlementIndeterminate

		return fmt.Errorf(
			"RabbitMQ publisher confirm was not created",
		)
	}

	acked, err := confirmation.WaitContext(ctx)
	if err != nil {
		s.terminalErr =
			errRabbitPublishSettlementIndeterminate

		return fmt.Errorf(
			"wait for RabbitMQ publisher confirm: %w",
			err,
		)
	}

	if err := s.settleConfirmedPublish(
		acked,
		queueName,
		eventID,
	); err != nil {
		return err
	}

	return nil
}

type RabbitPublisher struct {
	session    rabbitPublishSession
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	logger     QueueLogger
}

type RabbitPublishResult struct {
	OK      bool
	EventID string
	Err     error
}

func NewRabbitPublisher(
	session rabbitPublishSession,
) *RabbitPublisher {
	return &RabbitPublisher{
		session:    session,
		tracer:     otel.Tracer(queueTracerName),
		propagator: otel.GetTextMapPropagator(),
	}
}

func NewRabbitPublisherWithTelemetry(
	session rabbitPublishSession,
	tracer trace.Tracer,
	propagator propagation.TextMapPropagator,
) *RabbitPublisher {
	return &RabbitPublisher{
		session:    session,
		tracer:     tracer,
		propagator: propagator,
	}
}

func (p *RabbitPublisher) SetLogger(
	logger QueueLogger,
) {
	p.logger = logger
}

func (p *RabbitPublisher) Publish(
	ctx context.Context,
	slot string,
	call config.CallConfig,
	payload []byte,
) bool {
	return p.PublishEvent(
		ctx,
		slot,
		call,
		payload,
	).OK
}

func (p *RabbitPublisher) PublishEvent(
	ctx context.Context,
	slot string,
	call config.CallConfig,
	payload []byte,
) RabbitPublishResult {
	queueName, err := queueNameFromCall(call)
	if err != nil {
		return RabbitPublishResult{Err: err}
	}
	if p == nil || p.session == nil {
		return RabbitPublishResult{
			Err: fmt.Errorf(
				"RabbitMQ publish session is required",
			),
		}
	}

	tracer := p.tracer
	if tracer == nil {
		tracer = otel.Tracer(
			queueTracerName,
		)
	}

	ctx, span := tracer.Start(
		ctx,
		queuePublishSpanName,
		trace.WithSpanKind(
			trace.SpanKindProducer,
		),
		trace.WithAttributes(
			attribute.String(
				"arena.queue.slot",
				slot,
			),
		),
	)
	defer span.End()

	eventID, err := newEventID()
	if err != nil {
		span.RecordError(err)
		span.SetStatus(
			codes.Error,
			"event id generation failed",
		)
		p.logRabbitPublish(
			ctx,
			slot,
			"",
			"error",
		)
		return RabbitPublishResult{
			Err: err,
		}
	}

	carrier := propagation.MapCarrier{}
	p.propagatorOrDefault().Inject(
		ctx,
		carrier,
	)

	headers := make(
		amqp.Table,
		len(carrier)+1,
	)
	for key, value := range carrier {
		headers[key] = value
	}
	headers[rabbitEventIDHeader] =
		eventID

	if err := p.session.PublishConfirmed(
		ctx,
		queueName,
		eventID,
		headers,
		payload,
	); err != nil {
		span.RecordError(err)
		span.SetStatus(
			codes.Error,
			"RabbitMQ publish failed",
		)
		p.logRabbitPublish(
			ctx,
			slot,
			eventID,
			"error",
		)
		return RabbitPublishResult{
			EventID: eventID,
			Err:     err,
		}
	}

	p.logRabbitPublish(
		ctx,
		slot,
		eventID,
		"ok",
	)

	return RabbitPublishResult{
		OK:      true,
		EventID: eventID,
	}
}

func (p *RabbitPublisher) logRabbitPublish(
	ctx context.Context,
	slot string,
	eventID string,
	outcome string,
) {
	if p == nil || p.logger == nil {
		return
	}

	p.logger.QueuePublish(
		ctx,
		telemetry.Correlation{
			EventID: eventID,
		},
		slot,
		outcome,
	)
}

func (p *RabbitPublisher) propagatorOrDefault() propagation.TextMapPropagator {
	if p != nil && p.propagator != nil {
		return p.propagator
	}
	return propagation.TraceContext{}
}

type RabbitDelivery struct {
	deliveryTag uint64
	EventID     string
	MessageID   string
	Headers     amqp.Table
	Payload     []byte
	Redelivered bool
}

type rabbitConsumeSession interface {
	Prepare(
		string,
		int,
	) error
	Consume(
		context.Context,
		string,
		string,
	) (<-chan RabbitDelivery, error)
	Ack(RabbitDelivery) error
}

type AMQPConsumeSession struct {
	channel *amqp.Channel

	unackedMu sync.Mutex
	unacked   int64
}

func NewAMQPConsumeSession(
	channel *amqp.Channel,
) (*AMQPConsumeSession, error) {
	if channel == nil {
		return nil, fmt.Errorf(
			"RabbitMQ consume channel is required",
		)
	}
	return &AMQPConsumeSession{
		channel: channel,
	}, nil
}

func (s *AMQPConsumeSession) Prepare(
	queueName string,
	prefetch int,
) error {
	if s == nil || s.channel == nil {
		return fmt.Errorf(
			"RabbitMQ consume session is required",
		)
	}
	if strings.TrimSpace(queueName) == "" {
		return fmt.Errorf(
			"RabbitMQ queue name is required",
		)
	}
	if prefetch <= 0 {
		return fmt.Errorf(
			"RabbitMQ prefetch must be > 0",
		)
	}

	if _, err := s.channel.QueueDeclare(
		queueName,
		true,
		false,
		false,
		false,
		nil,
	); err != nil {
		return fmt.Errorf(
			"declare RabbitMQ consume queue: %w",
			err,
		)
	}

	if err := s.channel.Qos(
		prefetch,
		0,
		false,
	); err != nil {
		return fmt.Errorf(
			"configure RabbitMQ consumer QoS: %w",
			err,
		)
	}

	return nil
}

func (s *AMQPConsumeSession) Consume(
	ctx context.Context,
	queueName string,
	consumerName string,
) (<-chan RabbitDelivery, error) {
	if s == nil || s.channel == nil {
		return nil, fmt.Errorf(
			"RabbitMQ consume session is required",
		)
	}
	if ctx == nil {
		return nil, fmt.Errorf(
			"RabbitMQ consume context is required",
		)
	}
	if strings.TrimSpace(queueName) == "" {
		return nil, fmt.Errorf(
			"RabbitMQ queue name is required",
		)
	}
	if strings.TrimSpace(consumerName) == "" {
		return nil, fmt.Errorf(
			"RabbitMQ consumer name is required",
		)
	}

	deliveries, err :=
		s.channel.ConsumeWithContext(
			ctx,
			queueName,
			consumerName,
			false,
			false,
			false,
			false,
			nil,
		)
	if err != nil {
		return nil, fmt.Errorf(
			"start RabbitMQ consumer: %w",
			err,
		)
	}

	result := make(
		chan RabbitDelivery,
	)

	go func() {
		defer close(result)

		for {
			select {
			case <-ctx.Done():
				return

			case delivery, ok :=
				<-deliveries:
				if !ok {
					return
				}

				s.markRabbitDelivered()

				eventID :=
					strings.TrimSpace(
						rabbitHeaderString(
							delivery.Headers,
							rabbitEventIDHeader,
						),
					)

				item := RabbitDelivery{
					deliveryTag: delivery.DeliveryTag,
					EventID:     eventID,
					MessageID:   delivery.MessageId,
					Headers: cloneAMQPTable(
						delivery.Headers,
					),
					Payload: bytes.Clone(
						delivery.Body,
					),
					Redelivered: delivery.Redelivered,
				}

				select {
				case <-ctx.Done():
					return
				case result <- item:
				}
			}
		}
	}()

	return result, nil
}

func (s *AMQPConsumeSession) Ack(
	delivery RabbitDelivery,
) error {
	if s == nil || s.channel == nil {
		return fmt.Errorf(
			"RabbitMQ consume session is required",
		)
	}
	if delivery.deliveryTag == 0 {
		return fmt.Errorf(
			"RabbitMQ delivery tag is required",
		)
	}

	if err := s.channel.Ack(
		delivery.deliveryTag,
		false,
	); err != nil {
		return fmt.Errorf(
			"ack RabbitMQ delivery: %w",
			err,
		)
	}

	s.markRabbitAcknowledged()

	return nil
}

func (s *AMQPConsumeSession) markRabbitDelivered() {
	if s == nil {
		return
	}

	s.unackedMu.Lock()
	defer s.unackedMu.Unlock()

	if s.unacked < math.MaxInt64 {
		s.unacked++
	}
}

func (s *AMQPConsumeSession) markRabbitAcknowledged() {
	if s == nil {
		return
	}

	s.unackedMu.Lock()
	defer s.unackedMu.Unlock()

	if s.unacked > 0 {
		s.unacked--
	}
}

func (s *AMQPConsumeSession) rabbitUnacked() int64 {
	if s == nil {
		return 0
	}

	s.unackedMu.Lock()
	defer s.unackedMu.Unlock()

	return s.unacked
}

func rabbitOutstandingWork(
	ready int64,
	unacked int64,
) (int64, error) {
	if ready < 0 ||
		unacked < 0 {
		return 0, fmt.Errorf(
			"RabbitMQ backlog components must be non-negative",
		)
	}

	if ready >
		math.MaxInt64-unacked {
		return 0, fmt.Errorf(
			"RabbitMQ backlog overflow",
		)
	}

	return ready + unacked, nil
}

func (s *AMQPConsumeSession) Backlog(
	ctx context.Context,
	queueName string,
) (int64, error) {
	if s == nil || s.channel == nil {
		return 0, fmt.Errorf(
			"RabbitMQ consume session is required",
		)
	}

	if ctx == nil {
		return 0, fmt.Errorf(
			"RabbitMQ backlog context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return 0, err
	}

	queueName = strings.TrimSpace(
		queueName,
	)
	if queueName == "" {
		return 0, fmt.Errorf(
			"RabbitMQ backlog queue is required",
		)
	}

	observed, err :=
		s.channel.QueueInspect(
			queueName,
		)
	if err != nil {
		return 0, fmt.Errorf(
			"inspect RabbitMQ queue backlog: %w",
			err,
		)
	}

	if err := ctx.Err(); err != nil {
		return 0, err
	}

	// QueueInspect reports ready messages only.
	//
	// Arena currently has exactly one broker consumer
	// subscription per service-owned queue. If that invariant
	// changes, local unacked accounting is no longer complete;
	// skip the sample instead of under-reporting.
	if observed.Consumers != 1 {
		return 0, fmt.Errorf(
			"RabbitMQ canonical backlog requires exactly one service consumer",
		)
	}

	return rabbitOutstandingWork(
		int64(observed.Messages),
		s.rabbitUnacked(),
	)
}

type RabbitConsumerRunner struct {
	session      rabbitConsumeSession
	dlqPublisher rabbitDLQPublishSession
	serviceName  string
	tracer       trace.Tracer
	propagator   propagation.TextMapPropagator
	metrics      MetricsRecorder
	logger       QueueLogger
	slots        config.SlotAssignments
}

func NewRabbitConsumerRunner(
	session rabbitConsumeSession,
	dlqPublisher rabbitDLQPublishSession,
	serviceName string,
) *RabbitConsumerRunner {
	return &RabbitConsumerRunner{
		session:      session,
		dlqPublisher: dlqPublisher,
		serviceName:  serviceName,
		tracer:       otel.Tracer(queueTracerName),
		propagator:   otel.GetTextMapPropagator(),
	}
}

func NewRabbitConsumerRunnerWithTelemetry(
	session rabbitConsumeSession,
	dlqPublisher rabbitDLQPublishSession,
	serviceName string,
	tracer trace.Tracer,
	propagator propagation.TextMapPropagator,
) *RabbitConsumerRunner {
	return &RabbitConsumerRunner{
		session:      session,
		dlqPublisher: dlqPublisher,
		serviceName:  serviceName,
		tracer:       tracer,
		propagator:   propagator,
	}
}

func (r *RabbitConsumerRunner) SetMetrics(
	metrics MetricsRecorder,
	slots config.SlotAssignments,
) {
	r.metrics = metrics
	r.slots = slots
}

func (r *RabbitConsumerRunner) SetLogger(
	logger QueueLogger,
	slots config.SlotAssignments,
) {
	r.logger = logger
	r.slots = slots
}

func (r *RabbitConsumerRunner) Run(
	ctx context.Context,
	cfg config.ConsumerConfig,
	handler Handler,
) error {
	if r == nil || r.session == nil {
		return fmt.Errorf(
			"RabbitMQ consume session is required",
		)
	}
	if ctx == nil {
		return fmt.Errorf(
			"RabbitMQ consumer context is required",
		)
	}
	if strings.TrimSpace(
		r.serviceName,
	) == "" {
		return fmt.Errorf(
			"service name is required",
		)
	}
	if cfg.Concurrency <= 0 {
		return fmt.Errorf(
			"consumer concurrency must be > 0",
		)
	}
	if strings.TrimSpace(cfg.Queue) == "" {
		return fmt.Errorf(
			"consumer queue is required",
		)
	}
	if handler == nil {
		return fmt.Errorf(
			"consumer handler is required",
		)
	}
	if cfg.OnError.DLQ &&
		r.dlqPublisher == nil {
		return fmt.Errorf(
			"RabbitMQ DLQ publisher is required when DLQ is enabled",
		)
	}

	if err := r.session.Prepare(
		cfg.Queue,
		cfg.Concurrency,
	); err != nil {
		return err
	}

	deliveries, err := r.session.Consume(
		ctx,
		cfg.Queue,
		r.serviceName,
	)
	if err != nil {
		return err
	}

	defer startCanonicalQueueDepthSampler(
		ctx,
		r.metrics,
		r.slots,
		cfg.Queue,
		r.session,
	)()

	group, groupCtx :=
		errgroup.WithContext(ctx)

	for worker := 0; worker < cfg.Concurrency; worker++ {
		group.Go(func() error {
			for {
				select {
				case <-groupCtx.Done():
					return nil

				case delivery, ok :=
					<-deliveries:
					if !ok {
						if groupCtx.Err() != nil ||
							ctx.Err() != nil {
							return nil
						}

						return fmt.Errorf(
							"RabbitMQ delivery stream closed unexpectedly",
						)
					}

					if err :=
						r.processDelivery(
							groupCtx,
							cfg,
							delivery,
							handler,
						); err != nil {
						return err
					}
				}
			}
		})
	}

	err = group.Wait()
	if errors.Is(
		err,
		context.Canceled,
	) ||
		errors.Is(
			err,
			context.DeadlineExceeded,
		) {
		return nil
	}

	return err
}

func (r *RabbitConsumerRunner) settlePoisonDelivery(
	ctx context.Context,
	cfg config.ConsumerConfig,
	delivery RabbitDelivery,
	reason string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if cfg.OnError.DLQ {
		headers := cloneAMQPTable(
			delivery.Headers,
		)

		headers[rabbitSourceMessageIDHeader] =
			strconv.FormatUint(
				delivery.deliveryTag,
				10,
			)

		headers[queuePoisonReasonField] =
			reason

		if err := r.dlqPublisher.PublishPoisonConfirmed(
			ctx,
			cfg.Queue+".dlq",
			headers,
			delivery.Payload,
		); err != nil {
			recordQueueDLQPublish(
				r.metrics,
				r.slots,
				cfg.Queue,
				queueDLQPublishFailure,
			)
			return fmt.Errorf(
				"publish RabbitMQ poison DLQ message: %w",
				err,
			)
		}

		recordQueueDLQPublish(
			r.metrics,
			r.slots,
			cfg.Queue,
			queueDLQPublishSuccess,
		)
	}

	if err := r.session.Ack(
		delivery,
	); err != nil {
		return err
	}

	return nil
}

func (r *RabbitConsumerRunner) processDelivery(
	ctx context.Context,
	cfg config.ConsumerConfig,
	delivery RabbitDelivery,
	handler Handler,
) error {
	started := time.Now()

	if r.metrics != nil {
		if slot, ok :=
			r.slots.QueueSlot(
				cfg.Queue,
			); ok {
			recordQueueRedelivered(r.metrics, slot, delivery.Redelivered)
			defer func() {
				r.metrics.
					ObserveQueueConsume(
						slot,
						time.Since(
							started,
						),
					)
			}()
		}
	}

	eventID, identityErr :=
		requiredQueueEventID(
			delivery.EventID,
		)
	if identityErr != nil {
		recordQueuePoison(
			r.metrics,
			r.slots,
			cfg.Queue,
			queuePoisonInvalidEventID,
		)

		return r.settlePoisonDelivery(
			ctx,
			cfg,
			delivery,
			queuePoisonInvalidEventID,
		)
	}

	delivery.EventID = eventID

	messageID := strings.TrimSpace(
		delivery.MessageID,
	)
	if messageID != "" &&
		messageID != eventID {
		recordQueuePoison(
			r.metrics,
			r.slots,
			cfg.Queue,
			queuePoisonEventIDMismatch,
		)

		return r.settlePoisonDelivery(
			ctx,
			cfg,
			delivery,
			queuePoisonEventIDMismatch,
		)
	}

	carrier :=
		rabbitCarrierFromHeaders(
			delivery.Headers,
		)

	parentCtx :=
		r.propagatorOrDefault().
			Extract(
				ctx,
				carrier,
			)

	message := Message{
		ID: strconv.FormatUint(
			delivery.deliveryTag,
			10,
		),
		EventID: delivery.EventID,
		Payload: bytes.Clone(
			delivery.Payload,
		),
		Queue: cfg.Queue,
	}

	logCtx := parentCtx
	logOutcome := "error"

	if r.logger != nil {
		if slot, ok :=
			r.slots.QueueSlot(
				cfg.Queue,
			); ok {
			defer func() {
				r.logger.QueueConsume(
					logCtx,
					telemetry.Correlation{
						EventID: message.EventID,
					},
					slot,
					logOutcome,
				)
			}()
		}
	}

	retries := cfg.OnError.Retry
	if retries < 0 ||
		retries > config.MaxRetryCount {
		retries = 0
	}

	attempts := retries + 1

	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		tracer := r.tracer
		if tracer == nil {
			tracer = otel.Tracer(
				queueTracerName,
			)
		}

		consumerCtx, span :=
			tracer.Start(
				parentCtx,
				queueConsumeSpanName,
				trace.WithSpanKind(
					trace.SpanKindConsumer,
				),
				trace.WithAttributes(
					queueConsumerTraceAttributes(
						r.slots,
						cfg.Queue,
						message.EventID,
						attempt,
					)...,
				),
			)

		if attempt > 1 {
			// DBLV-001: a consumer retry is a retry subtree; the calls
			// its continuation makes are attempted once.
			consumerCtx = retrybudget.WithinRetrySubtree(consumerCtx)
		}

		logCtx = consumerCtx

		err := callQueueHandler(
			consumerCtx,
			message,
			handler,
		)
		if err == nil {
			span.End()

			if err := r.session.Ack(
				delivery,
			); err != nil {
				return err
			}

			logOutcome = "ok"
			return nil
		}

		span.RecordError(err)
		span.SetStatus(
			codes.Error,
			"consumer handler failed",
		)
		span.End()

		if err := ctx.Err(); err != nil {
			return err
		}

		if attempt < attempts {
			recordQueueRetry(
				r.metrics,
				r.slots,
				cfg.Queue,
				err,
			)
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if cfg.OnError.DLQ {
		headers :=
			cloneAMQPTable(
				delivery.Headers,
			)
		headers[rabbitSourceMessageIDHeader] = strconv.FormatUint(
			delivery.deliveryTag,
			10,
		)

		if err :=
			r.dlqPublisher.
				PublishConfirmed(
					ctx,
					cfg.Queue+".dlq",
					message.EventID,
					headers,
					message.Payload,
				); err != nil {
			recordQueueDLQPublish(
				r.metrics,
				r.slots,
				cfg.Queue,
				queueDLQPublishFailure,
			)
			return fmt.Errorf(
				"publish RabbitMQ DLQ message: %w",
				err,
			)
		}

		recordQueueDLQPublish(
			r.metrics,
			r.slots,
			cfg.Queue,
			queueDLQPublishSuccess,
		)
	}

	// The finite application retry budget is exhausted.
	//
	// ACK the original after the optional confirmed DLQ write.
	// Without DLQ this is an explicit bounded drop. We never hot-requeue
	// the same failed message.
	if err := r.session.Ack(
		delivery,
	); err != nil {
		return err
	}

	return nil
}

func (r *RabbitConsumerRunner) propagatorOrDefault() propagation.TextMapPropagator {
	if r != nil && r.propagator != nil {
		return r.propagator
	}
	return propagation.TraceContext{}
}

func rabbitCarrierFromHeaders(
	headers amqp.Table,
) propagation.MapCarrier {
	carrier :=
		propagation.MapCarrier{}

	for key, value := range headers {
		switch key {
		case rabbitEventIDHeader,
			rabbitSourceMessageIDHeader:
			continue
		}

		switch typed :=
			value.(type) {
		case string:
			carrier[key] = typed
		case []byte:
			carrier[key] =
				string(typed)
		}
	}

	return carrier
}

func rabbitHeaderString(
	headers amqp.Table,
	key string,
) string {
	value, ok := headers[key]
	if !ok {
		return ""
	}

	switch typed := value.(type) {
	case string:
		return typed
	case []byte:
		return string(typed)
	default:
		return ""
	}
}

func cloneAMQPTable(
	source amqp.Table,
) amqp.Table {
	if source == nil {
		return amqp.Table{}
	}

	result := make(
		amqp.Table,
		len(source),
	)
	for key, value := range source {
		switch typed :=
			value.(type) {
		case []byte:
			result[key] =
				bytes.Clone(typed)
		default:
			result[key] =
				typed
		}
	}
	return result
}
