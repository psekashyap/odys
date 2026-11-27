package liveworld

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// sleepBounded waits for d, or returns as soon as ctx is done.
func sleepBounded(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type kafkaTrafficObservation struct {
	CurrentOffset int64
	LogEndOffset  int64
	Lag           int64
	Partitions    int
	Active        bool
}

// kafkaLineKind classifies one line of kafka-consumer-groups.sh output.
type kafkaLineKind int

const (
	// kafkaLineData is a describe row: the group's own name, a topic, a
	// partition number and its offsets.
	kafkaLineData kafkaLineKind = iota
	// kafkaLineHeader is the column header.
	kafkaLineHeader
	// kafkaLineNotice is a benign tool notice ("Consumer group 'x' has no
	// active members.", a rebalance warning): not data, not a failure.
	kafkaLineNotice
	// kafkaLineTransient is a tool error that describes a momentary
	// cluster condition (a coordinator that is not available yet, a
	// rebalance in progress, a timed-out describe). It is retried.
	kafkaLineTransient
	// kafkaLineToolError is a terminal Kafka tool error.
	kafkaLineToolError
	// kafkaLineMalformed is output this parser does not understand. It is
	// never interpreted as data.
	kafkaLineMalformed
)

// kafkaTransientMarkers are the Kafka error classes that mean "ask again":
// they describe a cluster that is still settling, not a broken world.
var kafkaTransientMarkers = []string{
	"CoordinatorNotAvailable",
	"COORDINATOR_NOT_AVAILABLE",
	"NotCoordinator",
	"NOT_COORDINATOR",
	"CoordinatorLoadInProgress",
	"COORDINATOR_LOAD_IN_PROGRESS",
	"GroupLoadInProgress",
	"RebalanceInProgress",
	"REBALANCE_IN_PROGRESS",
	"LeaderNotAvailable",
	"LEADER_NOT_AVAILABLE",
	"UnknownTopicOrPartition",
	"TimeoutException",
	"DisconnectException",
	"Timed out waiting",
	"Call: describeGroups",
	"Call: listOffsets",
}

// classifyKafkaLine decides what one line is. A line is data only when it
// has the shape of a describe row for the group being described: V6 took any
// line with seven or more fields as data, so a CLI error line
// ("Error: Executing consumer group command failed due to ...") was read as
// a row whose group was "Error:" and the deploy failed (DB5-004).
func classifyKafkaLine(text string, group string) kafkaLineKind {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return kafkaLineMalformed
	}

	if fields[0] == "GROUP" {
		return kafkaLineHeader
	}

	if kafkaGroupStateNotice(text) {
		return kafkaLineNotice
	}

	if strings.HasPrefix(text, "Error") ||
		strings.HasPrefix(text, "Exception") ||
		strings.HasPrefix(text, "Warning") ||
		strings.HasPrefix(text, "WARN") ||
		strings.HasPrefix(text, "java.") ||
		strings.HasPrefix(text, "org.apache.kafka") ||
		strings.HasPrefix(text, "at ") ||
		strings.HasPrefix(text, "Consumer group") {

		for _, marker := range kafkaTransientMarkers {
			if strings.Contains(text, marker) {
				return kafkaLineTransient
			}
		}

		return kafkaLineToolError
	}

	// A describe row names this group, then a topic, then a partition
	// number. Anything else is output this parser does not understand.
	if len(fields) < 7 || fields[0] != group {
		return kafkaLineMalformed
	}
	if _, err := strconv.ParseInt(fields[2], 10, 64); err != nil {
		return kafkaLineMalformed
	}

	return kafkaLineData
}

// errKafkaTransient marks output that should be retried rather than failed.
var errKafkaTransient = errors.New("Kafka tool reported a transient condition")

