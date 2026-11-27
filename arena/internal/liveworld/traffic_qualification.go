package liveworld

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

const (
	defaultTrafficQualificationSampleCount  = 6
	defaultTrafficQualificationPollInterval = 2 * time.Second
)

type kubectlTrafficQualificationVerifier struct {
	runner       kubectlRunner
	prober       readiness.SemanticProber
	sampleCount  int
	pollInterval time.Duration

	// kafkaCommandTimeout bounds each Kafka CLI attempt (default
	// defaultKafkaCommandTimeout), kafkaBackoff spaces retried attempts
	// (default kafkaTrafficDescribeBackoff), kafkaProgressWindow bounds the
	// wait for progress evidence (default kafkaTrafficProgressWindow) and
	// kafkaBudget bounds the whole post-activation Kafka qualification
	// (default kafkaTrafficQualificationBudget). Production uses the
	// defaults.
	kafkaCommandTimeout time.Duration
	kafkaBackoff        time.Duration
	kafkaProgressWindow time.Duration
	kafkaBudget         time.Duration

	// rabbitMQWait replaces the wait between two RabbitMQ traffic samples
	// (test-only seam; production leaves it nil and sleeps).
	rabbitMQWait func(ctx context.Context, d time.Duration) error
}

func (v kubectlTrafficQualificationVerifier) Verify(
	ctx context.Context,
	prepared PreparedDeployment,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"traffic qualification context is required",
		)
	}

	if err := validatePreparedDeployment(
		prepared,
	); err != nil {
		return fmt.Errorf(
			"validate prepared deployment for traffic qualification: %w",
			err,
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"traffic qualification canceled before verification: %w",
			err,
		)
	}

	if len(prepared.trafficManifestBytes) == 0 {
		return nil
	}

	if v.runner == nil {
		return fmt.Errorf(
			"kubectl runner is required for traffic qualification",
		)
	}

	sampleCount := v.sampleCount
	if sampleCount <= 0 {
		sampleCount = defaultTrafficQualificationSampleCount
	}
	if sampleCount < 3 {
		return fmt.Errorf(
			"traffic qualification sample count=%d want at least 3",
			sampleCount,
		)
	}

	pollInterval := v.pollInterval
	if pollInterval <= 0 {
		pollInterval = defaultTrafficQualificationPollInterval
	}

	if len(prepared.trafficIngress) == 0 {
		return fmt.Errorf(
			"traffic qualification requires at least one traffic ingress",
		)
	}

	if v.prober == nil {
		return fmt.Errorf(
			"semantic prober is required for traffic qualification",
		)
	}

	for _, ingress := range prepared.trafficIngress {
		if ingress == "" {
			return fmt.Errorf(
				"traffic qualification contains empty traffic ingress",
			)
		}
	}

	provider, err := uniformAsyncExpectationProvider(
		prepared.asyncExpectations,
	)
	if err != nil {
		return fmt.Errorf(
			"resolve traffic async provider: %w",
			err,
		)
	}

	if provider == "rabbitmq" {
		return v.verifyRabbitMQTraffic(
			ctx,
			prepared,
			sampleCount,
			pollInterval,
		)
	}

	if provider == "kafka" {
		return v.verifyKafkaTraffic(
			ctx,
			prepared,
			sampleCount,
			pollInterval,
		)
	}

	if provider != "redis_streams" {
		return fmt.Errorf(
			"unsupported traffic async provider %q",
			provider,
		)
	}

	return v.verifyRedisTraffic(
		ctx,
		prepared,
		sampleCount,
		pollInterval,
	)
}

