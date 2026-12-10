package liveworld

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

const (
	defaultAsyncQualificationTimeout      = 10 * time.Second
	defaultAsyncQualificationPollInterval = 100 * time.Millisecond
)

type asyncProducerStimulator interface {
	Probe(
		ctx context.Context,
		namespace string,
		producerService string,
	) error
}

type kubectlAsyncQualificationVerifier struct {
	runner                  kubectlRunner
	producerStimulator      asyncProducerStimulator
	requireProducerStimulus bool

	// timeout is the per-expectation budget for Redis Streams and
	// RabbitMQ. Kafka expectations are instead qualified together under
	// one provider-level window (kafkaWindow), with each Kafka CLI call
	// bounded by kafkaCommandTimeout.
	timeout      time.Duration
	pollInterval time.Duration
	// backingWindow overrides the backing readiness window
	// (backingReadinessWindow) a pod lookup waits for one usable pod: tests only.
	backingWindow       time.Duration
	kafkaWindow         time.Duration
	kafkaCommandTimeout time.Duration
}

type asyncPodListProjection struct {
	Items []asyncPodProjection `json:"items"`
}

type asyncPodProjection struct {
	Metadata asyncPodMetadataProjection `json:"metadata"`
	Status   asyncPodStatusProjection   `json:"status"`
}

type asyncPodMetadataProjection struct {
	Name string `json:"name"`
}

type asyncPodStatusProjection struct {
	Phase             string                     `json:"phase"`
	ContainerStatuses []asyncContainerProjection `json:"containerStatuses"`
}

type asyncContainerProjection struct {
	Name  string `json:"name"`
	Ready bool   `json:"ready"`
}

type redisGroupObservation struct {
	Name             string
	Consumers        int64
	Pending          int64
	LastDeliveredID  string
	EntriesRead      int64
	EntriesReadKnown bool
	Lag              int64
}

// errDeadLetterObserved marks a provider DLQ check that found a
// dead-lettered message (a non-empty RabbitMQ DLQ queue or Redis DLQ stream,
// or an existing Kafka DLQ topic). The verdict is unchanged: any DLQ entry
// fails qualification.
var errDeadLetterObserved = errors.New("dead-letter observed")

// deadLetterError keeps a DLQ check's exact diagnostic while identifying it
// as errDeadLetterObserved.
type deadLetterError struct {
	message string
}

func (e deadLetterError) Error() string {
	return e.message
}

func (e deadLetterError) Is(target error) bool {
	return target == errDeadLetterObserved
}

// ErrPreTrafficDeadLetter reports a dead-letter found by async
// qualification. That runs before traffic activation, so no traffic
// generator produced the message: only deploy-time harness requests (the
// readiness probes and the async producer stimulus) can have. It still
// fails the world; it is attributed to the harness phase so that it is never
// mistaken for a workload DLQ during traffic (D6-PCR-03, G9).
var ErrPreTrafficDeadLetter = errors.New(
	"pre-traffic dead-letter observed before traffic activation",
)

// Verify is pre-traffic async admission: deploy runs it after readiness and
// before traffic activation.
func (v kubectlAsyncQualificationVerifier) Verify(
	ctx context.Context,
	prepared PreparedDeployment,
) error {
	err := v.verify(ctx, prepared)

	if err != nil &&
		errors.Is(err, errDeadLetterObserved) {
		return fmt.Errorf(
			"%w (no traffic generator active; harness readiness/qualification phase): %w",
			ErrPreTrafficDeadLetter,
			err,
		)
	}

	return err
}

