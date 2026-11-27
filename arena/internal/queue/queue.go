package queue

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/retrybudget"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"
)

const (
	fieldPayload = "payload"
	fieldEventID = "event_id"
)

const (
	queueTracerName      = "arena/queue"
	queuePublishSpanName = "queue publish"
	queueConsumeSpanName = "queue consume"

	redisConsumerGroupStartID = "0"
)

func queueConsumerTraceAttributes(
	slots config.SlotAssignments,
	queueName string,
	eventID string,
	attempt int,
) []attribute.KeyValue {
	attributes := []attribute.KeyValue{
		attribute.String(
			"messaging.message.id",
			eventID,
		),
		attribute.Int(
			"arena.consumer.attempt",
			attempt,
		),
	}

	if slot, ok :=
		slots.QueueSlot(queueName); ok {
		attributes = append(
			attributes,
			attribute.String(
				"arena.queue.slot",
				slot,
			),
		)
	}

	return attributes
}

type MetricsRecorder interface {
	SetQueueDepth(queueSlot string, depth float64)
	ObserveQueueConsume(queueSlot string, duration time.Duration)
}

type queuePoisonMetricRecorder interface {
	IncQueuePoison(
		queueSlot string,
		reason string,
	)
}

type queueRetryMetricRecorder interface {
	IncQueueRetry(
		queueSlot string,
		reason string,
	)
}

// queueRedeliveryMetricRecorder counts deliveries the broker marked
// redelivered (C-F08; RabbitMQ Redelivered). Optional, like the others.
type queueRedeliveryMetricRecorder interface {
	IncQueueRedelivered(queueSlot string)
}

// recordQueueRedelivered counts one redelivered delivery when the recorder
// supports it (no-op otherwise, and for a first delivery).
func recordQueueRedelivered(metrics MetricsRecorder, queueSlot string, redelivered bool) {
	if !redelivered || metrics == nil {
		return
	}
	if r, ok := metrics.(queueRedeliveryMetricRecorder); ok {
		r.IncQueueRedelivered(queueSlot)
	}
}

func (m *filteredQueueMetrics) IncQueueRedelivered(queueSlot string) {
	if m == nil || m.delegate == nil {
		return
	}
	if r, ok := m.delegate.(queueRedeliveryMetricRecorder); ok {
		r.IncQueueRedelivered(queueSlot)
	}
}

type queueDLQPublishMetricRecorder interface {
	IncQueueDLQPublish(
		queueSlot string,
		outcome string,
	)
}

// queueBacklogObserver is an optional provider capability.
//
// Backlog means application messages still owed to this service consumer.
// Implementations must not substitute retained history or client-buffer size.
// Implementations must honor context cancellation; the sampler calls Backlog
// synchronously so a timed-out provider read cannot leave a goroutine behind.
type queueBacklogObserver interface {
	Backlog(
		context.Context,
		string,
	) (int64, error)
}

type queueDepthMetricGate interface {
	QueueDepthEnabled() bool
}

// A failed sample is unknown, including when a previously valid gauge exists.
// Recorders that support this capability remove the old depth and expose the
// observation state separately.
type queueDepthUnknownRecorder interface {
	SetQueueDepthUnknown(queueSlot string)
}

const (
	queueDepthSampleInterval = time.Second
	// Every provider read is bounded below the sampling period. The sampler
	// performs reads synchronously, so at most one read exists and a timed
	// out provider cannot accumulate goroutines.
	queueDepthReadTimeout = queueDepthSampleInterval / 2
	// A successful observation is never advertised past this deadline. The
	// next bounded read must complete or clear it before expiry.
	queueDepthFreshness = 2 * queueDepthSampleInterval
)

func observeCanonicalQueueDepth(
	ctx context.Context,
	metrics MetricsRecorder,
	slots config.SlotAssignments,
	queueName string,
	source any,
) bool {
	ok, _ := observeCanonicalQueueDepthWithin(ctx, metrics, slots, queueName, source, queueDepthReadTimeout)

	return ok
}

// queueDepthTarget resolves where a queue's depth is published: the local
// slot, unless the gauge is disabled for this service.
func queueDepthTarget(
	metrics MetricsRecorder,
	slots config.SlotAssignments,
	queueName string,
) (string, bool) {
	if metrics == nil {
		return "", false
	}
	if gate, ok := metrics.(queueDepthMetricGate); ok && !gate.QueueDepthEnabled() {
		return "", false
	}

	return slots.QueueSlot(queueName)
}