func (v kubectlTrafficQualificationVerifier) verifyRabbitMQTraffic(
	ctx context.Context,
	prepared PreparedDeployment,
	sampleCount int,
	pollInterval time.Duration,
) error {
	rabbitVerifier := kubectlAsyncQualificationVerifier{
		runner: v.runner,
	}

	podsByBacking := make(
		map[string]string,
	)

	for _, expectation := range prepared.asyncExpectations {
		provider, err := validateAsyncExpectation(
			expectation,
		)
		if err != nil {
			return fmt.Errorf(
				"traffic qualification: %w",
				err,
			)
		}

		if provider != "rabbitmq" {
			return fmt.Errorf(
				"RabbitMQ traffic qualification received provider %q",
				provider,
			)
		}

		if _, exists := podsByBacking[expectation.BackingResource]; exists {
			continue
		}

		pod, err := rabbitVerifier.resolveRabbitMQPod(
			ctx,
			prepared.CompleteWorld.Namespace,
			expectation.BackingResource,
		)
		if err != nil {
			return fmt.Errorf(
				"resolve RabbitMQ pod for backing resource %s: %w",
				expectation.BackingResource,
				err,
			)
		}

		podsByBacking[expectation.BackingResource] = pod
	}

	// DEF-032 (Day 8): one coherent snapshot of each RabbitMQ pod per
	// sample, instead of three kubectl round trips per queue per sample.
	// rabbitmqctl list_queues and list_consumers already return every queue
	// and every consumer of the broker, so the serial per-queue loop read
	// the same broker state once per queue: its cost, and with it the
	// post-activation traffic the deploy generated before "deploy
	// returned", grew linearly with the queue count (~20 s per queue; ~348
	// s on the 16-queue small_dense/91000035 against ~100 s on the 4-queue
	// small_sparse/91000001). Every per-queue predicate (queue present, DLQ
	// empty, consumers > 0, expected consumer tag present), the sample
	// count, the ingress probes after each sample and the sustained
	// divergence evaluator are unchanged (rabbitMQTrafficSnapshot.observe).
	// The samples are spaced so that the window, which no longer stretches
	// with the queue count, still catches a stopped or overloaded consumer
	// on every modelled queue (rabbitMQTrafficSampleSpacing).
	spacing := rabbitMQTrafficSampleSpacing(
		prepared.asyncExpectations,
		sampleCount,
		pollInterval,
	)

	backlogHistory := make(
		map[string][]divergenceSample,
	)

	for sample := 1; sample <= sampleCount; sample++ {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf(
				"traffic qualification canceled before sample %d: %w",
				sample,
				err,
			)
		}

		sampleStart := time.Now()

		snapshots := make(
			map[string]*rabbitMQTrafficSnapshot,
		)

		for _, expectation := range prepared.asyncExpectations {
			pod := podsByBacking[expectation.BackingResource]

			snapshot, exists := snapshots[pod]
			if !exists {
				snapshot = &rabbitMQTrafficSnapshot{
					runner:    v.runner,
					namespace: prepared.CompleteWorld.Namespace,
					pod:       pod,
				}
				snapshots[pod] = snapshot
			}

			observation, settled, reason, err :=
				snapshot.observe(
					ctx,
					expectation,
				)
			if err != nil {
				return fmt.Errorf(
					"RabbitMQ queue %s failed at sample %d: %w",
					expectation.Queue,
					sample,
					err,
				)
			}

			if !settled {
				return fmt.Errorf(
					"RabbitMQ queue %s unhealthy at sample %d: %s",
					expectation.Queue,
					sample,
					reason,
				)
			}

			backlogHistory[expectation.Queue] = append(
				backlogHistory[expectation.Queue],
				divergenceSample{
					At:      time.Now(),
					Backlog: observation.Backlog,
				},
			)
		}

		for _, ingress := range prepared.trafficIngress {
			if err := v.prober.Probe(
				ctx,
				prepared.CompleteWorld.Namespace,
				ingress,
			); err != nil {
				return fmt.Errorf(
					"traffic ingress %s semantic qualification failed at sample %d: %w",
					ingress,
					sample,
					err,
				)
			}
		}

		if sample == sampleCount {
			break
		}

		// Consecutive samples start at least `spacing` apart and are
		// always separated by at least pollInterval of idle time.
		wait := spacing - time.Since(sampleStart)
		if wait < pollInterval {
			wait = pollInterval
		}

		if err := v.waitBetweenRabbitMQSamples(
			ctx,
			wait,
		); err != nil {
			return fmt.Errorf(
				"traffic qualification canceled between samples %d and %d: %w",
				sample,
				sample+1,
				err,
			)
		}
	}

	for _, expectation := range prepared.asyncExpectations {
		if err := evaluateSustainedDivergence(
			"RabbitMQ",
			expectation.Queue,
			expectation.Noise,
			backlogHistory[expectation.Queue],
		); err != nil {
			return err
		}
	}

	return nil
}

// waitBetweenRabbitMQSamples sleeps d or returns the context error.
// Tests replace it through rabbitMQWait to record the schedule without
// sleeping.
func (v kubectlTrafficQualificationVerifier) waitBetweenRabbitMQSamples(
	ctx context.Context,
	d time.Duration,
) error {
	if v.rabbitMQWait != nil {
		return v.rabbitMQWait(ctx, d)
	}

	timer := time.NewTimer(d)

	select {
	case <-ctx.Done():
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}

		return ctx.Err()

	case <-timer.C:
		return nil
	}
}