func (v kubectlAsyncQualificationVerifier) verify(
	ctx context.Context,
	prepared PreparedDeployment,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"async qualification context is required",
		)
	}

	if err := validatePreparedDeployment(
		prepared,
	); err != nil {
		return fmt.Errorf(
			"validate prepared deployment for async qualification: %w",
			err,
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"async qualification canceled before verification: %w",
			err,
		)
	}

	if len(prepared.asyncExpectations) == 0 {
		return nil
	}

	if v.runner == nil {
		return fmt.Errorf(
			"kubectl runner is required for async qualification",
		)
	}

	timeout := v.timeout

	if timeout <= 0 {
		timeout = defaultAsyncQualificationTimeout
	}

	var redisExpectations []asyncExpectation
	var kafkaExpectations []asyncExpectation

	for _, expectation := range prepared.asyncExpectations {
		provider, err := validateAsyncExpectation(
			expectation,
		)
		if err != nil {
			return fmt.Errorf(
				"async qualification: %w",
				err,
			)
		}

		if provider == "redis_streams" &&
			v.requireProducerStimulus {
			redisExpectations = append(
				redisExpectations,
				expectation,
			)

			continue
		}

		if provider == "kafka" {
			kafkaExpectations = append(
				kafkaExpectations,
				expectation,
			)

			continue
		}

		err = v.verifyAsyncExpectation(
			ctx,
			prepared.BaselineWorld.Namespace,
			provider,
			expectation,
			timeout,
		)

		if err != nil {
			return err
		}
	}

	if len(redisExpectations) > 0 {
		if err := v.verifyRedisExpectationsWithStimulus(
			ctx,
			prepared.BaselineWorld.Namespace,
			redisExpectations,
			timeout,
		); err != nil {
			return err
		}
	}

	if len(kafkaExpectations) > 0 {
		if v.requireProducerStimulus {
			return v.verifyKafkaExpectationsWithStimulus(
				ctx,
				prepared.BaselineWorld.Namespace,
				kafkaExpectations,
			)
		}

		// Observation-only mode exists for the established provider-level
		// verifier tests and internal traffic-health sampling. Production
		// async admission sets requireProducerStimulus=true below.
		return v.verifyKafkaExpectations(
			ctx,
			prepared.BaselineWorld.Namespace,
			kafkaExpectations,
		)
	}

	return nil
}

// verifyAsyncExpectation resolves the expectation's backing pod under ctx (it
// waits up to the provider's backing readiness window for exactly one usable
// pod) and then gives the expectation itself timeout.
func (v kubectlAsyncQualificationVerifier) verifyAsyncExpectation(
	ctx context.Context,
	namespace string,
	provider string,
	expectation asyncExpectation,
	timeout time.Duration,
) error {
	switch provider {
	case "redis_streams":
		pod, err := v.resolveRedisPod(
			ctx,
			namespace,
			expectation.BackingResource,
		)
		if err != nil {
			return fmt.Errorf(
				"resolve Redis pod for queue %s: %w",
				expectation.Queue,
				err,
			)
		}

		expectationCtx, cancel := context.WithTimeout(
			ctx,
			v.consumerSettleWindow(provider, timeout),
		)
		err = v.waitForRedisExpectation(
			expectationCtx,
			namespace,
			pod,
			expectation,
		)
		cancel()

		if err != nil {
			return err
		}

	case "rabbitmq":
		pod, err := v.resolveRabbitMQPod(
			ctx,
			namespace,
			expectation.BackingResource,
		)
		if err != nil {
			return fmt.Errorf(
				"resolve RabbitMQ pod for queue %s: %w",
				expectation.Queue,
				err,
			)
		}

		expectationCtx, cancel := context.WithTimeout(
			ctx,
			v.consumerSettleWindow(provider, timeout),
		)
		err = v.waitForRabbitMQExpectation(
			expectationCtx,
			namespace,
			pod,
			expectation,
		)
		cancel()

		if err != nil {
			return err
		}

	default:
		return fmt.Errorf(
			"unsupported async provider %q",
			provider,
		)
	}

	return nil
}

type rabbitMQQueueObservation struct {
	Name                   string
	Consumers              int64
	MessagesReady          int64
	MessagesUnacknowledged int64
}

type rabbitMQExpectationObservation struct {
	Backlog   int64
	DLQDepth  int64
	Consumers int64
}

func normalizeAsyncExpectationProvider(
	expectation asyncExpectation,
) (string, error) {
	switch expectation.Provider {
	case "", "redis_streams":
		return "redis_streams", nil

	case "rabbitmq":
		return "rabbitmq", nil

	case "kafka":
		return "kafka", nil

	default:
		return "", fmt.Errorf(
			"unsupported async expectation provider %q",
			expectation.Provider,
		)
	}
}

func validateAsyncExpectation(
	expectation asyncExpectation,
) (string, error) {
	if expectation.Queue == "" ||
		expectation.Consumer == "" ||
		expectation.BackingResource == "" {
		return "", fmt.Errorf(
			"incomplete async expectation: %+v",
			expectation,
		)
	}

	return normalizeAsyncExpectationProvider(
		expectation,
	)
}