// readCanonicalQueueDepth performs one bounded provider read. A read that
// fails, reports a negative depth, or returns only after its own deadline is
// not a measurement: a late answer describes a past instant, never the
// current one.
func readCanonicalQueueDepth(
	ctx context.Context,
	observer queueBacklogObserver,
	queueName string,
	timeout time.Duration,
) (depth int64, ok bool, timedOut bool) {
	if timeout <= 0 {
		return 0, false, true
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	depth, err := observer.Backlog(readCtx, queueName)
	if readCtx.Err() != nil {
		return 0, false, ctx.Err() == nil
	}
	if err != nil || depth < 0 {
		return 0, false, false
	}

	return depth, true, false
}

func observeCanonicalQueueDepthWithin(
	ctx context.Context,
	metrics MetricsRecorder,
	slots config.SlotAssignments,
	queueName string,
	source any,
	timeout time.Duration,
) (ok bool, timedOut bool) {
	if ctx == nil {
		return false, false
	}
	slot, ok := queueDepthTarget(metrics, slots, queueName)
	if !ok {
		return false, false
	}

	unknown := func() {
		if recorder, ok := metrics.(queueDepthUnknownRecorder); ok {
			recorder.SetQueueDepthUnknown(slot)
		}
	}
	observer, ok := source.(queueBacklogObserver)
	if !ok {
		unknown()
		return false, false
	}

	depth, ok, timedOut := readCanonicalQueueDepth(ctx, observer, queueName, timeout)
	if !ok {
		// Best-effort telemetry must never turn a broker
		// observation failure into an application failure.
		unknown()
		return false, timedOut
	}

	metrics.SetQueueDepth(
		slot,
		float64(depth),
	)

	return true, false
}

// queueDepthPublication is the one writer of a consumer's queue-depth gauge.
//
// queue_depth_known=1 is a claim that queue_depth is a successful, fresh
// measurement of the backlog owed to this consumer now. The claim is
// therefore owned by exactly one sampler and carries an expiry that runs
// independently of the provider read: a measurement is withdrawn unless a
// newer one replaces it within queueDepthFreshness, whether the next read
// fails, times out, never returns or the sampler has stopped. A value is
// never left advertised as known merely because nothing overwrote it; an
// idle or paused consumer produces no deliveries, so a gauge refreshed only
// by deliveries would keep reporting its last value as current (LIVE-P2-01).
type queueDepthPublication struct {
	metrics MetricsRecorder
	slot    string

	mu      sync.Mutex
	gen     uint64
	expiry  *time.Timer
	stopped bool
}

func (p *queueDepthPublication) publish(depth int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return
	}
	p.gen++
	gen := p.gen
	p.metrics.SetQueueDepth(p.slot, float64(depth))
	if p.expiry != nil {
		p.expiry.Stop()
	}
	p.expiry = time.AfterFunc(queueDepthFreshness, func() { p.expire(gen) })
}

func (p *queueDepthPublication) expire(gen uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped || gen != p.gen {
		return
	}
	p.withdrawLocked()
}

func (p *queueDepthPublication) withdraw() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.stopped {
		p.withdrawLocked()
	}
}

func (p *queueDepthPublication) stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return
	}
	p.withdrawLocked()
	p.stopped = true
}

func (p *queueDepthPublication) withdrawLocked() {
	p.gen++
	if p.expiry != nil {
		p.expiry.Stop()
		p.expiry = nil
	}
	if recorder, ok := p.metrics.(queueDepthUnknownRecorder); ok {
		recorder.SetQueueDepthUnknown(p.slot)
	}
}

// startCanonicalQueueDepthSampler runs the consumer's queue-depth sampler
// and returns its stop: stop cancels it and waits for its withdrawal, so a
// consumer that has returned no longer advertises a depth. The wait is
// bounded by the freshness window, after which the expiry withdraws the
// value anyway even if a provider read ignores its cancellation.
func startCanonicalQueueDepthSampler(
	ctx context.Context,
	metrics MetricsRecorder,
	slots config.SlotAssignments,
	queueName string,
	source any,
) func() {
	samplerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runCanonicalQueueDepthSampler(samplerCtx, metrics, slots, queueName, source)
	}()

	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(queueDepthFreshness):
		}
	}
}

