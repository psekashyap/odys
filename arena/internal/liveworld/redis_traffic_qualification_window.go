package liveworld

import (
	"context"
	"fmt"
	"time"
)

type redisTrafficObservation struct {
	At        time.Time
	Produced  int64
	Consumed  int64
	Lag       int64
	Pending   int64
	DLQ       int64
	Consumers int64
}

func (
	v kubectlTrafficQualificationVerifier,
) verifyRedisTraffic(
	ctx context.Context,
	prepared PreparedDeployment,
	sampleCount int,
	pollInterval time.Duration,
) error {
	if sampleCount < 2 || sampleCount%2 != 0 {
		return fmt.Errorf(
			"Redis traffic qualification sample count=%d want positive even count",
			sampleCount,
		)
	}

	redisVerifier := kubectlAsyncQualificationVerifier{
		runner: v.runner,
	}

	podsByBacking := make(
		map[string]string,
	)

	for _, expectation := range prepared.asyncExpectations {
		if expectation.Queue == "" ||
			expectation.Consumer == "" ||
			expectation.BackingResource == "" {

			return fmt.Errorf(
				"traffic qualification contains incomplete async expectation: %+v",
				expectation,
			)
		}

		if _, exists := podsByBacking[expectation.BackingResource]; exists {
			continue
		}

		pod, err := redisVerifier.resolveRedisPod(
			ctx,
			prepared.CompleteWorld.Namespace,
			expectation.BackingResource,
		)
		if err != nil {
			return fmt.Errorf(
				"resolve Redis pod for backing resource %s: %w",
				expectation.BackingResource,
				err,
			)
		}

		podsByBacking[expectation.BackingResource] = pod
	}

	observations := make(
		map[string][]redisTrafficObservation,
		len(prepared.asyncExpectations),
	)

	// Baseline is immediate and introduces no extra wait.
	// It gives sampleCount+1 observation points, which means
	// sampleCount progress intervals, all of which the shared
	// sustained-divergence evaluator reads (D6-RC-04).
	for _, expectation := range prepared.asyncExpectations {
		pod := podsByBacking[expectation.BackingResource]

		observation, err :=
			v.observeRedisTrafficExpectation(
				ctx,
				prepared.CompleteWorld.Namespace,
				pod,
				expectation,
				0,
			)
		if err != nil {
			return fmt.Errorf(
				"Redis queue %s baseline failed: %w",
				expectation.Queue,
				err,
			)
		}

		observations[expectation.Queue] = []redisTrafficObservation{
			observation,
		}
	}

	for sample := 1; sample <= sampleCount; sample++ {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf(
				"traffic qualification canceled before sample %d: %w",
				sample,
				err,
			)
		}

		// Preserve fail-fast behavior for a DLQ that appeared
		// between traffic samples. No new ingress is issued after
		// an already-observable DLQ failure.
		for _, expectation := range prepared.asyncExpectations {
			pod := podsByBacking[expectation.BackingResource]

			dlq, err := v.redisTrafficXLEN(
				ctx,
				prepared.CompleteWorld.Namespace,
				pod,
				expectation.Queue+".dlq",
				"DLQ length",
			)
			if err != nil {
				return fmt.Errorf(
					"inspect Redis DLQ for queue %s at sample %d: %w",
					expectation.Queue,
					sample,
					err,
				)
			}

			if dlq != 0 {
				return fmt.Errorf(
					"queue %s DLQ length=%d at sample %d",
					expectation.Queue,
					dlq,
					sample,
				)
			}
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

		for _, expectation := range prepared.asyncExpectations {
			pod := podsByBacking[expectation.BackingResource]

			observation, err :=
				v.observeRedisTrafficExpectation(
					ctx,
					prepared.CompleteWorld.Namespace,
					pod,
					expectation,
					sample,
				)
			if err != nil {
				return fmt.Errorf(
					"Redis queue %s observation failed at sample %d: %w",
					expectation.Queue,
					sample,
					err,
				)
			}

			observations[expectation.Queue] = append(
				observations[expectation.Queue],
				observation,
			)
		}

		if sample == sampleCount {
			break
		}

		timer := time.NewTimer(
			pollInterval,
		)

		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}

			return fmt.Errorf(
				"traffic qualification canceled between samples %d and %d: %w",
				sample,
				sample+1,
				ctx.Err(),
			)

		case <-timer.C:
		}
	}

	for _, expectation := range prepared.asyncExpectations {
		if err := evaluateRedisTrafficWindow(
			expectation.Queue,
			expectation.Noise,
			observations[expectation.Queue],
		); err != nil {
			return err
		}
	}

	return nil
}