func uniformAsyncExpectationProvider(
	expectations []asyncExpectation,
) (string, error) {
	if len(expectations) == 0 {
		return "redis_streams", nil
	}

	selected := ""

	for _, expectation := range expectations {
		provider, err := validateAsyncExpectation(
			expectation,
		)
		if err != nil {
			return "", err
		}

		if selected == "" {
			selected = provider
			continue
		}

		if provider != selected {
			return "", fmt.Errorf(
				"mixed async providers %q and %q are not supported",
				selected,
				provider,
			)
		}
	}

	return selected, nil
}

func parseRabbitMQQueueObservations(
	raw []byte,
) ([]rabbitMQQueueObservation, error) {
	text := strings.TrimSpace(string(raw))

	if text == "" {
		return nil, nil
	}

	lines := strings.Split(text, "\n")

	result := make(
		[]rabbitMQQueueObservation,
		0,
		len(lines),
	)

	seen := make(map[string]struct{})

	for _, line := range lines {
		fields := strings.Split(
			strings.TrimSpace(line),
			"\t",
		)

		if len(fields) != 4 {
			return nil, fmt.Errorf(
				"RabbitMQ queue observation %q has %d fields; want 4",
				line,
				len(fields),
			)
		}

		name := strings.TrimSpace(fields[0])

		if name == "" {
			return nil, fmt.Errorf(
				"RabbitMQ queue observation has empty name",
			)
		}

		if _, duplicate := seen[name]; duplicate {
			return nil, fmt.Errorf(
				"RabbitMQ queue observation duplicated queue %q",
				name,
			)
		}

		seen[name] = struct{}{}

		values := make([]int64, 3)

		for index := 0; index < 3; index++ {
			value, err := strconv.ParseInt(
				strings.TrimSpace(fields[index+1]),
				10,
				64,
			)
			if err != nil || value < 0 {
				return nil, fmt.Errorf(
					"RabbitMQ queue %q field %d is not a nonnegative integer",
					name,
					index+1,
				)
			}

			values[index] = value
		}

		result = append(
			result,
			rabbitMQQueueObservation{
				Name:                   name,
				Consumers:              values[0],
				MessagesReady:          values[1],
				MessagesUnacknowledged: values[2],
			},
		)
	}

	return result, nil
}

func findRabbitMQQueueObservation(
	observations []rabbitMQQueueObservation,
	name string,
) (rabbitMQQueueObservation, bool) {
	for _, observation := range observations {
		if observation.Name == name {
			return observation, true
		}
	}

	return rabbitMQQueueObservation{}, false
}

func rabbitMQConsumerPresent(
	raw []byte,
	queue string,
	consumer string,
) (bool, error) {
	text := strings.TrimSpace(string(raw))

	if text == "" {
		return false, nil
	}

	for _, line := range strings.Split(text, "\n") {
		fields := strings.Split(
			strings.TrimSpace(line),
			"\t",
		)

		if len(fields) < 3 {
			return false, fmt.Errorf(
				"RabbitMQ consumer observation %q has fewer than 3 fields",
				line,
			)
		}

		queueName := strings.TrimSpace(fields[0])
		consumerTag := strings.TrimSpace(fields[2])

		if queueName == queue &&
			consumerTag == consumer {
			return true, nil
		}
	}

	return false, nil
}

