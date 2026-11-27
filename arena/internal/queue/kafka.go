package queue

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/twmb/franz-go/pkg/kadm"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/retrybudget"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	kafkaEventIDHeader         = "event_id"
	kafkaSourceTopicHeader     = "source_topic"
	kafkaSourcePartitionHeader = "source_partition"
	kafkaSourceOffsetHeader    = "source_offset"
)

type kafkaPublishSession interface {
	PublishSync(
		context.Context,
		*kgo.Record,
	) error
}

type KafkaPublishSession struct {
	client *kgo.Client
}

func NewKafkaPublishSession(
	client *kgo.Client,
) (*KafkaPublishSession, error) {
	if client == nil {
		return nil, fmt.Errorf(
			"Kafka producer client is required",
		)
	}

	return &KafkaPublishSession{
		client: client,
	}, nil
}

func (s *KafkaPublishSession) PublishSync(
	ctx context.Context,
	record *kgo.Record,
) error {
	if s == nil || s.client == nil {
		return fmt.Errorf(
			"Kafka publish session is required",
		)
	}

	if ctx == nil {
		return fmt.Errorf(
			"Kafka publish context is required",
		)
	}

	if record == nil {
		return fmt.Errorf(
			"Kafka record is required",
		)
	}

	if strings.TrimSpace(record.Topic) == "" {
		return fmt.Errorf(
			"Kafka topic is required",
		)
	}

	results := s.client.ProduceSync(
		ctx,
		record,
	)

	if err := results.FirstErr(); err != nil {
		return fmt.Errorf(
			"produce Kafka record: %w",
			err,
		)
	}

	return nil
}

type KafkaPublisher struct {
	session    kafkaPublishSession
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	logger     QueueLogger
}

type KafkaPublishResult struct {
	OK      bool
	EventID string
	Err     error
}

func NewKafkaPublisher(
	session kafkaPublishSession,
) *KafkaPublisher {
	return &KafkaPublisher{
		session:    session,
		tracer:     otel.Tracer(queueTracerName),
		propagator: otel.GetTextMapPropagator(),
	}
}

func NewKafkaPublisherWithTelemetry(
	session kafkaPublishSession,
	tracer trace.Tracer,
	propagator propagation.TextMapPropagator,
) *KafkaPublisher {
	return &KafkaPublisher{
		session:    session,
		tracer:     tracer,
		propagator: propagator,
	}
}

func (p *KafkaPublisher) SetLogger(
	logger QueueLogger,
) {
	p.logger = logger
}