func (
	v kubectlTrafficQualificationVerifier,
) observeRedisTrafficExpectation(
	ctx context.Context,
	namespace string,
	pod string,
	expectation asyncExpectation,
	sample int,
) (redisTrafficObservation, error) {
	dlq, err := v.redisTrafficXLEN(
		ctx,
		namespace,
		pod,
		expectation.Queue+".dlq",
		"DLQ length",
	)
	if err != nil {
		return redisTrafficObservation{}, err
	}

	if dlq != 0 {
		return redisTrafficObservation{}, fmt.Errorf(
			"queue %s DLQ length=%d at sample %d",
			expectation.Queue,
			dlq,
			sample,
		)
	}

	produced, err := v.redisTrafficXLEN(
		ctx,
		namespace,
		pod,
		expectation.Queue,
		"stream length",
	)
	if err != nil {
		return redisTrafficObservation{}, err
	}

	groupsResult, err := v.runner.Run(
		ctx,
		"exec",
		"-n",
		namespace,
		pod,
		"--",
		"redis-cli",
		"--raw",
		"XINFO",
		"GROUPS",
		expectation.Queue,
	)
	if err != nil {
		return redisTrafficObservation{}, fmt.Errorf(
			"inspect Redis groups for queue %s at sample %d: %w",
			expectation.Queue,
			sample,
			err,
		)
	}

	groups, err := parseRedisGroupObservations(
		groupsResult.Stdout,
	)
	if err != nil {
		return redisTrafficObservation{}, fmt.Errorf(
			"parse Redis groups for queue %s at sample %d: %w",
			expectation.Queue,
			sample,
			err,
		)
	}

	group, present := findRedisGroup(
		groups,
		expectation.Consumer,
	)
	if !present {
		return redisTrafficObservation{}, fmt.Errorf(
			"queue %s consumer group %s missing at sample %d",
			expectation.Queue,
			expectation.Consumer,
			sample,
		)
	}

	if group.Consumers <= 0 {
		return redisTrafficObservation{}, fmt.Errorf(
			"queue %s consumer group %s has consumers=%d at sample %d",
			expectation.Queue,
			expectation.Consumer,
			group.Consumers,
			sample,
		)
	}

	if !group.EntriesReadKnown {
		return redisTrafficObservation{}, fmt.Errorf(
			"queue %s consumer group %s entries-read is unknown at sample %d",
			expectation.Queue,
			expectation.Consumer,
			sample,
		)
	}

	return redisTrafficObservation{
		At:        time.Now(),
		Produced:  produced,
		Consumed:  group.EntriesRead,
		Lag:       group.Lag,
		Pending:   group.Pending,
		DLQ:       dlq,
		Consumers: group.Consumers,
	}, nil
}

func (
	v kubectlTrafficQualificationVerifier,
) redisTrafficXLEN(
	ctx context.Context,
	namespace string,
	pod string,
	queue string,
	field string,
) (int64, error) {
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
		return 0, fmt.Errorf(
			"inspect Redis %s for queue %s: %w",
			field,
			queue,
			err,
		)
	}

	value, err := parseRedisNonnegativeInteger(
		result.Stdout,
		field,
	)
	if err != nil {
		return 0, fmt.Errorf(
			"parse Redis %s for queue %s: %w",
			field,
			queue,
			err,
		)
	}

	return value, nil
}

func evaluateRedisTrafficWindow(
	queue string,
	noise queueNoiseModel,
	observations []redisTrafficObservation,
) error {
	if len(observations) < 3 {
		return fmt.Errorf(
			"queue %s has %d traffic observations; want at least 3",
			queue,
			len(observations),
		)
	}

	for index, observation := range observations {
		if observation.Consumers <= 0 {
			return fmt.Errorf(
				"queue %s observation %d has consumers=%d",
				queue,
				index,
				observation.Consumers,
			)
		}

		if observation.DLQ != 0 {
			return fmt.Errorf(
				"queue %s observation %d has DLQ=%d",
				queue,
				index,
				observation.DLQ,
			)
		}

		if index == 0 {
			continue
		}

		before := observations[index-1]

		if observation.Produced < before.Produced {
			return fmt.Errorf(
				"queue %s producer position regressed: %d -> %d",
				queue,
				before.Produced,
				observation.Produced,
			)
		}

		if observation.Consumed < before.Consumed {
			return fmt.Errorf(
				"queue %s consumer position regressed: %d -> %d",
				queue,
				before.Consumed,
				observation.Consumed,
			)
		}
	}

	start := observations[0]
	end := observations[len(observations)-1]

	producerTotal :=
		end.Produced - start.Produced

	consumerTotal :=
		end.Consumed - start.Consumed

	if producerTotal <= 0 {
		return fmt.Errorf(
			"queue %s produced no progress: stream length %d -> %d",
			queue,
			start.Produced,
			end.Produced,
		)
	}

	if consumerTotal <= 0 {
		return fmt.Errorf(
			"queue %s consumed no progress: entries-read %d -> %d",
			queue,
			start.Consumed,
			end.Consumed,
		)
	}

	lag := make([]divergenceSample, 0, len(observations))
	for _, observation := range observations {
		lag = append(lag, divergenceSample{At: observation.At, Backlog: observation.Lag})
	}

	return evaluateSustainedDivergence("Redis", queue, noise, lag)
}
