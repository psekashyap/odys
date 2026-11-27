package liveworld

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// verifyRedisExpectationsWithStimulus makes production Redis async
// qualification self-sufficient. It snapshots producer-side stream length,
// sends one bounded ordinary /work request through every unique declared
// producer, retains the existing consumer-group/DLQ/pending/lag admission,
// then proves every declared Redis queue gained new stream history.
func (
	v kubectlAsyncQualificationVerifier,
) verifyRedisExpectationsWithStimulus(
	ctx context.Context,
	namespace string,
	expectations []asyncExpectation,
	timeout time.Duration,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"ASYNC_PRODUCER_STIMULUS_FAILED: context is required",
		)
	}

	if v.producerStimulator == nil {
		return fmt.Errorf(
			"ASYNC_PRODUCER_STIMULUS_FAILED: producer stimulator is required",
		)
	}

	producers, err := redisQualificationProducers(
		expectations,
	)
	if err != nil {
		return err
	}

	pre, err := v.captureRedisStreamLengths(
		ctx,
		namespace,
		expectations,
	)
	if err != nil {
		return fmt.Errorf(
			"capture pre-stimulus Redis stream lengths: %w",
			err,
		)
	}

	for _, producer := range producers {
		stimulusCtx, cancel := context.WithTimeout(
			ctx,
			defaultAsyncProducerStimulusTimeout,
		)

		err := v.producerStimulator.Probe(
			stimulusCtx,
			namespace,
			producer,
		)

		cancel()

		if err != nil {
			return fmt.Errorf(
				"ASYNC_PRODUCER_STIMULUS_FAILED: producer %s /work request failed: %w",
				producer,
				err,
			)
		}
	}

	for _, expectation := range expectations {
		expectationCtx, cancel := context.WithTimeout(
			ctx,
			timeout,
		)

		err := v.verifyAsyncExpectation(
			expectationCtx,
			namespace,
			"redis_streams",
			expectation,
		)

		cancel()

		if err != nil {
			return err
		}
	}

	post, err := v.captureRedisStreamLengths(
		ctx,
		namespace,
		expectations,
	)
	if err != nil {
		return fmt.Errorf(
			"capture post-stimulus Redis stream lengths: %w",
			err,
		)
	}

	for _, expectation := range expectations {
		before := pre[expectation.Queue]
		after := post[expectation.Queue]

		if after <= before {
			return fmt.Errorf(
				"Redis producer stimulus produced no new progress for queue %s: pre_xlen=%d post_xlen=%d",
				expectation.Queue,
				before,
				after,
			)
		}
	}

	return nil
}

// redisQualificationProducers validates semantic producer ownership, dedupes
// by producer service and returns stable lexical execution order.
func redisQualificationProducers(
	expectations []asyncExpectation,
) ([]string, error) {
	seen := make(map[string]struct{})

	for _, expectation := range expectations {
		if strings.TrimSpace(expectation.Producer) == "" {
			return nil, fmt.Errorf(
				"ASYNC_QUALIFICATION_PLAN_INVALID: queue %s has no declared producer",
				expectation.Queue,
			)
		}

		seen[expectation.Producer] = struct{}{}
	}

	producers := make(
		[]string,
		0,
		len(seen),
	)

	for producer := range seen {
		producers = append(
			producers,
			producer,
		)
	}

	sort.Strings(producers)

	return producers, nil
}

// captureRedisStreamLengths records one read-only XLEN observation per
// declared Redis queue. Redis consumer ACKs retain stream history, making
// stream length suitable for proving new producer-side progress during this
// bounded qualification window.
func (
	v kubectlAsyncQualificationVerifier,
) captureRedisStreamLengths(
	ctx context.Context,
	namespace string,
	expectations []asyncExpectation,
) (map[string]int64, error) {
	lengths := make(
		map[string]int64,
		len(expectations),
	)

	queuesByBacking := make(
		map[string]map[string]struct{},
	)

	for _, expectation := range expectations {
		if expectation.BackingResource == "" {
			return nil, fmt.Errorf(
				"Redis queue %s has empty backing resource",
				expectation.Queue,
			)
		}

		if _, ok := queuesByBacking[expectation.BackingResource]; !ok {
			queuesByBacking[expectation.BackingResource] =
				make(map[string]struct{})
		}

		queuesByBacking[expectation.BackingResource][expectation.Queue] =
			struct{}{}
	}

	backings := make(
		[]string,
		0,
		len(queuesByBacking),
	)

	for backing := range queuesByBacking {
		backings = append(
			backings,
			backing,
		)
	}

	sort.Strings(backings)

	for _, backing := range backings {
		pod, err := v.resolveRedisPod(
			ctx,
			namespace,
			backing,
		)
		if err != nil {
			return nil, fmt.Errorf(
				"resolve Redis pod for backing %s: %w",
				backing,
				err,
			)
		}

		queues := make(
			[]string,
			0,
			len(queuesByBacking[backing]),
		)

		for queue := range queuesByBacking[backing] {
			queues = append(
				queues,
				queue,
			)
		}

		sort.Strings(queues)

		for _, queue := range queues {
			result, err := v.runner.Run(
				ctx,
				"exec",
				"-n",
				namespace,
				pod,
				"--",
				"redis-cli",
				"--raw",
				"XLEN",
				queue,
			)
			if err != nil {
				return nil, fmt.Errorf(
					"inspect Redis stream length for queue %s: %w",
					queue,
					err,
				)
			}

			length, err :=
				parseRedisNonnegativeInteger(
					result.Stdout,
					"stream length",
				)
			if err != nil {
				return nil, fmt.Errorf(
					"parse Redis stream length for queue %s: %w",
					queue,
					err,
				)
			}

			lengths[queue] = length
		}
	}

	return lengths, nil
}