func parseKafkaTrafficObservation(
	raw []byte,
	group string,
	topic string,
) (kafkaTrafficObservation, error) {
	var result kafkaTrafficObservation

	seenPartitions := make(
		map[int64]struct{},
	)

	for _, line := range strings.Split(
		string(raw),
		"\n",
	) {
		text := strings.TrimSpace(line)

		if text == "" {
			continue
		}

		switch classifyKafkaLine(text, group) {
		case kafkaLineHeader, kafkaLineNotice:
			continue
		case kafkaLineTransient:
			return kafkaTrafficObservation{},
				fmt.Errorf(
					"%w: %s",
					errKafkaTransient,
					text,
				)
		case kafkaLineToolError:
			return kafkaTrafficObservation{},
				fmt.Errorf(
					"Kafka consumer group %s could not be described: %s",
					group,
					text,
				)
		case kafkaLineMalformed:
			return kafkaTrafficObservation{},
				fmt.Errorf(
					"Kafka group observation %q is not a consumer-group row",
					text,
				)
		case kafkaLineData:
		}

		fields := strings.Fields(text)

		if len(fields) < 7 {
			return kafkaTrafficObservation{},
				fmt.Errorf(
					"Kafka group observation %q has %d fields; want at least 7",
					text,
					len(fields),
				)
		}

		if fields[0] != group {
			return kafkaTrafficObservation{},
				fmt.Errorf(
					"Kafka group observation group=%q want=%q",
					fields[0],
					group,
				)
		}

		if fields[1] != topic {
			continue
		}

		partition, err := strconv.ParseInt(
			fields[2],
			10,
			64,
		)
		if err != nil || partition < 0 {
			return kafkaTrafficObservation{},
				fmt.Errorf(
					"Kafka topic %s partition %q is invalid",
					topic,
					fields[2],
				)
		}

		if _, duplicate :=
			seenPartitions[partition]; duplicate {
			return kafkaTrafficObservation{},
				fmt.Errorf(
					"Kafka topic %s duplicated partition %d",
					topic,
					partition,
				)
		}

		seenPartitions[partition] =
			struct{}{}

		logEndOffset, err := strconv.ParseInt(
			fields[4],
			10,
			64,
		)
		if err != nil ||
			logEndOffset < 0 {
			return kafkaTrafficObservation{},
				fmt.Errorf(
					"Kafka topic %s log-end offset %q is invalid",
					topic,
					fields[4],
				)
		}

		currentOffset := int64(0)
		committed := fields[3] != "-"

		if committed {
			currentOffset, err =
				strconv.ParseInt(
					fields[3],
					10,
					64,
				)

			if err != nil ||
				currentOffset < 0 {
				return kafkaTrafficObservation{},
					fmt.Errorf(
						"Kafka topic %s current offset %q is invalid",
						topic,
						fields[3],
					)
			}
		}

		if currentOffset >
			logEndOffset {
			return kafkaTrafficObservation{},
				fmt.Errorf(
					"Kafka topic %s current offset=%d exceeds log-end offset=%d",
					topic,
					currentOffset,
					logEndOffset,
				)
		}

		computedLag :=
			logEndOffset -
				currentOffset

		if fields[5] != "-" {
			reportedLag, err :=
				strconv.ParseInt(
					fields[5],
					10,
					64,
				)

			if err != nil ||
				reportedLag < 0 {
				return kafkaTrafficObservation{},
					fmt.Errorf(
						"Kafka topic %s lag %q is invalid",
						topic,
						fields[5],
					)
			}

			if reportedLag !=
				computedLag {
				return kafkaTrafficObservation{},
					fmt.Errorf(
						"Kafka topic %s lag=%d inconsistent with current=%d log-end=%d",
						topic,
						reportedLag,
						currentOffset,
						logEndOffset,
					)
			}
		} else if committed {
			return kafkaTrafficObservation{},
				fmt.Errorf(
					"Kafka topic %s committed offset has missing lag",
					topic,
				)
		}

		result.CurrentOffset +=
			currentOffset

		result.LogEndOffset +=
			logEndOffset

		result.Lag +=
			computedLag

		result.Partitions++

		if fields[6] != "-" {
			result.Active = true
		}
	}

	if result.Partitions == 0 {
		return kafkaTrafficObservation{},
			fmt.Errorf(
				"Kafka consumer group %s has no rows for topic %s",
				group,
				topic,
			)
	}

	return result, nil
}