func (v kubectlAsyncQualificationVerifier) observeRabbitMQExpectation(
	ctx context.Context,
	namespace string,
	pod string,
	expectation asyncExpectation,
) (
	rabbitMQExpectationObservation,
	bool,
	string,
	error,
) {
	if _, err := v.runner.Run(
		ctx,
		"exec",
		"-n",
		namespace,
		pod,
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

	queueResult, err := v.runner.Run(
		ctx,
		"exec",
		"-n",
		namespace,
		pod,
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

	mainQueue, present := findRabbitMQQueueObservation(
		queues,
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
		queues,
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

	consumerResult, err := v.runner.Run(
		ctx,
		"exec",
		"-n",
		namespace,
		pod,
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

	consumerPresent, err := rabbitMQConsumerPresent(
		consumerResult.Stdout,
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

func (v kubectlAsyncQualificationVerifier) waitForRabbitMQExpectation(
	ctx context.Context,
	namespace string,
	pod string,
	expectation asyncExpectation,
) error {
	pollInterval := v.pollInterval

	if pollInterval <= 0 {
		pollInterval =
			defaultAsyncQualificationPollInterval
	}

	lastReason :=
		"RabbitMQ async state has not settled"

	for {
		_, settled, reason, err :=
			v.observeRabbitMQExpectation(
				ctx,
				namespace,
				pod,
				expectation,
			)

		if err != nil {
			if ctx.Err() != nil {
				// the window closed during an observation: report what was
				// last observed, not the canceled command
				return fmt.Errorf(
					"queue %s did not settle before RabbitMQ qualification deadline: %s: %w",
					expectation.Queue,
					lastReason,
					ctx.Err(),
				)
			}

			return err
		}

		if settled {
			return nil
		}

		if reason != "" {
			lastReason = reason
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
				"queue %s did not settle before RabbitMQ qualification deadline: %s: %w",
				expectation.Queue,
				lastReason,
				ctx.Err(),
			)

		case <-timer.C:
		}
	}
}

func (v kubectlAsyncQualificationVerifier) waitForRedisExpectation(
	ctx context.Context,
	namespace string,
	pod string,
	expectation asyncExpectation,
) error {
	pollInterval := v.pollInterval
	if pollInterval <= 0 {
		pollInterval = defaultAsyncQualificationPollInterval
	}

	lastReason := "async state has not settled"

	for {
		settled, reason, err := v.observeRedisExpectation(
			ctx,
			namespace,
			pod,
			expectation,
		)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf(
					"queue %s did not settle before async qualification deadline: %s: %w",
					expectation.Queue,
					lastReason,
					ctx.Err(),
				)
			}

			return err
		}

		if settled {
			return nil
		}

		if reason != "" {
			lastReason = reason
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
				"queue %s did not settle before async qualification deadline: %s: %w",
				expectation.Queue,
				lastReason,
				ctx.Err(),
			)

		case <-timer.C:
		}
	}
}

func (v kubectlAsyncQualificationVerifier) observeRedisExpectation(
	ctx context.Context,
	namespace string,
	pod string,
	expectation asyncExpectation,
) (bool, string, error) {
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
		return false, "", fmt.Errorf(
			"inspect Redis groups for queue %s: %w",
			expectation.Queue,
			err,
		)
	}

	groups, err := parseRedisGroupObservations(
		groupsResult.Stdout,
	)
	if err != nil {
		return false, "", fmt.Errorf(
			"parse Redis groups for queue %s: %w",
			expectation.Queue,
			err,
		)
	}

	group, groupPresent := findRedisGroup(
		groups,
		expectation.Consumer,
	)

	dlqResult, err := v.runner.Run(
		ctx,
		"exec",
		"-n",
		namespace,
		pod,
		"--",
		"redis-cli",
		"--raw",
		"XLEN",
		expectation.Queue+".dlq",
	)
	if err != nil {
		return false, "", fmt.Errorf(
			"inspect Redis DLQ for queue %s: %w",
			expectation.Queue,
			err,
		)
	}

	dlqLength, err := parseRedisNonnegativeInteger(
		dlqResult.Stdout,
		"DLQ length",
	)
	if err != nil {
		return false, "", fmt.Errorf(
			"parse Redis DLQ for queue %s: %w",
			expectation.Queue,
			err,
		)
	}

	if dlqLength != 0 {
		return false, "", deadLetterError{
			message: fmt.Sprintf(
				"queue %s DLQ length=%d",
				expectation.Queue,
				dlqLength,
			),
		}
	}

	if !groupPresent {
		return false, fmt.Sprintf(
			"consumer group %s is not present",
			expectation.Consumer,
		), nil
	}

	if !group.EntriesReadKnown {
		return false, fmt.Sprintf(
			"group %s entries-read is unknown",
			expectation.Consumer,
		), nil
	}

	if group.EntriesRead <= 0 {
		return false, fmt.Sprintf(
			"group %s entries-read=%d",
			expectation.Consumer,
			group.EntriesRead,
		), nil
	}

	if group.LastDeliveredID == "" ||
		group.LastDeliveredID == "0-0" {
		return false, fmt.Sprintf(
			"group %s has no delivered message",
			expectation.Consumer,
		), nil
	}

	if group.Pending != 0 {
		return false, fmt.Sprintf(
			"group %s pending=%d",
			expectation.Consumer,
			group.Pending,
		), nil
	}

	if group.Lag != 0 {
		return false, fmt.Sprintf(
			"group %s lag=%d",
			expectation.Consumer,
			group.Lag,
		), nil
	}

	return true, "", nil
}

func (v kubectlAsyncQualificationVerifier) resolveRabbitMQPodOnce(
	ctx context.Context,
	namespace string,
	backingResource string,
) (string, error) {
	result, err := v.runner.Run(
		ctx,
		"get",
		"pods",
		"-n",
		namespace,
		"-l",
		"app.kubernetes.io/name="+backingResource,
		"--output",
		"json",
	)
	if err != nil {
		return "", fmt.Errorf(
			"query Kubernetes pods: %w",
			err,
		)
	}

	var list asyncPodListProjection

	decoder := json.NewDecoder(
		bytes.NewReader(result.Stdout),
	)

	if err := decoder.Decode(&list); err != nil {
		return "", fmt.Errorf(
			"decode Kubernetes pod projection: %w",
			err,
		)
	}

	var trailing any

	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return "", fmt.Errorf(
				"Kubernetes pod projection contains trailing JSON",
			)
		}

		return "", fmt.Errorf(
			"decode trailing Kubernetes pod projection: %w",
			err,
		)
	}

	usable := make(
		[]string,
		0,
		len(list.Items),
	)

	for _, pod := range list.Items {
		if pod.Metadata.Name == "" {
			return "", fmt.Errorf(
				"Kubernetes pod projection contains unnamed pod",
			)
		}

		if pod.Status.Phase != "Running" {
			continue
		}

		rabbitSeen := false
		rabbitReady := false

		for _, container := range pod.Status.ContainerStatuses {
			if container.Name != "rabbitmq" {
				continue
			}

			if rabbitSeen {
				return "", fmt.Errorf(
					"pod %s contains duplicate rabbitmq container status",
					pod.Metadata.Name,
				)
			}

			rabbitSeen = true
			rabbitReady = container.Ready
		}

		if rabbitSeen && rabbitReady {
			usable = append(
				usable,
				pod.Metadata.Name,
			)
		}
	}

	if len(usable) != 1 {
		return "", fmt.Errorf(
			"backing resource %s has %d usable RabbitMQ pods; want exactly 1: %w",
			backingResource,
			len(usable),
			errBackingPodNotUsable,
		)
	}

	return usable[0], nil
}