// maxRabbitMQTrafficSampleSpacing bounds the spacing the rules below may ask
// for. At 60 s the six-sample window is at most 300 s, about what the serial
// schedule took on the sealed 16-queue world (~56 s between two samples of
// one queue). A queue whose rules ask for more (an arrival rate of a few
// hundredths of a record per second) is qualified at the cap; the spacing
// test names what is then still guaranteed.
const maxRabbitMQTrafficSampleSpacing = 60 * time.Second

// rabbitMQTrafficOverloadFraction is the sustained excess arrival, as a
// fraction of a queue's modelled arrival rate, that the qualification window
// must be long enough to catch. The serial schedule caught 24-34% on the
// sealed small_sparse/91000001 reference world (its window was ~78 s: an
// accident of its 4 queues, not a stated requirement); one third keeps
// every modelled queue at least that sensitive wherever the cap allows.
const rabbitMQTrafficOverloadFraction = 1.0 / 3.0

// rabbitMQTrafficSampleSpacing is the minimum start-to-start spacing of two
// consecutive RabbitMQ traffic-qualification snapshots (DEF-032).
//
// Batching made a sample cost one broker round trip instead of one per
// queue, so the window no longer stretches with the queue count. It must
// still be long enough for the sustained-divergence rule (noise floor
// F = ceil(lambda*g) + b + c over the largest gap g) to catch, on every
// queue with a modelled arrival rate lambda (b = BurstRecords and
// c = ConsumerConcurrency, each at least 1), with n samples at least s
// apart:
//
//  1. a stopped consumer: it stays subscribed, so the consumer and tag
//     checks pass, but nothing is acknowledged and the backlog grows at
//     lambda. Its net growth is at least lambda*((n-2)*s + g) - b, so it
//     fails once lambda*(n-2)*s > 2b + c + 1 whatever g is. One more burst
//     (least-squares trend vs net growth) and one record of margin:
//
//     s >= (3b + c + 2) / (lambda*(n-2))
//
//  2. a consumer that falls behind by a sustained fraction
//     f = rabbitMQTrafficOverloadFraction of lambda, at nominal equal
//     spacing: growth f*lambda*(n-1)*s, less one record of integer
//     rounding, must exceed lambda*s + 1 + b + c:
//
//     s >= (2 + b + c) / (lambda*(f*(n-1) - 1))     (only when f*(n-1) > 1)
//
// The spacing is the largest such s over the queues, at least pollInterval
// and at most maxRabbitMQTrafficSampleSpacing (or pollInterval, if that is
// larger). A queue with no modelled rate adds nothing and keeps the floor
// of its unknown-rate noise model, as before.
func rabbitMQTrafficSampleSpacing(
	expectations []asyncExpectation,
	sampleCount int,
	pollInterval time.Duration,
) time.Duration {
	spacing := pollInterval

	if sampleCount < 3 {
		return spacing
	}

	overloadDivisor := rabbitMQTrafficOverloadFraction*float64(sampleCount-1) - 1

	for _, expectation := range expectations {
		model := expectation.Noise
		if model.ArrivalPerSecond <= 0 {
			continue
		}

		burst := model.BurstRecords
		if burst < 1 {
			burst = 1
		}

		concurrency := model.ConsumerConcurrency
		if concurrency < 1 {
			concurrency = 1
		}

		seconds := float64(3*burst+concurrency+2) /
			(model.ArrivalPerSecond * float64(sampleCount-2))

		if overloadDivisor > 0 {
			overload := float64(2+burst+concurrency) /
				(model.ArrivalPerSecond * overloadDivisor)
			if overload > seconds {
				seconds = overload
			}
		}

		required := time.Duration(
			math.Ceil(seconds*float64(time.Second)),
		) + time.Millisecond

		if required > spacing {
			spacing = required
		}
	}

	ceiling := maxRabbitMQTrafficSampleSpacing
	if pollInterval > ceiling {
		ceiling = pollInterval
	}

	if spacing > ceiling {
		spacing = ceiling
	}

	return spacing
}