// runCanonicalQueueDepthSampler is the only writer of a consumer's queue
// depth. It samples until its consumer stops: a failed or timed-out read
// withdraws the measurement and the next tick tries again (reads are
// synchronous, so at most one is ever in flight), and stopping withdraws it
// too, since no current measurement exists once the consumer is gone.
func runCanonicalQueueDepthSampler(
	ctx context.Context,
	metrics MetricsRecorder,
	slots config.SlotAssignments,
	queueName string,
	source any,
) {
	if ctx == nil {
		return
	}
	slot, ok := queueDepthTarget(metrics, slots, queueName)
	if !ok {
		return
	}
	p := &queueDepthPublication{metrics: metrics, slot: slot}
	defer p.stop()
	observer, ok := source.(queueBacklogObserver)
	if !ok {
		p.withdraw()
		<-ctx.Done()

		return
	}

	ticker := time.NewTicker(queueDepthSampleInterval)
	defer ticker.Stop()
	for {
		if depth, ok, _ := readCanonicalQueueDepth(ctx, observer, queueName, queueDepthReadTimeout); ok {
			p.publish(depth)
		} else {
			p.withdraw()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type filteredQueueMetrics struct {
	delegate          MetricsRecorder
	queueDepthEnabled bool
}

// FilterQueueDepthMetrics keeps queue-consume telemetry active while honoring
// behaviour.queue_depth_metric for the queue-depth gauge.
func FilterQueueDepthMetrics(
	metrics MetricsRecorder,
	queueDepthEnabled bool,
) MetricsRecorder {
	if metrics == nil {
		return nil
	}

	if queueDepthEnabled {
		return metrics
	}

	return &filteredQueueMetrics{
		delegate: metrics,
	}
}

func (m *filteredQueueMetrics) QueueDepthEnabled() bool {
	return m != nil &&
		m.delegate != nil &&
		m.queueDepthEnabled
}

func (m *filteredQueueMetrics) SetQueueDepth(
	queueSlot string,
	depth float64,
) {
	if m == nil ||
		m.delegate == nil ||
		!m.queueDepthEnabled {
		return
	}

	m.delegate.SetQueueDepth(
		queueSlot,
		depth,
	)
}

func (m *filteredQueueMetrics) SetQueueDepthUnknown(queueSlot string) {
	if m == nil || m.delegate == nil || !m.queueDepthEnabled {
		return
	}
	if recorder, ok := m.delegate.(queueDepthUnknownRecorder); ok {
		recorder.SetQueueDepthUnknown(queueSlot)
	}
}

func (m *filteredQueueMetrics) ObserveQueueConsume(
	queueSlot string,
	duration time.Duration,
) {
	if m == nil || m.delegate == nil {
		return
	}

	m.delegate.ObserveQueueConsume(
		queueSlot,
		duration,
	)
}

func (m *filteredQueueMetrics) IncQueuePoison(
	queueSlot string,
	reason string,
) {
	if m == nil || m.delegate == nil {
		return
	}

	recorder, ok :=
		m.delegate.(queuePoisonMetricRecorder)
	if !ok {
		return
	}

	recorder.IncQueuePoison(
		queueSlot,
		reason,
	)
}

func (m *filteredQueueMetrics) IncQueueRetry(
	queueSlot string,
	reason string,
) {
	if m == nil || m.delegate == nil {
		return
	}

	recorder, ok :=
		m.delegate.(queueRetryMetricRecorder)
	if !ok {
		return
	}

	recorder.IncQueueRetry(
		queueSlot,
		reason,
	)
}

func (m *filteredQueueMetrics) IncQueueDLQPublish(
	queueSlot string,
	outcome string,
) {
	if m == nil || m.delegate == nil {
		return
	}

	recorder, ok :=
		m.delegate.(queueDLQPublishMetricRecorder)
	if !ok {
		return
	}

	recorder.IncQueueDLQPublish(
		queueSlot,
		outcome,
	)
}

func recordQueuePoison(
	metrics MetricsRecorder,
	slots config.SlotAssignments,
	queueName string,
	reason string,
) {
	if metrics == nil {
		return
	}

	switch reason {
	case queuePoisonInvalidEventID,
		queuePoisonEventIDMismatch:
	default:
		return
	}

	recorder, ok :=
		metrics.(queuePoisonMetricRecorder)
	if !ok {
		return
	}

	queueSlot, ok :=
		slots.QueueSlot(queueName)
	if !ok {
		return
	}

	recorder.IncQueuePoison(
		queueSlot,
		reason,
	)
}

func recordQueueRetry(
	metrics MetricsRecorder,
	slots config.SlotAssignments,
	queueName string,
	handlerErr error,
) {
	if metrics == nil || handlerErr == nil {
		return
	}

	recorder, ok :=
		metrics.(queueRetryMetricRecorder)
	if !ok {
		return
	}

	queueSlot, ok :=
		slots.QueueSlot(queueName)
	if !ok {
		return
	}

	reason := queueRetryHandlerError
	if errors.Is(
		handlerErr,
		errQueueHandlerPanicked,
	) {
		reason =
			queueRetryHandlerPanic
	}

	recorder.IncQueueRetry(
		queueSlot,
		reason,
	)
}

func recordQueueDLQPublish(
	metrics MetricsRecorder,
	slots config.SlotAssignments,
	queueName string,
	outcome string,
) {
	if metrics == nil {
		return
	}

	switch outcome {
	case queueDLQPublishSuccess,
		queueDLQPublishFailure:
	default:
		return
	}

	recorder, ok :=
		metrics.(queueDLQPublishMetricRecorder)
	if !ok {
		return
	}

	queueSlot, ok :=
		slots.QueueSlot(queueName)
	if !ok {
		return
	}

	recorder.IncQueueDLQPublish(
		queueSlot,
		outcome,
	)
}

type QueueLogger interface {
	QueuePublish(
		context.Context,
		telemetry.Correlation,
		string,
		string,
	)

	QueueConsume(
		context.Context,
		telemetry.Correlation,
		string,
		string,
	)
}

type Publisher struct {
	store      Store
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	metrics    MetricsRecorder
	logger     QueueLogger
}

type PublishResult struct {
	OK      bool
	EventID string
	RedisID string
	Err     error
}

func NewPublisher(store Store) *Publisher {
	return &Publisher{
		store:      store,
		tracer:     otel.Tracer(queueTracerName),
		propagator: otel.GetTextMapPropagator(),
	}
}

func NewPublisherWithTelemetry(
	store Store,
	tracer trace.Tracer,
	propagator propagation.TextMapPropagator,
) *Publisher {
	return &Publisher{
		store:      store,
		tracer:     tracer,
		propagator: propagator,
	}
}

// Publish satisfies the server queue boundary while keeping the richer
// PublishEvent result available to queue-specific tests and telemetry.
func (p *Publisher) SetMetrics(metrics MetricsRecorder) {
	p.metrics = metrics
}

func (p *Publisher) SetLogger(logger QueueLogger) {
	p.logger = logger
}

func (p *Publisher) Publish(
	ctx context.Context,
	slot string,
	call config.CallConfig,
	payload []byte,
) bool {
	return p.PublishEvent(ctx, slot, call, payload).OK
}

func (p *Publisher) PublishEvent(
	ctx context.Context,
	slot string,
	call config.CallConfig,
	payload []byte,
) PublishResult {
	queueName, err := queueNameFromCall(call)
	if err != nil {
		return PublishResult{Err: err}
	}
	if p == nil || p.store == nil {
		return PublishResult{Err: fmt.Errorf("redis streams store is required")}
	}

	tracer := p.tracer
	if tracer == nil {
		tracer = otel.Tracer(queueTracerName)
	}

	ctx, span := tracer.Start(
		ctx,
		queuePublishSpanName,
		trace.WithSpanKind(trace.SpanKindProducer),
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
		span.SetStatus(codes.Error, "event id generation failed")

		if p.logger != nil {
			p.logger.QueuePublish(
				ctx,
				telemetry.Correlation{},
				slot,
				"error",
			)
		}

		return PublishResult{Err: err}
	}

	// CRITICAL: inject only after the PRODUCER span exists, using its context.
	// Injecting the ambient request context would make the consumer a sibling
	// of the producer and break async causality.
	carrier := propagation.MapCarrier{}
	p.propagatorOrDefault().Inject(ctx, carrier)

	values := make(map[string]any, len(carrier)+2)
	values[fieldPayload] = string(payload)
	values[fieldEventID] = eventID

	for key, value := range carrier {
		values[key] = value
	}

	redisID, err := p.store.Add(
		ctx,
		queueName,
		values,
	)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "redis stream publish failed")

		if p.logger != nil {
			p.logger.QueuePublish(
				ctx,
				telemetry.Correlation{
					EventID: eventID,
				},
				slot,
				"error",
			)
		}

		return PublishResult{
			EventID: eventID,
			Err:     err,
		}
	}

	if p.logger != nil {
		p.logger.QueuePublish(
			ctx,
			telemetry.Correlation{
				EventID: eventID,
			},
			slot,
			"ok",
		)
	}

	return PublishResult{
		OK:      true,
		EventID: eventID,
		RedisID: redisID,
	}
}

func (p *Publisher) propagatorOrDefault() propagation.TextMapPropagator {
	if p.propagator != nil {
		return p.propagator
	}
	return propagation.TraceContext{}
}

type Message struct {
	ID      string
	EventID string
	Payload []byte
	Queue   string
}

type Handler func(context.Context, Message) error

const (
	queuePoisonReasonField     = "poison_reason"
	queuePoisonInvalidEventID  = "invalid_event_id"
	queuePoisonEventIDMismatch = "event_id_message_id_mismatch"

	queueRetryHandlerError = "handler_error"
	queueRetryHandlerPanic = "handler_panic"

	queueDLQPublishSuccess = "success"
	queueDLQPublishFailure = "failure"
)

var (
	errQueueHandlerPanicked = errors.New(
		"queue handler panicked",
	)
	errQueueInvalidEventID = errors.New(
		"queue message requires non-empty event_id",
	)
)

func requiredQueueEventID(
	value string,
) (string, error) {
	value = strings.TrimSpace(value)

	if value == "" {
		return "", errQueueInvalidEventID
	}

	return value, nil
}

func redisRequiredEventID(
	values map[string]any,
) (string, error) {
	if values == nil {
		return "", errQueueInvalidEventID
	}

	raw, ok := values[fieldEventID]
	if !ok {
		return "", errQueueInvalidEventID
	}

	var value string

	switch typed := raw.(type) {
	case string:
		value = typed

	case []byte:
		value = string(typed)

	default:
		// Do not stringify arbitrary values. Doing so could turn
		// malformed broker input into an apparently valid identity.
		return "", errQueueInvalidEventID
	}

	return requiredQueueEventID(
		value,
	)
}

func callQueueHandler(
	ctx context.Context,
	message Message,
	handler Handler,
) (err error) {
	defer func() {
		if recover() != nil {
			// Deliberately discard the recovered value.
			//
			// Panic payloads may contain private application data.
			// Consumer telemetry receives only this stable sentinel.
			err = errQueueHandlerPanicked
		}
	}()

	return handler(
		ctx,
		message,
	)
}

type ConsumerRunner struct {
	store       Store
	serviceName string
	tracer      trace.Tracer
	propagator  propagation.TextMapPropagator
	metrics     MetricsRecorder
	logger      QueueLogger
	slots       config.SlotAssignments

	depthSequence atomic.Uint64
	depthMu       sync.Mutex
	depthApplied  map[string]uint64
}

func NewConsumerRunner(
	store Store,
	serviceName string,
) *ConsumerRunner {
	return &ConsumerRunner{
		store:       store,
		serviceName: serviceName,
		tracer:      otel.Tracer(queueTracerName),
		propagator:  otel.GetTextMapPropagator(),
	}
}

func NewConsumerRunnerWithTelemetry(
	store Store,
	serviceName string,
	tracer trace.Tracer,
	propagator propagation.TextMapPropagator,
) *ConsumerRunner {
	return &ConsumerRunner{
		store:       store,
		serviceName: serviceName,
		tracer:      tracer,
		propagator:  propagator,
	}
}

// Run creates exactly cfg.Concurrency workers and joins them before returning.
// No per-message goroutine is created, keeping concurrency bounded.
func (r *ConsumerRunner) SetMetrics(
	metrics MetricsRecorder,
	slots config.SlotAssignments,
) {
	r.metrics = metrics
	r.slots = slots
}

func (r *ConsumerRunner) SetLogger(
	logger QueueLogger,
	slots config.SlotAssignments,
) {
	r.logger = logger
	r.slots = slots
}

func redisErrorHasCode(
	err error,
	code string,
) bool {
	if err == nil {
		return false
	}

	text := strings.TrimSpace(err.Error())

	return text == code ||
		strings.HasPrefix(text, code+" ")
}

func (r *ConsumerRunner) ensureRedisConsumerGroup(
	ctx context.Context,
	queueName string,
	group string,
) error {
	err := r.store.CreateGroup(
		ctx,
		queueName,
		group,
		redisConsumerGroupStartID,
	)

	if err == nil ||
		redisErrorHasCode(err, "BUSYGROUP") {
		return nil
	}

	return fmt.Errorf(
		"create redis consumer group: %w",
		err,
	)
}

func (r *ConsumerRunner) Run(
	ctx context.Context,
	cfg config.ConsumerConfig,
	handler Handler,
) error {
	if r == nil || r.store == nil {
		return fmt.Errorf("redis streams store is required")
	}
	if strings.TrimSpace(r.serviceName) == "" {
		return fmt.Errorf("service name is required")
	}
	if cfg.Concurrency <= 0 {
		return fmt.Errorf("consumer concurrency must be > 0")
	}
	if strings.TrimSpace(cfg.Queue) == "" {
		return fmt.Errorf("consumer queue is required")
	}
	if handler == nil {
		return fmt.Errorf("consumer handler is required")
	}

	group := r.serviceName

	err := r.ensureRedisConsumerGroup(
		ctx,
		cfg.Queue,
		group,
	)
	if err != nil {
		return err
	}

	groupRun, groupCtx := errgroup.WithContext(ctx)

	for worker := 0; worker < cfg.Concurrency; worker++ {
		worker := worker

		groupRun.Go(func() error {
			return r.worker(
				groupCtx,
				cfg,
				group,
				fmt.Sprintf("%s-%d", r.serviceName, worker),
				handler,
			)
		})
	}

	err = groupRun.Wait()
	if errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return nil
	}

	return err
}