// kafkaTrafficDescribeAttempts is how many times one Kafka CLI read is
// re-run when it does not return an answer: the tool reports a transient
// cluster condition (a coordinator that is not ready, a rebalance, a
// timed-out describe) or the command reaches its own per-command deadline.
// A genuine failure is never retried away: only those classes are, and the
// last one is returned if they persist (DB5-004, D6-PCR-02).
const kafkaTrafficDescribeAttempts = 3

// kafkaTrafficDescribeBackoff spaces those attempts.
const kafkaTrafficDescribeBackoff = 2 * time.Second

// Post-activation Kafka traffic qualification is one bounded snapshot per
// stage and broker, never one per queue (D6-PCR-01). A stage is one
// `kafka-topics.sh --list` and, where offsets are needed, one
// `kafka-consumer-groups.sh --describe --all-groups`; every queue is then
// evaluated against that snapshot. The per-queue form ran 20*Q serialized
// JVM execs (~3.5-3.75 s each in the D6 campaign) and alone exhausted the
// fixed 45-minute arena-gate budget at Q=25 (G6).
const (
	// kafkaCLIExecCostEstimate is the planning cost of one in-broker
	// Kafka CLI exec: the D6 campaign measured 3.5-3.75 s (G4, G6, G13),
	// rounded up.
	kafkaCLIExecCostEstimate = 5 * time.Second

	// kafkaTrafficQualificationBudget is the declared share of the fixed
	// 45-minute arena-gate budget that post-activation Kafka traffic
	// qualification may use. The rest is owned by deploy readiness and
	// async qualification (~2-3 minutes measured), the baseline phase (at
	// most 5 minutes), the 12-minute observation window and archive
	// finalization (16.5-18 minutes from observation start to gate exit
	// measured on G0/G4). A world whose planned qualification work exceeds
	// it is refused before deployment, and a running qualification that
	// reaches it fails closed instead of consuming the gate budget.
	kafkaTrafficQualificationBudget = 15 * time.Minute

	// kafkaTrafficProgressWindow bounds how long qualification keeps
	// sampling, after its fixed samples, for a queue that has not yet shown
	// produce and consume progress. The per-queue implementation spread its
	// samples over minutes only because it was slow; G13's slowest queues
	// carried ~0.013 records/s, about one record per 78 s, so a ~90 s
	// batched qualification would fail such a healthy queue about a third
	// of the time. Progress is still required on every queue; this is how
	// long fresh evidence for it is awaited.
	kafkaTrafficProgressWindow = 10 * time.Minute

	// kafkaMinExpectedProgressRecords is how many records a queue must be
	// predicted to receive within kafkaTrafficProgressWindow for its
	// progress to be demonstrable: a healthy Poisson arrival stream then
	// shows no record at all with probability below e^-7 (0.09%).
	kafkaMinExpectedProgressRecords = 7.0

	// kafkaProgressModelMargin widens the modelled arrival time: the
	// execution model over-predicted G13's slowest queues by 1.75x
	// (0.050 modelled vs 0.0286 measured records/s over 245 s), so the
	// progress evidence awaited for a queue is 4x what its modelled rate
	// would need.
	kafkaProgressModelMargin = 4.0
)

// ErrKafkaTrafficQualificationInfeasible reports a Kafka world whose
// planned post-activation traffic qualification cannot complete within
// kafkaTrafficQualificationBudget.
var ErrKafkaTrafficQualificationInfeasible = errors.New(
	"Kafka traffic qualification cannot complete within its declared budget",
)

// kafkaTrafficQualificationCommands is the number of external Kafka CLI
// executions one post-activation qualification plans, before retries: per
// broker, a baseline topic listing and describe, then per sample a
// pre-ingress topic listing, a post-ingress topic listing and a describe.
// It does not depend on the number of queues.
func kafkaTrafficQualificationCommands(
	brokers int,
	sampleCount int,
) int {
	return brokers * (2 + 3*sampleCount)
}