func (p *KafkaPublisher) Publish(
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

func (p *KafkaPublisher) PublishEvent(
	ctx context.Context,
	slot string,
	call config.CallConfig,
	payload []byte,
) KafkaPublishResult {
	topic, err := queueNameFromCall(call)
	if err != nil {
		return KafkaPublishResult{
			Err: err,
		}
	}

	if p == nil || p.session == nil {
		return KafkaPublishResult{
			Err: fmt.Errorf(
				"Kafka publish session is required",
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

		p.logKafkaPublish(
			ctx,
			slot,
			"",
			"error",
		)

		return KafkaPublishResult{
			Err: err,
		}
	}

	carrier := propagation.MapCarrier{}

	p.propagatorOrDefault().Inject(
		ctx,
		carrier,
	)

	headers := make(
		[]kgo.RecordHeader,
		0,
		len(carrier)+1,
	)

	for key, value := range carrier {
		headers = append(
			headers,
			kgo.RecordHeader{
				Key:   key,
				Value: []byte(value),
			},
		)
	}

	headers = append(
		headers,
		kgo.RecordHeader{
			Key:   kafkaEventIDHeader,
			Value: []byte(eventID),
		},
	)

	record := &kgo.Record{
		Topic:   topic,
		Headers: headers,
		Value:   bytes.Clone(payload),
	}

	if err := p.session.PublishSync(
		ctx,
		record,
	); err != nil {
		span.RecordError(err)
		span.SetStatus(
			codes.Error,
			"Kafka publish failed",
		)

		p.logKafkaPublish(
			ctx,
			slot,
			eventID,
			"error",
		)

		return KafkaPublishResult{
			EventID: eventID,
			Err:     err,
		}
	}

	p.logKafkaPublish(
		ctx,
		slot,
		eventID,
		"ok",
	)

	return KafkaPublishResult{
		OK:      true,
		EventID: eventID,
	}
}

func (p *KafkaPublisher) logKafkaPublish(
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

func (p *KafkaPublisher) propagatorOrDefault() propagation.TextMapPropagator {
	if p != nil && p.propagator != nil {
		return p.propagator
	}

	return propagation.TraceContext{}
}

type kafkaConsumeSession interface {
	Poll(
		context.Context,
	) (*kgo.Record, error)

	Commit(
		context.Context,
		*kgo.Record,
	) error

	AllowRebalance()
}

type KafkaConsumeSession struct {
	client    *kgo.Client
	group     string
	lagReader kafkaLagReader
	// membership reports this consumer's current group member ID and
	// generation (the client's own view; "" and -1 when not in the group).
	membership func() (string, int32)
	// pauser is the narrow fetch pause capability over client; it is
	// derived from the same client and never creates another.
	pauser *KafkaFetchPauser
	// brokerLag is the membership-free committed-offset observer for the
	// same group (nil without a group). The runner's queue-depth sampler
	// falls back to it when Backlog cannot answer.
	brokerLag *KafkaGroupLagObserver
}

type kafkaLagReader interface {
	Lag(context.Context, ...string) (kadm.DescribedGroupLags, error)
	ListTopics(context.Context, ...string) (kadm.TopicDetails, error)
}

func NewKafkaConsumeSession(
	client *kgo.Client,
	groupName ...string,
) (*KafkaConsumeSession, error) {
	if client == nil {
		return nil, fmt.Errorf(
			"Kafka consumer client is required",
		)
	}
	if len(groupName) > 1 {
		return nil, fmt.Errorf("at most one Kafka consumer group is allowed")
	}
	group := ""
	if len(groupName) == 1 {
		group = strings.TrimSpace(groupName[0])
		if group == "" {
			return nil, fmt.Errorf("Kafka consumer group is required")
		}
	}

	admin := kadm.NewClient(client)
	session := &KafkaConsumeSession{
		client:     client,
		group:      group,
		lagReader:  admin,
		membership: client.GroupMetadata,
		pauser:     newKafkaFetchPauser(client, time.Now),
	}
	if group != "" {
		brokerLag, err := NewKafkaGroupLagObserver(admin, group)
		if err != nil {
			return nil, err
		}
		session.brokerLag = brokerLag
	}

	return session, nil
}

func (s *KafkaConsumeSession) Poll(
	ctx context.Context,
) (*kgo.Record, error) {
	if s == nil || s.client == nil {
		return nil, fmt.Errorf(
			"Kafka consume session is required",
		)
	}

	if ctx == nil {
		return nil, fmt.Errorf(
			"Kafka consume context is required",
		)
	}

	s.pauser.NotePollEntered()
	defer s.pauser.NotePollReturned()

	fetches := s.client.PollRecords(
		ctx,
		1,
	)

	if err := fetches.Err(); err != nil {
		return nil, err
	}

	iter := fetches.RecordIter()

	if iter.Done() {
		return nil, nil
	}

	return iter.Next(), nil
}

func (s *KafkaConsumeSession) Commit(
	ctx context.Context,
	record *kgo.Record,
) error {
	if s == nil || s.client == nil {
		return fmt.Errorf(
			"Kafka consume session is required",
		)
	}

	if record == nil {
		return fmt.Errorf(
			"Kafka commit record is required",
		)
	}

	if err := s.client.CommitRecords(
		ctx,
		record,
	); err != nil {
		return fmt.Errorf(
			"commit Kafka record: %w",
			err,
		)
	}

	return nil
}

func (s *KafkaConsumeSession) AllowRebalance() {
	if s == nil || s.client == nil {
		return
	}

	s.client.AllowRebalance()
}

func kafkaTopicLagFromTotals(
	totals kadm.GroupTopicsLag,
	topic string,
) (int64, error) {
	topic = strings.TrimSpace(
		topic,
	)
	if topic == "" {
		return 0, fmt.Errorf(
			"Kafka backlog topic is required",
		)
	}

	value, ok :=
		totals[topic]
	if !ok {
		return 0, fmt.Errorf(
			"Kafka topic lag is unavailable",
		)
	}

	if value.Lag < 0 {
		return 0, fmt.Errorf(
			"Kafka topic lag is unknown",
		)
	}

	return value.Lag, nil
}

// Backlog is the sum of consumer lag across every topic partition. A partial
// assignment or one unknown offset makes the whole sample unknown. This
// consumer resets to the earliest retained offset; a missing or out-of-range
// commit therefore starts at the partition's current log start.
func kafkaCompleteTopicLag(
	described kadm.DescribedGroupLag,
	topic string,
	partitions kadm.PartitionDetails,
) (int64, error) {
	if described.State != "Stable" {
		return 0, fmt.Errorf("Kafka group state %q is not stable", described.State)
	}
	if len(partitions) == 0 {
		return 0, fmt.Errorf("Kafka topic partitions are unavailable")
	}
	observed := described.Lag[topic]
	if len(observed) != len(partitions) {
		return 0, fmt.Errorf("Kafka topic assignment is incomplete")
	}
	var total int64
	for partition, detail := range partitions {
		if detail.Err != nil {
			return 0, fmt.Errorf("Kafka partition %d metadata: %w", partition, detail.Err)
		}
		lag, ok := observed[partition]
		if !ok || lag.Member == nil {
			return 0, fmt.Errorf("Kafka partition %d is unassigned", partition)
		}
		if lag.Err != nil || lag.Start.Err != nil || lag.End.Err != nil || lag.Lag < 0 {
			return 0, fmt.Errorf("Kafka partition %d lag is unavailable", partition)
		}
		start, end := lag.Start.Offset, lag.End.Offset
		if start < 0 || end < start {
			return 0, fmt.Errorf("Kafka partition %d offsets are inconsistent", partition)
		}
		from := lag.Commit.At
		if from < start || from > end {
			from = start
		}
		remaining := end - from
		if total > int64(^uint64(0)>>1)-remaining {
			return 0, fmt.Errorf("Kafka topic lag overflows int64")
		}
		total += remaining
	}
	return total, nil
}

func (s *KafkaConsumeSession) Backlog(
	ctx context.Context,
	topic string,
) (int64, error) {
	if s == nil || s.client == nil {
		return 0, fmt.Errorf(
			"Kafka consume session is required",
		)
	}

	if ctx == nil {
		return 0, fmt.Errorf(
			"Kafka backlog context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return 0, err
	}

	topic = strings.TrimSpace(
		topic,
	)
	if topic == "" {
		return 0, fmt.Errorf(
			"Kafka backlog topic is required",
		)
	}

	group := s.group
	if group == "" {
		return 0, fmt.Errorf(
			"Kafka consumer group is required for backlog",
		)
	}

	admin := s.lagReader
	if admin == nil {
		return 0, fmt.Errorf("Kafka lag provider is unavailable")
	}

	// A backlog is this consumer's only while this consumer's current
	// group generation owns the topic. Before it has joined (a restarted
	// process), while another member still holds the assignment (a previous
	// incarnation not yet expired), or when the generation moves during the
	// read, the broker's numbers describe someone else's state: unknown
	// here. The runner's sampler then falls back to the membership-free
	// committed-offset read of the same group (KafkaGroupLagObserver).
	if s.membership == nil {
		return 0, fmt.Errorf("Kafka consumer membership is unavailable")
	}
	member, generation := s.membership()
	if member == "" || generation < 0 {
		return 0, fmt.Errorf("Kafka consumer has not joined its group")
	}

	lags, err :=
		admin.Lag(
			ctx,
			group,
		)
	if err != nil {
		return 0, fmt.Errorf(
			"observe Kafka consumer group lag: %w",
			err,
		)
	}

	described, ok :=
		lags[group]
	if !ok {
		return 0, fmt.Errorf(
			"Kafka consumer group lag is unavailable",
		)
	}

	if err :=
		described.Error(); err != nil {
		return 0, fmt.Errorf(
			"Kafka consumer group lag is unavailable: %w",
			err,
		)
	}

	topics, err := admin.ListTopics(ctx, topic)
	if err != nil {
		return 0, fmt.Errorf("describe Kafka topic partitions: %w", err)
	}
	detail, ok := topics[topic]
	if !ok || detail.Err != nil {
		return 0, fmt.Errorf("Kafka topic metadata is unavailable")
	}
	total, err := kafkaCompleteTopicLag(described, topic, detail.Partitions)
	if err != nil {
		return 0, err
	}
	if err := kafkaTopicOwnedBy(described, topic, member); err != nil {
		return 0, err
	}
	if after, afterGeneration := s.membership(); after != member || afterGeneration != generation {
		return 0, fmt.Errorf("Kafka consumer group generation changed during the backlog read")
	}

	return total, nil
}

// kafkaTopicOwnedBy requires every assigned partition of topic to belong to
// member, the reading consumer's own current member ID.
func kafkaTopicOwnedBy(described kadm.DescribedGroupLag, topic, member string) error {
	for partition, lag := range described.Lag[topic] {
		if lag.Member == nil || lag.Member.MemberID != member {
			return fmt.Errorf("Kafka partition %d is not assigned to this consumer", partition)
		}
	}

	return nil
}

type KafkaConsumerRunner struct {
	session      kafkaConsumeSession
	dlqPublisher kafkaPublishSession
	serviceName  string

	tracer     trace.Tracer
	propagator propagation.TextMapPropagator

	metrics MetricsRecorder
	logger  QueueLogger
	slots   config.SlotAssignments
}

func NewKafkaConsumerRunner(
	session kafkaConsumeSession,
	dlqPublisher kafkaPublishSession,
	serviceName string,
) *KafkaConsumerRunner {
	return &KafkaConsumerRunner{
		session:      session,
		dlqPublisher: dlqPublisher,
		serviceName:  serviceName,
		tracer:       otel.Tracer(queueTracerName),
		propagator:   otel.GetTextMapPropagator(),
	}
}

func NewKafkaConsumerRunnerWithTelemetry(
	session kafkaConsumeSession,
	dlqPublisher kafkaPublishSession,
	serviceName string,
	tracer trace.Tracer,
	propagator propagation.TextMapPropagator,
) *KafkaConsumerRunner {
	return &KafkaConsumerRunner{
		session:      session,
		dlqPublisher: dlqPublisher,
		serviceName:  serviceName,
		tracer:       tracer,
		propagator:   propagator,
	}
}

func (r *KafkaConsumerRunner) SetMetrics(
	metrics MetricsRecorder,
	slots config.SlotAssignments,
) {
	r.metrics = metrics
	r.slots = slots
}

func (r *KafkaConsumerRunner) SetLogger(
	logger QueueLogger,
	slots config.SlotAssignments,
) {
	r.logger = logger
	r.slots = slots
}

func (r *KafkaConsumerRunner) Run(
	ctx context.Context,
	cfg config.ConsumerConfig,
	handler Handler,
) error {
	if r == nil || r.session == nil {
		return fmt.Errorf(
			"Kafka consume session is required",
		)
	}

	if ctx == nil {
		return fmt.Errorf(
			"Kafka consumer context is required",
		)
	}

	if strings.TrimSpace(r.serviceName) == "" {
		return fmt.Errorf(
			"service name is required",
		)
	}

	if cfg.Concurrency != 1 {
		return fmt.Errorf(
			"Kafka consumer concurrency must be exactly 1 during Day4B qualification",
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
			"Kafka DLQ publisher is required when DLQ is enabled",
		)
	}

	// The sampler prefers the session's own ownership-checked backlog and
	// falls back to the broker's committed offsets for the same group
	// (KCR-1), so depth stays known while this consumer rebalances or has
	// not yet joined after a restart.
	defer startCanonicalQueueDepthSampler(
		ctx,
		r.metrics,
		r.slots,
		cfg.Queue,
		kafkaQueueDepthSource(r.session),
	)()
	// C13 F07 evidence: the broker-side offsets behind the depth.
	defer startKafkaOffsetSampler(ctx, r.metrics, r.slots, cfg.Queue, r.session)()

	for {
		record, err := r.session.Poll(ctx)

		if err != nil {
			r.session.AllowRebalance()

			if ctx.Err() != nil ||
				errors.Is(err, context.Canceled) ||
				errors.Is(err, context.DeadlineExceeded) {
				return nil
			}

			return fmt.Errorf(
				"poll Kafka record: %w",
				err,
			)
		}

		if record == nil {
			r.session.AllowRebalance()

			if ctx.Err() != nil {
				return nil
			}

			continue
		}

		err = r.processRecord(
			ctx,
			cfg,
			record,
			handler,
		)

		r.session.AllowRebalance()

		// Queue depth is published only by the sampler above: a write per
		// record would stop with the records (an idle or paused consumer)
		// and leave its last value advertised as current.
		if err != nil {
			if ctx.Err() != nil &&
				(errors.Is(err, context.Canceled) ||
					errors.Is(err, context.DeadlineExceeded)) {
				return nil
			}

			return err
		}
	}
}

func (r *KafkaConsumerRunner) settlePoisonRecord(
	ctx context.Context,
	cfg config.ConsumerConfig,
	record *kgo.Record,
	reason string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if cfg.OnError.DLQ {
		dlqRecord := &kgo.Record{
			Topic: cfg.Queue + ".dlq",
			Key:   bytes.Clone(record.Key),
			Headers: kafkaPoisonDLQHeaders(
				record,
				reason,
			),
			Value: bytes.Clone(
				record.Value,
			),
		}

		if err := r.dlqPublisher.PublishSync(
			ctx,
			dlqRecord,
		); err != nil {
			recordQueueDLQPublish(
				r.metrics,
				r.slots,
				cfg.Queue,
				queueDLQPublishFailure,
			)
			return fmt.Errorf(
				"publish Kafka poison DLQ record: %w",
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

	// Poison input is terminal application input.
	//
	// Commit only after the optional DLQ write succeeds.
	if err := r.session.Commit(
		ctx,
		record,
	); err != nil {
		return err
	}

	return nil
}

func (r *KafkaConsumerRunner) processRecord(
	ctx context.Context,
	cfg config.ConsumerConfig,
	record *kgo.Record,
	handler Handler,
) error {
	if record == nil {
		return fmt.Errorf(
			"Kafka record is required",
		)
	}

	if record.Topic != cfg.Queue {
		return fmt.Errorf(
			"Kafka record topic=%q want=%q",
			record.Topic,
			cfg.Queue,
		)
	}

	eventID, err := kafkaRequiredHeader(
		record.Headers,
		kafkaEventIDHeader,
	)
	if err != nil {
		recordQueuePoison(
			r.metrics,
			r.slots,
			cfg.Queue,
			queuePoisonInvalidEventID,
		)

		return r.settlePoisonRecord(
			ctx,
			cfg,
			record,
			queuePoisonInvalidEventID,
		)
	}

	started := time.Now()

	if r.metrics != nil {
		if slot, ok := r.slots.QueueSlot(cfg.Queue); ok {
			defer func() {
				r.metrics.ObserveQueueConsume(
					slot,
					time.Since(started),
				)
			}()
		}
	}

	carrier := kafkaCarrierFromHeaders(
		record.Headers,
	)

	parentCtx := r.propagatorOrDefault().Extract(
		ctx,
		carrier,
	)

	message := Message{
		ID: fmt.Sprintf(
			"%d:%d",
			record.Partition,
			record.Offset,
		),
		EventID: eventID,
		Payload: bytes.Clone(
			record.Value,
		),
		Queue: cfg.Queue,
	}

	logCtx := parentCtx
	logOutcome := "error"

	if r.logger != nil {
		if slot, ok := r.slots.QueueSlot(cfg.Queue); ok {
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

		consumerCtx, span := tracer.Start(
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

		handlerErr := callQueueHandler(
			consumerCtx,
			message,
			handler,
		)

		if handlerErr == nil {
			span.End()

			if err := r.session.Commit(
				ctx,
				record,
			); err != nil {
				return err
			}

			logOutcome = "ok"

			return nil
		}

		span.RecordError(handlerErr)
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
				handlerErr,
			)
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if cfg.OnError.DLQ {
		dlqRecord := &kgo.Record{
			Topic: cfg.Queue + ".dlq",
			Key:   bytes.Clone(record.Key),
			Headers: kafkaDLQHeaders(
				record,
				eventID,
			),
			Value: bytes.Clone(
				record.Value,
			),
		}

		if err := r.dlqPublisher.PublishSync(
			ctx,
			dlqRecord,
		); err != nil {
			recordQueueDLQPublish(
				r.metrics,
				r.slots,
				cfg.Queue,
				queueDLQPublishFailure,
			)
			return fmt.Errorf(
				"publish Kafka DLQ record: %w",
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

	// Retry budget is exhausted.
	//
	// Commit only after the optional DLQ publish succeeds.
	// With DLQ disabled, this is an explicit bounded drop.
	if err := r.session.Commit(
		ctx,
		record,
	); err != nil {
		return err
	}

	return nil
}

func (r *KafkaConsumerRunner) propagatorOrDefault() propagation.TextMapPropagator {
	if r != nil && r.propagator != nil {
		return r.propagator
	}

	return propagation.TraceContext{}
}

func kafkaCarrierFromHeaders(
	headers []kgo.RecordHeader,
) propagation.MapCarrier {
	carrier := propagation.MapCarrier{}

	for _, header := range headers {
		switch header.Key {
		case kafkaEventIDHeader,
			kafkaSourceTopicHeader,
			kafkaSourcePartitionHeader,
			kafkaSourceOffsetHeader:
			continue
		}

		carrier[header.Key] =
			string(header.Value)
	}

	return carrier
}

func kafkaRequiredHeader(
	headers []kgo.RecordHeader,
	name string,
) (string, error) {
	found := false
	value := ""

	for _, header := range headers {
		if header.Key != name {
			continue
		}

		if found {
			return "", fmt.Errorf(
				"Kafka record contains duplicate %s header",
				name,
			)
		}

		found = true
		value = strings.TrimSpace(
			string(header.Value),
		)
	}

	if !found || value == "" {
		return "", fmt.Errorf(
			"Kafka record requires non-empty %s header",
			name,
		)
	}

	return value, nil
}

func kafkaPoisonDLQHeaders(
	record *kgo.Record,
	reason string,
) []kgo.RecordHeader {
	headers := make(
		[]kgo.RecordHeader,
		0,
		len(record.Headers)+4,
	)

	for _, header := range record.Headers {
		switch header.Key {
		case kafkaSourceTopicHeader,
			kafkaSourcePartitionHeader,
			kafkaSourceOffsetHeader,
			queuePoisonReasonField:
			continue
		}

		// event_id is intentionally preserved exactly as received,
		// including duplicates or empty values. This is evidence
		// about the poison input, not a canonical replacement ID.
		headers = append(
			headers,
			kgo.RecordHeader{
				Key: header.Key,
				Value: bytes.Clone(
					header.Value,
				),
			},
		)
	}

	headers = append(
		headers,
		kgo.RecordHeader{
			Key:   kafkaSourceTopicHeader,
			Value: []byte(record.Topic),
		},
		kgo.RecordHeader{
			Key: kafkaSourcePartitionHeader,
			Value: []byte(
				strconv.FormatInt(
					int64(record.Partition),
					10,
				),
			),
		},
		kgo.RecordHeader{
			Key: kafkaSourceOffsetHeader,
			Value: []byte(
				strconv.FormatInt(
					record.Offset,
					10,
				),
			),
		},
		kgo.RecordHeader{
			Key:   queuePoisonReasonField,
			Value: []byte(reason),
		},
	)

	return headers
}

func kafkaDLQHeaders(
	record *kgo.Record,
	eventID string,
) []kgo.RecordHeader {
	headers := make(
		[]kgo.RecordHeader,
		0,
		len(record.Headers)+4,
	)

	for _, header := range record.Headers {
		switch header.Key {
		case kafkaEventIDHeader,
			kafkaSourceTopicHeader,
			kafkaSourcePartitionHeader,
			kafkaSourceOffsetHeader:
			continue
		}

		headers = append(
			headers,
			kgo.RecordHeader{
				Key: header.Key,
				Value: bytes.Clone(
					header.Value,
				),
			},
		)
	}

	headers = append(
		headers,
		kgo.RecordHeader{
			Key:   kafkaEventIDHeader,
			Value: []byte(eventID),
		},
		kgo.RecordHeader{
			Key: kafkaSourceTopicHeader,
			Value: []byte(
				record.Topic,
			),
		},
		kgo.RecordHeader{
			Key: kafkaSourcePartitionHeader,
			Value: []byte(
				strconv.FormatInt(
					int64(record.Partition),
					10,
				),
			),
		},
		kgo.RecordHeader{
			Key: kafkaSourceOffsetHeader,
			Value: []byte(
				strconv.FormatInt(
					record.Offset,
					10,
				),
			),
		},
	)

	return headers
}