func (r *ConsumerRunner) worker(
	ctx context.Context,
	cfg config.ConsumerConfig,
	group string,
	consumerName string,
	handler Handler,
) error {
	const (
		readBlock = 250 * time.Millisecond

		// Runtime Redis failures are expected dependency failures, not reasons
		// to terminate the whole arena-node process.
		redisFailureBackoff = 100 * time.Millisecond

		// XAUTOCLAIM is intentionally conservative. Local failures retain the
		// RawMessage in memory and retry it directly. XAUTOCLAIM is therefore
		// for restart/orphan recovery rather than aggressive work stealing.
		orphanRecoveryMinIdle = 2 * time.Minute
		orphanRecoveryEvery   = 5 * time.Second
	)

	recoveryStore, recoveryEnabled :=
		r.store.(PendingRecoveryStore)

	var retryMessage *RawMessage

	nextRecovery := time.Time{}

	for {
		if err := ctx.Err(); err != nil {
			return nil
		}

		var messages []RawMessage

		// If processing reached Redis but could not complete the ACK/DLQ
		// transition, keep the exact message locally and retry after bounded
		// backoff. This prevents XREADGROUP ">" from abandoning it in the PEL.
		if retryMessage != nil {
			messages = []RawMessage{
				*retryMessage,
			}

			retryMessage = nil

		} else if recoveryEnabled &&
			!time.Now().Before(nextRecovery) {

			recovered, err :=
				recoveryStore.RecoverPending(
					ctx,
					group,
					consumerName,
					cfg.Queue,
					orphanRecoveryMinIdle,
					1,
				)

			nextRecovery = time.Now().Add(
				orphanRecoveryEvery,
			)

			switch {
			case errors.Is(
				err,
				context.Canceled,
			),
				errors.Is(
					err,
					context.DeadlineExceeded,
				):
				return nil

			case redisErrorHasCode(
				err,
				"NOGROUP",
			):
				if repairErr :=
					r.ensureRedisConsumerGroup(
						ctx,
						cfg.Queue,
						group,
					); repairErr != nil {
					if err := sleepConsumerBackoff(
						ctx,
						redisFailureBackoff,
					); err != nil {
						return nil
					}
				}

				continue

			case err != nil:
				if err := sleepConsumerBackoff(
					ctx,
					redisFailureBackoff,
				); err != nil {
					return nil
				}

				continue
			}

			messages = recovered
		}

		if len(messages) == 0 {
			fresh, err := r.store.ReadGroup(
				ctx,
				group,
				consumerName,
				cfg.Queue,
				1,
				readBlock,
			)

			switch {
			case errors.Is(
				err,
				context.Canceled,
			),
				errors.Is(
					err,
					context.DeadlineExceeded,
				):
				return nil

			case redisErrorHasCode(
				err,
				"NOGROUP",
			):
				if repairErr :=
					r.ensureRedisConsumerGroup(
						ctx,
						cfg.Queue,
						group,
					); repairErr != nil {
					if err := sleepConsumerBackoff(
						ctx,
						redisFailureBackoff,
					); err != nil {
						return nil
					}
				}

				continue

			case err != nil:
				if err := sleepConsumerBackoff(
					ctx,
					redisFailureBackoff,
				); err != nil {
					return nil
				}

				continue
			}

			messages = fresh
		}

		r.observeQueueDepth(
			ctx,
			cfg.Queue,
			group,
		)

		processingFailed := false

		for _, message := range messages {
			if err := r.processMessage(
				ctx,
				cfg,
				group,
				message,
				handler,
			); err != nil {
				if errors.Is(
					err,
					context.Canceled,
				) ||
					errors.Is(
						err,
						context.DeadlineExceeded,
					) ||
					ctx.Err() != nil {
					return nil
				}

				// Do not terminate the consumer or process for a runtime
				// Redis transition failure. Preserve the message locally and
				// retry with backoff. Redis PEL state remains authoritative.
				copyMessage := message
				retryMessage = &copyMessage
				processingFailed = true

				break
			}
		}

		if processingFailed {
			if err := sleepConsumerBackoff(
				ctx,
				redisFailureBackoff,
			); err != nil {
				return nil
			}
		}
	}
}