// checkKafkaTrafficQualificationFeasible refuses a Kafka world whose planned
// qualification work does not fit kafkaTrafficQualificationBudget.
func checkKafkaTrafficQualificationFeasible(
	expectations []asyncExpectation,
	sampleCount int,
	pollInterval time.Duration,
) error {
	brokers := make(map[string]struct{})

	for _, expectation := range expectations {
		if expectation.Provider != "kafka" {
			continue
		}

		brokers[expectation.BackingResource] = struct{}{}
	}

	if len(brokers) == 0 {
		return nil
	}

	commands := kafkaTrafficQualificationCommands(
		len(brokers),
		sampleCount,
	)

	estimate := time.Duration(commands)*kafkaCLIExecCostEstimate +
		time.Duration(sampleCount-1)*pollInterval +
		kafkaTrafficProgressWindow

	if estimate > kafkaTrafficQualificationBudget {
		return fmt.Errorf(
			"%w: %d broker(s), %d queue(s), %d samples plan %d Kafka CLI executions plus a %s progress window (~%s) against a budget of %s",
			ErrKafkaTrafficQualificationInfeasible,
			len(brokers),
			len(expectations),
			sampleCount,
			commands,
			kafkaTrafficProgressWindow,
			estimate,
			kafkaTrafficQualificationBudget,
		)
	}

	// A queue with a modelled arrival rate must be expected to show
	// progress within the progress window. A queue without one (a world
	// deployed outside an episode) keeps the fixed-sample rule.
	for _, expectation := range expectations {
		rate := expectation.Noise.ArrivalPerSecond

		if expectation.Provider != "kafka" || rate <= 0 {
			continue
		}

		needed := kafkaProgressModelMargin * kafkaMinExpectedProgressRecords

		if expected := rate * kafkaTrafficProgressWindow.Seconds(); expected < needed {
			return fmt.Errorf(
				"%w: queue %s is predicted to receive %.4f records/s, %.1f records in the %s progress window; %.0f (%.0f x %.0f model margin) are needed to demonstrate progress",
				ErrKafkaTrafficQualificationInfeasible,
				expectation.Queue,
				rate,
				expected,
				kafkaTrafficProgressWindow,
				needed,
				kafkaMinExpectedProgressRecords,
				kafkaProgressModelMargin,
			)
		}
	}

	return nil
}

func (
	v kubectlTrafficQualificationVerifier,
) kafkaCLI() kubectlAsyncQualificationVerifier {
	return kubectlAsyncQualificationVerifier{
		runner:              v.runner,
		kafkaCommandTimeout: v.kafkaCommandTimeout,
	}
}

func (
	v kubectlTrafficQualificationVerifier,
) kafkaQualificationBudget() time.Duration {
	if v.kafkaBudget > 0 {
		return v.kafkaBudget
	}

	return kafkaTrafficQualificationBudget
}

func (
	v kubectlTrafficQualificationVerifier,
) kafkaQualificationProgressWindow() time.Duration {
	if v.kafkaProgressWindow > 0 {
		return v.kafkaProgressWindow
	}

	return kafkaTrafficProgressWindow
}

func (
	v kubectlTrafficQualificationVerifier,
) kafkaRetryBackoff() time.Duration {
	if v.kafkaBackoff > 0 {
		return v.kafkaBackoff
	}

	return kafkaTrafficDescribeBackoff
}

// kafkaRetriableCommandOutput reports whether a failed Kafka CLI execution
// that the tool itself ended (non-zero exit) described a transient cluster
// condition, such as a TimeoutException from the admin client.
func kafkaRetriableCommandOutput(
	result kubectlResult,
) bool {
	output := string(result.Stdout) + "\n" + string(result.Stderr)

	for _, marker := range kafkaTransientMarkers {
		if strings.Contains(output, marker) {
			return true
		}
	}

	return false
}