func (v kubectlAsyncQualificationVerifier) resolveRedisPodOnce(
	ctx context.Context,
	namespace string,
	backingResource string,
) (string, error) {
	result, err := v.runner.Run(
		ctx,
		"get",
		"pods",
		"-n",
		namespace,
		"-l",
		"app.kubernetes.io/name="+backingResource,
		"--output",
		"json",
	)
	if err != nil {
		return "", fmt.Errorf(
			"query Kubernetes pods: %w",
			err,
		)
	}

	var list asyncPodListProjection

	decoder := json.NewDecoder(
		bytes.NewReader(result.Stdout),
	)

	if err := decoder.Decode(&list); err != nil {
		return "", fmt.Errorf(
			"decode Kubernetes pod projection: %w",
			err,
		)
	}

	var trailing any

	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return "", fmt.Errorf(
				"Kubernetes pod projection contains trailing JSON",
			)
		}

		return "", fmt.Errorf(
			"decode trailing Kubernetes pod projection: %w",
			err,
		)
	}

	usable := make(
		[]string,
		0,
		len(list.Items),
	)

	for _, pod := range list.Items {
		if pod.Metadata.Name == "" {
			return "", fmt.Errorf(
				"Kubernetes pod projection contains unnamed pod",
			)
		}

		if pod.Status.Phase != "Running" {
			continue
		}

		redisSeen := false
		redisReady := false

		for _, container := range pod.Status.ContainerStatuses {
			if container.Name != "redis" {
				continue
			}

			if redisSeen {
				return "", fmt.Errorf(
					"pod %s contains duplicate redis container status",
					pod.Metadata.Name,
				)
			}

			redisSeen = true
			redisReady = container.Ready
		}

		if redisSeen && redisReady {
			usable = append(
				usable,
				pod.Metadata.Name,
			)
		}
	}

	if len(usable) != 1 {
		return "", fmt.Errorf(
			"backing resource %s has %d usable Redis pods; want exactly 1: %w",
			backingResource,
			len(usable),
			errBackingPodNotUsable,
		)
	}

	return usable[0], nil
}