func sleepConsumerBackoff(
	ctx context.Context,
	duration time.Duration,
) error {
	if duration <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}

	timer := time.NewTimer(duration)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()

	case <-timer.C:
		return nil
	}
}

func (r *ConsumerRunner) settlePoisonMessage(
	ctx context.Context,
	cfg config.ConsumerConfig,
	group string,
	raw RawMessage,
	reason string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if cfg.OnError.DLQ {
		values := make(
			map[string]any,
			len(raw.Values)+2,
		)

		for key, value := range raw.Values {
			values[key] = value
		}

		// Preserve the original malformed identity exactly as
		// received. Never synthesize a canonical event_id.
		values["source_message_id"] = raw.ID
		values[queuePoisonReasonField] = reason

		if _, err := r.store.Add(
			ctx,
			cfg.Queue+".dlq",
			values,
		); err != nil {
			recordQueueDLQPublish(
				r.metrics,
				r.slots,
				cfg.Queue,
				queueDLQPublishFailure,
			)
			return fmt.Errorf(
				"publish redis poison DLQ message: %w",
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

	if _, err := r.store.Ack(
		ctx,
		cfg.Queue,
		group,
		raw.ID,
	); err != nil {
		return fmt.Errorf(
			"ack redis poison stream message: %w",
			err,
		)
	}

	return nil
}

func (r *ConsumerRunner) processMessage(
	ctx context.Context,
	cfg config.ConsumerConfig,
	group string,
	raw RawMessage,
	handler Handler,
) error {
	started := time.Now()

	// Re-sample after ACK/DLQ handling so a drained consumer group
	// returns to queue_depth=0 even though Redis retains stream history.
	defer r.observeQueueDepth(
		ctx,
		cfg.Queue,
		group,
	)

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

	eventID, identityErr :=
		redisRequiredEventID(
			raw.Values,
		)
	if identityErr != nil {
		recordQueuePoison(
			r.metrics,
			r.slots,
			cfg.Queue,
			queuePoisonInvalidEventID,
		)

		return r.settlePoisonMessage(
			ctx,
			cfg,
			group,
			raw,
			queuePoisonInvalidEventID,
		)
	}

	carrier := propagation.MapCarrier{}

	for key, value := range raw.Values {
		switch key {
		case fieldPayload, fieldEventID:
			continue
		default:
			if text, ok := value.(string); ok {
				carrier[key] = text
			}
		}
	}

	parentCtx := r.propagatorOrDefault().Extract(ctx, carrier)

	message := Message{
		ID:      raw.ID,
		EventID: eventID,
		Payload: []byte(stringValue(raw.Values[fieldPayload])),
		Queue:   cfg.Queue,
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

	if retries < 0 || retries > config.MaxRetryCount {
		// Startup validation normally rejects this. Runtime callers that bypass
		// validation must still execute at least one bounded attempt.
		retries = 0
	}

	attempts := retries + 1

	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		tracer := r.tracer
		if tracer == nil {
			tracer = otel.Tracer(queueTracerName)
		}

		consumerCtx, span := tracer.Start(
			parentCtx,
			queueConsumeSpanName,
			trace.WithSpanKind(trace.SpanKindConsumer),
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

			if _, ackErr := r.store.Ack(
				ctx,
				cfg.Queue,
				group,
				raw.ID,
			); ackErr != nil {
				return fmt.Errorf("ack redis stream message: %w", ackErr)
			}

			logOutcome = "ok"
			return nil
		}

		span.RecordError(err)
		span.SetStatus(codes.Error, "consumer handler failed")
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
		values := make(map[string]any, len(raw.Values)+1)
		for key, value := range raw.Values {
			values[key] = value
		}
		values["source_message_id"] = raw.ID

		if _, err := r.store.Add(
			ctx,
			cfg.Queue+".dlq",
			values,
		); err != nil {
			recordQueueDLQPublish(
				r.metrics,
				r.slots,
				cfg.Queue,
				queueDLQPublishFailure,
			)
			return fmt.Errorf("publish redis DLQ message: %w", err)
		}

		recordQueueDLQPublish(
			r.metrics,
			r.slots,
			cfg.Queue,
			queueDLQPublishSuccess,
		)
	}

	// After the configured finite retry budget has been exhausted, acknowledge
	// the original message. With DLQ enabled it has been preserved there;
	// without DLQ this is an explicit bounded drop rather than a hot retry loop.
	if _, err := r.store.Ack(
		ctx,
		cfg.Queue,
		group,
		raw.ID,
	); err != nil {
		return fmt.Errorf("ack failed redis stream message: %w", err)
	}

	return nil
}

func (r *ConsumerRunner) observeQueueDepth(
	ctx context.Context,
	queueName string,
	group string,
) {
	if r == nil || r.metrics == nil || r.store == nil {
		return
	}

	backlogStore, ok := r.store.(GroupBacklogStore)
	if !ok {
		return
	}

	slot, ok := r.slots.QueueSlot(queueName)
	if !ok {
		return
	}

	sequence := r.depthSequence.Add(1)

	depth, err := backlogStore.GroupBacklog(
		ctx,
		queueName,
		group,
	)
	if err != nil {
		// Backlog telemetry is best effort and must never turn
		// successful queue processing into an application failure.
		return
	}

	r.depthMu.Lock()
	defer r.depthMu.Unlock()

	if r.depthApplied == nil {
		r.depthApplied = make(map[string]uint64)
	}

	if sequence <= r.depthApplied[slot] {
		return
	}

	r.metrics.SetQueueDepth(
		slot,
		float64(depth),
	)

	r.depthApplied[slot] = sequence
}

func (r *ConsumerRunner) propagatorOrDefault() propagation.TextMapPropagator {
	if r.propagator != nil {
		return r.propagator
	}
	return propagation.TraceContext{}
}

func QueueDepth(
	ctx context.Context,
	store Store,
	queueName string,
) (int64, error) {
	if store == nil {
		return 0, fmt.Errorf("redis streams store is required")
	}
	if strings.TrimSpace(queueName) == "" {
		return 0, fmt.Errorf("queue name is required")
	}

	return store.Len(ctx, queueName)
}

func queueNameFromCall(call config.CallConfig) (string, error) {
	if call.Kind != "async_publish" {
		return "", fmt.Errorf("call kind must be async_publish")
	}

	queueName := strings.TrimPrefix(call.Target, "queue:")
	if queueName == call.Target || strings.TrimSpace(queueName) == "" {
		return "", fmt.Errorf("async target must identify a queue")
	}

	return queueName, nil
}

func newEventID() (string, error) {
	var raw [16]byte

	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate event id: %w", err)
	}

	return hex.EncodeToString(raw[:]), nil
}

func stringValue(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case []byte:
		return string(v)
	default:
		return fmt.Sprint(v)
	}
}