// runKafkaTrafficRead runs one Kafka CLI read inside the broker pod and
// parses it, under the existing attempt budget. Every attempt has its own
// per-command deadline (runKafkaCLI). A per-command deadline, a tool exit
// that reports a transient condition, or parsed output that does so is
// retried; parent cancellation, a genuine tool error and any other runner
// failure are returned at once.
func (
	v kubectlTrafficQualificationVerifier,
) runKafkaTrafficRead(
	ctx context.Context,
	namespace string,
	pod string,
	parse func([]byte) error,
	command ...string,
) error {
	kafka := v.kafkaCLI()

	var lastErr error

	for attempt := 1; attempt <= kafkaTrafficDescribeAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			if lastErr != nil {
				return fmt.Errorf(
					"%w (canceled after attempt %d: %v)",
					lastErr,
					attempt-1,
					err,
				)
			}

			return err
		}

		result, err := kafka.runKafkaCLI(
			ctx,
			namespace,
			pod,
			command...,
		)

		retriable := false

		switch {
		case err == nil:
			err = parse(result.Stdout)
			retriable = errors.Is(err, errKafkaTransient)

		case ctx.Err() != nil:
			// The parent ended: never retried.

		case errors.Is(err, errKafkaCommandDeadline):
			retriable = true

		default:
			retriable = kafkaRetriableCommandOutput(result)
		}

		if err == nil {
			return nil
		}

		lastErr = err

		if !retriable ||
			attempt == kafkaTrafficDescribeAttempts {
			if retriable {
				return fmt.Errorf(
					"%w (after %d attempts)",
					err,
					attempt,
				)
			}

			return err
		}

		if sleepErr := sleepBounded(
			ctx,
			v.kafkaRetryBackoff(),
		); sleepErr != nil {
			return fmt.Errorf(
				"Kafka traffic qualification canceled while the cluster was settling: %w (last attempt: %v)",
				sleepErr,
				lastErr,
			)
		}
	}

	return lastErr
}

// listKafkaTrafficTopics takes one bounded topic listing of a broker.
func (
	v kubectlTrafficQualificationVerifier,
) listKafkaTrafficTopics(
	ctx context.Context,
	namespace string,
	pod string,
) (map[string]struct{}, error) {
	var topics map[string]struct{}

	err := v.runKafkaTrafficRead(
		ctx,
		namespace,
		pod,
		func(stdout []byte) error {
			parsed, err := parseKafkaNameList(stdout)
			if err != nil {
				return fmt.Errorf(
					"parse Kafka topics: %w",
					err,
				)
			}

			topics = parsed

			return nil
		},
		"/opt/kafka/bin/kafka-topics.sh",
		"--bootstrap-server",
		"localhost:9092",
		"--list",
	)
	if err != nil {
		return nil, fmt.Errorf(
			"list Kafka topics on %s: %w",
			pod,
			err,
		)
	}

	return topics, nil
}

// kafkaTopicsHealthy is the per-queue topic predicate against one listing:
// the primary topic exists and its DLQ topic does not.
func kafkaTopicsHealthy(
	topics map[string]struct{},
	expectation asyncExpectation,
) error {
	if _, present := topics[expectation.Queue]; !present {
		return fmt.Errorf(
			"Kafka primary topic %s is missing",
			expectation.Queue,
		)
	}

	dlq := expectation.Queue + ".dlq"

	if _, present := topics[dlq]; present {
		return deadLetterError{
			message: fmt.Sprintf(
				"Kafka DLQ topic %s exists",
				dlq,
			),
		}
	}

	return nil
}

// splitKafkaTrafficGroups splits `kafka-consumer-groups.sh --describe
// --all-groups` stdout into each group's rows. Headers and group-state
// notices are skipped; a tool message is transient or terminal exactly as
// classifyKafkaLine decides for a single group; any other line without a
// group and topic fails closed.
func splitKafkaTrafficGroups(
	raw []byte,
) (map[string][]string, error) {
	rows := make(map[string][]string)

	for _, line := range strings.Split(string(raw), "\n") {
		text := strings.TrimSpace(line)

		if text == "" {
			continue
		}

		fields := strings.Fields(text)

		if fields[0] == "GROUP" {
			if len(fields) < 2 || fields[1] != "TOPIC" {
				return nil, fmt.Errorf(
					"unexpected Kafka consumer-group header %q",
					text,
				)
			}

			continue
		}

		switch classifyKafkaLine(text, fields[0]) {
		case kafkaLineNotice:
			continue
		case kafkaLineTransient:
			return nil, fmt.Errorf(
				"%w: %s",
				errKafkaTransient,
				text,
			)
		case kafkaLineToolError:
			return nil, fmt.Errorf(
				"Kafka consumer groups could not be described: %s",
				text,
			)
		}

		if len(fields) < 2 {
			return nil, fmt.Errorf(
				"Kafka group observation %q is not a consumer-group row",
				text,
			)
		}

		rows[fields[0]] = append(rows[fields[0]], text)
	}

	return rows, nil
}