// rabbitMQTrafficSnapshot is one sample's view of one RabbitMQ pod. It runs
// the same three reads as observeRabbitMQExpectation (diagnostics ping,
// list_queues, list_consumers), each at most once per sample, and evaluates
// every queue of the pod against that one view with the predicates of
// observeRabbitMQExpectation, in its order. A read is issued at the point
// where the serial loop would first have issued it (list_consumers only
// once some queue needs its consumer tag checked), so the verdict, and the
// queue a read failure is reported against, are the same as the serial
// loop's (TestDEF032RabbitMQSnapshotMatchesSerialObservation).
type rabbitMQTrafficSnapshot struct {
	runner    kubectlRunner
	namespace string
	pod       string

	pinged       bool
	queues       []rabbitMQQueueObservation
	queuesRead   bool
	consumers    []byte
	consumerRead bool
}

func (s *rabbitMQTrafficSnapshot) observe(
	ctx context.Context,
	expectation asyncExpectation,
) (
	rabbitMQExpectationObservation,
	bool,
	string,
	error,
) {
	if !s.pinged {
		if _, err := s.runner.Run(
			ctx,
			"exec",
			"-n",
			s.namespace,
			s.pod,
			"--",
			"rabbitmq-diagnostics",
			"-q",
			"ping",
		); err != nil {
			return rabbitMQExpectationObservation{},
				false,
				"",
				fmt.Errorf(
					"RabbitMQ diagnostics ping failed for queue %s: %w",
					expectation.Queue,
					err,
				)
		}

		s.pinged = true
	}

	if !s.queuesRead {
		queueResult, err := s.runner.Run(
			ctx,
			"exec",
			"-n",
			s.namespace,
			s.pod,
			"--",
			"rabbitmqctl",
			"list_queues",
			"name",
			"consumers",
			"messages_ready",
			"messages_unacknowledged",
			"-q",
			"--no-table-headers",
		)
		if err != nil {
			return rabbitMQExpectationObservation{},
				false,
				"",
				fmt.Errorf(
					"inspect RabbitMQ queues for queue %s: %w",
					expectation.Queue,
					err,
				)
		}

		queues, err := parseRabbitMQQueueObservations(
			queueResult.Stdout,
		)
		if err != nil {
			return rabbitMQExpectationObservation{},
				false,
				"",
				err
		}

		s.queues = queues
		s.queuesRead = true
	}

	mainQueue, present := findRabbitMQQueueObservation(
		s.queues,
		expectation.Queue,
	)

	if !present {
		return rabbitMQExpectationObservation{},
			false,
			"queue is not present",
			nil
	}

	dlqDepth := int64(0)

	dlq, dlqPresent := findRabbitMQQueueObservation(
		s.queues,
		expectation.Queue+".dlq",
	)

	if dlqPresent {
		dlqDepth =
			dlq.MessagesReady +
				dlq.MessagesUnacknowledged
	}

	if dlqDepth != 0 {
		return rabbitMQExpectationObservation{},
			false,
			"",
			deadLetterError{
				message: fmt.Sprintf(
					"queue %s RabbitMQ DLQ depth=%d",
					expectation.Queue,
					dlqDepth,
				),
			}
	}

	if mainQueue.Consumers <= 0 {
		return rabbitMQExpectationObservation{
				Backlog: mainQueue.MessagesReady +
					mainQueue.MessagesUnacknowledged,
				DLQDepth:  dlqDepth,
				Consumers: mainQueue.Consumers,
			},
			false,
			"queue has no consumers",
			nil
	}

	if !s.consumerRead {
		consumerResult, err := s.runner.Run(
			ctx,
			"exec",
			"-n",
			s.namespace,
			s.pod,
			"--",
			"rabbitmqctl",
			"list_consumers",
			"-q",
			"--no-table-headers",
		)
		if err != nil {
			return rabbitMQExpectationObservation{},
				false,
				"",
				fmt.Errorf(
					"inspect RabbitMQ consumers for queue %s: %w",
					expectation.Queue,
					err,
				)
		}

		s.consumers = consumerResult.Stdout
		s.consumerRead = true
	}

	consumerPresent, err := rabbitMQConsumerPresent(
		s.consumers,
		expectation.Queue,
		expectation.Consumer,
	)
	if err != nil {
		return rabbitMQExpectationObservation{},
			false,
			"",
			err
	}

	observation := rabbitMQExpectationObservation{
		Backlog: mainQueue.MessagesReady +
			mainQueue.MessagesUnacknowledged,
		DLQDepth:  dlqDepth,
		Consumers: mainQueue.Consumers,
	}

	if !consumerPresent {
		return observation,
			false,
			fmt.Sprintf(
				"consumer tag %s is not present",
				expectation.Consumer,
			),
			nil
	}

	return observation, true, "", nil
}