func parseRedisGroupObservations(
	raw []byte,
) ([]redisGroupObservation, error) {
	text := strings.TrimSpace(
		string(raw),
	)

	if text == "" {
		return nil, nil
	}

	lines := strings.Split(
		text,
		"\n",
	)

	if len(lines)%2 != 0 {
		return nil, fmt.Errorf(
			"XINFO GROUPS output has odd line count %d",
			len(lines),
		)
	}

	var groups []redisGroupObservation
	var fields map[string]string

	flush := func() error {
		if fields == nil {
			return nil
		}

		group, err := redisGroupFromFields(
			fields,
		)
		if err != nil {
			return err
		}

		for _, existing := range groups {
			if existing.Name == group.Name {
				return fmt.Errorf(
					"duplicate Redis group %q",
					group.Name,
				)
			}
		}

		groups = append(
			groups,
			group,
		)

		return nil
	}

	for index := 0; index < len(lines); index += 2 {
		key := strings.TrimSpace(lines[index])
		value := strings.TrimSpace(lines[index+1])

		switch key {
		case "name":
			if fields != nil {
				if err := flush(); err != nil {
					return nil, err
				}
			}

			fields = make(
				map[string]string,
				6,
			)

		case "consumers",
			"pending",
			"last-delivered-id",
			"entries-read",
			"lag":
			if fields == nil {
				return nil, fmt.Errorf(
					"XINFO GROUPS field %q appears before name",
					key,
				)
			}

		default:
			return nil, fmt.Errorf(
				"XINFO GROUPS contains unsupported field %q",
				key,
			)
		}

		if _, duplicate := fields[key]; duplicate {
			return nil, fmt.Errorf(
				"XINFO GROUPS contains duplicate field %q",
				key,
			)
		}

		fields[key] = value
	}

	if err := flush(); err != nil {
		return nil, err
	}

	return groups, nil
}

func redisGroupFromFields(
	fields map[string]string,
) (redisGroupObservation, error) {
	required := []string{
		"name",
		"consumers",
		"pending",
		"last-delivered-id",
		"entries-read",
		"lag",
	}

	for _, field := range required {
		if _, ok := fields[field]; !ok {
			return redisGroupObservation{}, fmt.Errorf(
				"XINFO GROUPS missing field %q",
				field,
			)
		}
	}

	if fields["name"] == "" {
		return redisGroupObservation{}, fmt.Errorf(
			"XINFO GROUPS contains empty group name",
		)
	}

	if fields["last-delivered-id"] == "" {
		return redisGroupObservation{}, fmt.Errorf(
			"XINFO GROUPS contains empty last-delivered-id",
		)
	}

	consumers, err := parseRedisNonnegativeInteger(
		[]byte(fields["consumers"]),
		"consumers",
	)
	if err != nil {
		return redisGroupObservation{}, err
	}

	pending, err := parseRedisNonnegativeInteger(
		[]byte(fields["pending"]),
		"pending",
	)
	if err != nil {
		return redisGroupObservation{}, err
	}

	entriesRead := int64(0)
	entriesReadKnown :=
		strings.TrimSpace(fields["entries-read"]) != ""

	if entriesReadKnown {
		var err error

		entriesRead, err = parseRedisNonnegativeInteger(
			[]byte(fields["entries-read"]),
			"entries-read",
		)
		if err != nil {
			return redisGroupObservation{}, err
		}
	}

	lag, err := parseRedisNonnegativeInteger(
		[]byte(fields["lag"]),
		"lag",
	)
	if err != nil {
		return redisGroupObservation{}, err
	}

	return redisGroupObservation{
		Name:             fields["name"],
		Consumers:        consumers,
		Pending:          pending,
		LastDeliveredID:  fields["last-delivered-id"],
		EntriesRead:      entriesRead,
		EntriesReadKnown: entriesReadKnown,
		Lag:              lag,
	}, nil
}

func parseRedisNonnegativeInteger(
	raw []byte,
	field string,
) (int64, error) {
	value := strings.TrimSpace(
		string(raw),
	)

	if value == "" {
		return 0, fmt.Errorf(
			"%s is empty",
			field,
		)
	}

	parsed, err := strconv.ParseInt(
		value,
		10,
		64,
	)
	if err != nil {
		return 0, fmt.Errorf(
			"%s %q is not an integer: %w",
			field,
			value,
			err,
		)
	}

	if parsed < 0 {
		return 0, fmt.Errorf(
			"%s=%d is unknown or invalid",
			field,
			parsed,
		)
	}

	return parsed, nil
}

func findRedisGroup(
	groups []redisGroupObservation,
	name string,
) (redisGroupObservation, bool) {
	for _, group := range groups {
		if group.Name == name {
			return group, true
		}
	}

	return redisGroupObservation{}, false
}