// describeKafkaTrafficGroups takes one bounded describe of every consumer
// group on a broker and returns each group's rows.
func (
	v kubectlTrafficQualificationVerifier,
) describeKafkaTrafficGroups(
	ctx context.Context,
	namespace string,
	pod string,
) (map[string][]string, error) {
	var rows map[string][]string

	err := v.runKafkaTrafficRead(
		ctx,
		namespace,
		pod,
		func(stdout []byte) error {
			parsed, err := splitKafkaTrafficGroups(stdout)
			if err != nil {
				return err
			}

			rows = parsed

			return nil
		},
		"/opt/kafka/bin/kafka-consumer-groups.sh",
		"--bootstrap-server",
		"localhost:9092",
		"--describe",
		"--all-groups",
	)
	if err != nil {
		return nil, fmt.Errorf(
			"describe Kafka consumer groups on %s: %w",
			pod,
			err,
		)
	}

	return rows, nil
}

// observeKafkaTrafficQueue evaluates one queue against a describe snapshot
// with the same per-group parser the per-queue describe used: every row of
// the group is validated, rows of other topics are ignored, and the group
// must have an active consumer on the queue's topic.
func observeKafkaTrafficQueue(
	rows map[string][]string,
	expectation asyncExpectation,
) (kafkaTrafficObservation, error) {
	observation, err := parseKafkaTrafficObservation(
		[]byte(strings.Join(rows[expectation.Consumer], "\n")),
		expectation.Consumer,
		expectation.Queue,
	)
	if err != nil {
		return kafkaTrafficObservation{}, fmt.Errorf(
			"parse Kafka traffic state for queue %s: %w",
			expectation.Queue,
			err,
		)
	}

	if !observation.Active {
		return kafkaTrafficObservation{}, fmt.Errorf(
			"Kafka consumer group %s has no active consumer for queue %s",
			expectation.Consumer,
			expectation.Queue,
		)
	}

	return observation, nil
}

// kafkaTrafficBroker is one broker pod and the queue expectations it serves,
// in expectation order.
type kafkaTrafficBroker struct {
	pod          string
	expectations []asyncExpectation
}

// checkKafkaTrafficTopics takes one topic listing per broker and evaluates
// every queue against it. stage names the stage in errors.
func (
	v kubectlTrafficQualificationVerifier,
) checkKafkaTrafficTopics(
	ctx context.Context,
	namespace string,
	brokers []kafkaTrafficBroker,
	stage string,
) error {
	for _, broker := range brokers {
		topics, err := v.listKafkaTrafficTopics(
			ctx,
			namespace,
			broker.pod,
		)
		if err != nil {
			return fmt.Errorf(
				"Kafka queues %s unhealthy %s: %w",
				kafkaExpectationQueues(broker.expectations),
				stage,
				err,
			)
		}

		for _, expectation := range broker.expectations {
			if err := kafkaTopicsHealthy(
				topics,
				expectation,
			); err != nil {
				return fmt.Errorf(
					"Kafka queue %s unhealthy %s: %w",
					expectation.Queue,
					stage,
					err,
				)
			}
		}
	}

	return nil
}

// observeKafkaTrafficQueues takes one describe per broker and returns the
// observation of every queue. failure formats a per-queue error.
func (
	v kubectlTrafficQualificationVerifier,
) observeKafkaTrafficQueues(
	ctx context.Context,
	namespace string,
	brokers []kafkaTrafficBroker,
	failure string,
) (map[string]kafkaTrafficObservation, error) {
	observations := make(map[string]kafkaTrafficObservation)

	for _, broker := range brokers {
		rows, err := v.describeKafkaTrafficGroups(
			ctx,
			namespace,
			broker.pod,
		)
		if err != nil {
			return nil, fmt.Errorf(
				"Kafka queues %s %s: %w",
				kafkaExpectationQueues(broker.expectations),
				failure,
				err,
			)
		}

		for _, expectation := range broker.expectations {
			observation, err := observeKafkaTrafficQueue(
				rows,
				expectation,
			)
			if err != nil {
				return nil, fmt.Errorf(
					"Kafka queue %s %s: %w",
					expectation.Queue,
					failure,
					err,
				)
			}

			observations[expectation.Queue] = observation
		}
	}

	return observations, nil
}

