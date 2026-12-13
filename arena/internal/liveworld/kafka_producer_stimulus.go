package liveworld

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const defaultAsyncProducerStimulusTimeout = 10 * time.Second

// verifyKafkaExpectationsWithStimulus makes Kafka async qualification
// self-sufficient. It proves that one bounded request through every unique
// declared producer causes NEW queue progress, then delegates consumer/lag
// admission to the existing Kafka qualification logic.
func (
	v kubectlAsyncQualificationVerifier,
) verifyKafkaExpectationsWithStimulus(
	ctx context.Context,
	namespace string,
	expectations []asyncExpectation,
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

	producers, err := kafkaQualificationProducers(expectations)
	if err != nil {
		return err
	}

	pre, err := v.captureKafkaLogEndOffsets(
		ctx,
		namespace,
		expectations,
	)
	if err != nil {
		return fmt.Errorf(
			"capture pre-stimulus Kafka offsets: %w",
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

	// Consumer assignment, committed-offset progress, lag and DLQ health
	// remain owned by the existing Kafka qualification window.
	if err := v.verifyKafkaExpectations(
		ctx,
		namespace,
		expectations,
	); err != nil {
		return err
	}

	// Take producer-side evidence after the existing observation window has
	// established consumer health. This avoids racing broker visibility at
	// the instant the bounded /work request returns.
	post, err := v.captureKafkaLogEndOffsets(
		ctx,
		namespace,
		expectations,
	)
	if err != nil {
		return fmt.Errorf(
			"capture post-stimulus Kafka offsets: %w",
			err,
		)
	}

	for _, expectation := range expectations {
		before := pre[expectation.Queue]
		after := post[expectation.Queue]

		if after <= before {
			return fmt.Errorf(
				"Kafka producer stimulus produced no new progress for queue %s: pre_log_end_offset=%d post_log_end_offset=%d",
				expectation.Queue,
				before,
				after,
			)
		}
	}

	return nil
}

// kafkaQualificationProducers validates semantic producer ownership, dedupes
// by producer service and returns stable lexical execution order.
func kafkaQualificationProducers(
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

// captureKafkaLogEndOffsets takes one get-offsets snapshot per backing Kafka
// resource. Missing topics are represented as zero so an initially absent
// auto-created topic may still prove new progress after the real /work call.
func (
	v kubectlAsyncQualificationVerifier,
) captureKafkaLogEndOffsets(
	ctx context.Context,
	namespace string,
	expectations []asyncExpectation,
) (map[string]int64, error) {
	offsets := make(
		map[string]int64,
		len(expectations),
	)

	queuesByBacking := make(
		map[string]map[string]struct{},
	)

	for _, expectation := range expectations {
		if expectation.BackingResource == "" {
			return nil, fmt.Errorf(
				"Kafka queue %s has empty backing resource",
				expectation.Queue,
			)
		}

		if _, ok := queuesByBacking[expectation.BackingResource]; !ok {
			queuesByBacking[expectation.BackingResource] = make(map[string]struct{})
		}

		queuesByBacking[expectation.BackingResource][expectation.Queue] = struct{}{}

		// Predeclare missing topics as zero.
		offsets[expectation.Queue] = 0
	}

	backings := make(
		[]string,
		0,
		len(queuesByBacking),
	)

	for backing := range queuesByBacking {
		backings = append(backings, backing)
	}

	sort.Strings(backings)

	for _, backing := range backings {
		pod, err := v.resolveKafkaPodBounded(
			ctx,
			namespace,
			backing,
		)
		if err != nil {
			return nil, fmt.Errorf(
				"resolve Kafka pod for backing %s: %w",
				backing,
				err,
			)
		}

		result, err := v.runKafkaCLI(
			ctx,
			namespace,
			pod,
			"/opt/kafka/bin/kafka-get-offsets.sh",
			"--bootstrap-server",
			"localhost:9092",
		)
		if err != nil {
			return nil, fmt.Errorf(
				"read Kafka log-end offsets for backing %s: %w",
				backing,
				err,
			)
		}

		parsed, err := parseKafkaLogEndOffsets(
			result.Stdout,
			queuesByBacking[backing],
		)
		if err != nil {
			return nil, fmt.Errorf(
				"parse Kafka log-end offsets for backing %s: %w",
				backing,
				err,
			)
		}

		for queue, value := range parsed {
			offsets[queue] = value
		}
	}

	return offsets, nil
}

// parseKafkaLogEndOffsets parses kafka-get-offsets output:
//
//	topic:partition:offset
//
// Multiple partitions are summed because qualification only needs to prove
// that the topic's total log end advanced after its declared producer ran.
func parseKafkaLogEndOffsets(
	raw []byte,
	expected map[string]struct{},
) (map[string]int64, error) {
	result := make(map[string]int64)

	text := strings.TrimSpace(string(raw))
	if text == "" {
		return result, nil
	}

	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		parts := strings.Split(line, ":")
		if len(parts) != 3 {
			return nil, fmt.Errorf(
				"Kafka offset observation %q has %d fields; want 3",
				line,
				len(parts),
			)
		}

		topic := strings.TrimSpace(parts[0])

		if _, wanted := expected[topic]; !wanted {
			continue
		}

		if _, err := strconv.ParseInt(
			strings.TrimSpace(parts[1]),
			10,
			64,
		); err != nil {
			return nil, fmt.Errorf(
				"Kafka offset observation %q has invalid partition",
				line,
			)
		}

		offset, err := strconv.ParseInt(
			strings.TrimSpace(parts[2]),
			10,
			64,
		)
		if err != nil || offset < 0 {
			return nil, fmt.Errorf(
				"Kafka offset observation %q has invalid log-end offset",
				line,
			)
		}

		result[topic] += offset
	}

	return result, nil
}