func kafkaExpectationQueues(
	expectations []asyncExpectation,
) string {
	names := make([]string, 0, len(expectations))

	for _, expectation := range expectations {
		names = append(names, expectation.Queue)
	}

	return strings.Join(names, ",")
}

func (
	v kubectlTrafficQualificationVerifier,
) verifyKafkaTraffic(
	parent context.Context,
	prepared PreparedDeployment,
	sampleCount int,
	pollInterval time.Duration,
) error {
	if err := checkKafkaTrafficQualificationFeasible(
		prepared.asyncExpectations,
		sampleCount,
		pollInterval,
	); err != nil {
		return err
	}

	budget := v.kafkaQualificationBudget()

	ctx, cancel := context.WithTimeout(
		parent,
		budget,
	)
	defer cancel()

	err := v.verifyKafkaTrafficWithin(
		ctx,
		prepared,
		sampleCount,
		pollInterval,
	)
	if err != nil &&
		parent.Err() == nil &&
		errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf(
			"Kafka traffic qualification exceeded its declared budget %s: %w",
			budget,
			err,
		)
	}

	return err
}

func (
	v kubectlTrafficQualificationVerifier,
) verifyKafkaTrafficWithin(
	ctx context.Context,
	prepared PreparedDeployment,
	sampleCount int,
	pollInterval time.Duration,
) error {
	kafkaVerifier := v.kafkaCLI()

	var brokers []kafkaTrafficBroker

	brokerIndex := make(map[string]int)

	for _, expectation := range prepared.asyncExpectations {
		provider, err :=
			validateAsyncExpectation(
				expectation,
			)
		if err != nil {
			return fmt.Errorf(
				"traffic qualification: %w",
				err,
			)
		}

		if provider != "kafka" {
			return fmt.Errorf(
				"Kafka traffic qualification received provider %q",
				provider,
			)
		}

		if index, exists := brokerIndex[expectation.BackingResource]; exists {
			brokers[index].expectations = append(
				brokers[index].expectations,
				expectation,
			)

			continue
		}

		pod, err :=
			kafkaVerifier.resolveKafkaPodBounded(
				ctx,
				prepared.CompleteWorld.Namespace,
				expectation.BackingResource,
			)
		if err != nil {
			return fmt.Errorf(
				"resolve Kafka pod for backing resource %s: %w",
				expectation.BackingResource,
				err,
			)
		}

		brokerIndex[expectation.BackingResource] = len(brokers)
		brokers = append(
			brokers,
			kafkaTrafficBroker{
				pod:          pod,
				expectations: []asyncExpectation{expectation},
			},
		)
	}

	namespace := prepared.CompleteWorld.Namespace

	if err := v.checkKafkaTrafficTopics(
		ctx,
		namespace,
		brokers,
		"before traffic",
	); err != nil {
		return err
	}

	baseline, err := v.observeKafkaTrafficQueues(
		ctx,
		namespace,
		brokers,
		"baseline unavailable",
	)
	if err != nil {
		return err
	}

	lagHistory := make(
		map[string][]divergenceSample,
	)

	lastObservation := make(
		map[string]kafkaTrafficObservation,
	)

	// takeSample is one sample: a pre-ingress topic snapshot, the ingress
	// probes, a post-ingress topic snapshot and one describe snapshot,
	// whatever the number of queues.
	takeSample := func(sample int) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf(
				"Kafka traffic qualification canceled before sample %d: %w",
				sample,
				err,
			)
		}

		if err := v.checkKafkaTrafficTopics(
			ctx,
			namespace,
			brokers,
			fmt.Sprintf("before ingress at sample %d", sample),
		); err != nil {
			return err
		}

		for _, ingress := range prepared.trafficIngress {
			if err := v.prober.Probe(
				ctx,
				namespace,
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

		if err := v.checkKafkaTrafficTopics(
			ctx,
			namespace,
			brokers,
			fmt.Sprintf("after ingress at sample %d", sample),
		); err != nil {
			return err
		}

		observations, err := v.observeKafkaTrafficQueues(
			ctx,
			namespace,
			brokers,
			fmt.Sprintf("observation failed at sample %d", sample),
		)
		if err != nil {
			return err
		}

		observedAt := time.Now()

		for _, expectation := range prepared.asyncExpectations {
			observation := observations[expectation.Queue]

			lastObservation[expectation.Queue] = observation

			lagHistory[expectation.Queue] = append(
				lagHistory[expectation.Queue],
				divergenceSample{
					At:      observedAt,
					Backlog: observation.Lag,
				},
			)
		}

		return nil
	}

	waitBetween := func(sample int) error {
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
				"Kafka traffic qualification canceled between samples %d and %d: %w",
				sample,
				sample+1,
				ctx.Err(),
			)

		case <-timer.C:
			return nil
		}
	}

	baselineAt := time.Now()
	progressWindow := v.kafkaQualificationProgressWindow()

	// progressDeadline is how long, from the baseline, fresh progress
	// evidence is awaited: for every queue that has not yet shown both
	// produce and consume progress, kafkaProgressModelMargin times the
	// time its modelled arrival rate needs to deliver
	// kafkaMinExpectedProgressRecords, capped by the progress window. A queue without a modelled rate keeps the
	// fixed-sample rule and extends nothing. The zero time means no queue
	// is awaiting evidence that may still arrive.
	progressDeadline := func() time.Time {
		var wait time.Duration

		for _, expectation := range prepared.asyncExpectations {
			before := baseline[expectation.Queue]
			after := lastObservation[expectation.Queue]

			if after.LogEndOffset > before.LogEndOffset &&
				after.CurrentOffset > before.CurrentOffset {
				continue
			}

			rate := expectation.Noise.ArrivalPerSecond
			if rate <= 0 {
				continue
			}

			needed := time.Duration(
				kafkaProgressModelMargin * kafkaMinExpectedProgressRecords /
					rate * float64(time.Second),
			)
			if needed > progressWindow {
				needed = progressWindow
			}

			if needed > wait {
				wait = needed
			}
		}

		if wait == 0 {
			return time.Time{}
		}

		return baselineAt.Add(wait)
	}

	sample := 1

	for ; sample <= sampleCount; sample++ {
		if err := takeSample(sample); err != nil {
			return err
		}

		if sample < sampleCount {
			if err := waitBetween(sample); err != nil {
				return err
			}
		}
	}

	// Progress evidence: keep sampling, one bounded snapshot per stage as
	// above, until every queue has progressed or the progress window
	// closes. Every sample is re-evaluated by the same predicates below.
	for {
		deadline := progressDeadline()

		if deadline.IsZero() ||
			!time.Now().Add(pollInterval).Before(deadline) {
			break
		}

		if err := waitBetween(sample - 1); err != nil {
			return err
		}

		if err := takeSample(sample); err != nil {
			return err
		}

		sample++
	}

	for _, expectation := range prepared.asyncExpectations {
		before :=
			baseline[expectation.Queue]

		after, present :=
			lastObservation[expectation.Queue]

		if !present {
			return fmt.Errorf(
				"Kafka queue %s has no final traffic observation",
				expectation.Queue,
			)
		}

		if after.LogEndOffset <=
			before.LogEndOffset {
			return fmt.Errorf(
				"Kafka queue %s produced no progress: log-end %d -> %d",
				expectation.Queue,
				before.LogEndOffset,
				after.LogEndOffset,
			)
		}

		if after.CurrentOffset <=
			before.CurrentOffset {
			return fmt.Errorf(
				"Kafka queue %s consumed no progress: current offset %d -> %d",
				expectation.Queue,
				before.CurrentOffset,
				after.CurrentOffset,
			)
		}

		if err := evaluateSustainedDivergence(
			"Kafka",
			expectation.Queue,
			expectation.Noise,
			lagHistory[expectation.Queue],
		); err != nil {
			return err
		}
	}

	return nil
}
