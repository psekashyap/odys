package liveworld

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

func parseKafkaNameList(
	raw []byte,
) (map[string]struct{}, error) {
	result := make(
		map[string]struct{},
	)

	for _, line := range strings.Split(
		string(raw),
		"\n",
	) {
		name := strings.TrimSpace(line)

		if name == "" {
			continue
		}

		if strings.ContainsAny(
			name,
			" \t",
		) {
			return nil, fmt.Errorf(
				"Kafka name-list entry %q contains whitespace",
				name,
			)
		}

		if _, duplicate := result[name]; duplicate {
			return nil, fmt.Errorf(
				"Kafka name-list contains duplicate %q",
				name,
			)
		}

		result[name] = struct{}{}
	}

	return result, nil
}

func kafkaGroupHasActiveMember(
	raw []byte,
	group string,
) (bool, error) {
	active := false

	for _, line := range strings.Split(
		string(raw),
		"\n",
	) {
		text := strings.TrimSpace(line)

		if text == "" {
			continue
		}

		if strings.HasPrefix(
			text,
			"Consumer group",
		) {
			if strings.Contains(
				text,
				"has no active members",
			) {
				continue
			}

			return false, fmt.Errorf(
				"unexpected Kafka consumer-group message %q",
				text,
			)
		}

		fields := strings.Fields(text)

		if len(fields) == 0 {
			continue
		}

		if fields[0] == "GROUP" {
			continue
		}

		if len(fields) < 2 {
			return false, fmt.Errorf(
				"Kafka group member row %q has fewer than 2 fields",
				text,
			)
		}

		if fields[0] != group {
			return false, fmt.Errorf(
				"Kafka group member row group=%q want=%q",
				fields[0],
				group,
			)
		}

		if fields[1] != "-" {
			active = true
		}
	}

	return active, nil
}

func (
	v kubectlAsyncQualificationVerifier,
) resolveKafkaPod(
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
		bytes.NewReader(
			result.Stdout,
		),
	)

	if err := decoder.Decode(
		&list,
	); err != nil {
		return "", fmt.Errorf(
			"decode Kubernetes pod projection: %w",
			err,
		)
	}

	var trailing any

	if err := decoder.Decode(
		&trailing,
	); err != io.EOF {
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

		kafkaSeen := false
		kafkaReady := false

		for _, container := range pod.Status.ContainerStatuses {
			if container.Name != "kafka" {
				continue
			}

			if kafkaSeen {
				return "", fmt.Errorf(
					"pod %s contains duplicate kafka container status",
					pod.Metadata.Name,
				)
			}

			kafkaSeen = true
			kafkaReady = container.Ready
		}

		if kafkaSeen &&
			kafkaReady {
			usable = append(
				usable,
				pod.Metadata.Name,
			)
		}
	}

	if len(usable) != 1 {
		return "", fmt.Errorf(
			"backing resource %s has %d usable Kafka pods; want exactly 1: %w",
			backingResource,
			len(usable),
			errBackingPodNotUsable,
		)
	}

	return usable[0], nil
}

// Kafka async qualification is owned by one provider-level window rather
// than a per-queue budget. Every Kafka CLI call pays a JVM cold start
// (~2.2-2.7s measured on an idle local world), so re-running the same
// discovery for each queue under its own short deadline could not finish a
// single observation on a fresh world. Instead each poll takes one shared
// snapshot per broker pod and evaluates every queue against it. Admission
// requires every queue to be healthy in the same polling round.
//
// The window must cover a normal fresh consumer-group convergence cycle:
// a restarted franz-go consumer can wait for its dead predecessor to be
// evicted (45s default session timeout) plus the broker's 3s initial
// rebalance delay, then commit its first offset, and the verifier needs one
// full snapshot (4 JVM calls, ~11s) to observe it. 120s covers that cycle
// with margin while still failing closed within two minutes when consumers
// never converge; it is of the same order as the broker's own 90s startup
// probe budget.
const (
	defaultKafkaQualificationWindow       = 120 * time.Second
	defaultKafkaQualificationPollInterval = time.Second

	// A single CLI call is bounded at ~10x its measured cost so a hung
	// kubectl exec cannot consume the window. Each call context derives
	// from the window context, so it can never outlive the window.
	defaultKafkaCommandTimeout = 30 * time.Second
)

// kafkaNotReevaluatedReason marks a queue that was healthy in the previous
// snapshot when the current snapshot ended before re-evaluating it.
const kafkaNotReevaluatedReason = "healthy in previous snapshot; not re-evaluated in current snapshot"

// kafkaQueueQualification is one queue expectation's result against the
// most recent snapshot of its broker. healthy is reset at the start of every
// snapshot and set only when every predicate passes against that snapshot;
// wasHealthy is diagnostic history and never counts toward admission.
type kafkaQueueQualification struct {
	expectation asyncExpectation
	pod         string
	healthy     bool
	wasHealthy  bool
	reason      string
}

func (
	v kubectlAsyncQualificationVerifier,
) verifyKafkaExpectations(
	ctx context.Context,
	namespace string,
	expectations []asyncExpectation,
) error {
	window := v.kafkaWindow

	if window <= 0 {
		window = defaultKafkaQualificationWindow
	}

	pollInterval := v.pollInterval

	if pollInterval <= 0 {
		pollInterval =
			defaultKafkaQualificationPollInterval
	}

	// Every broker is resolved before the convergence window opens: the wait
	// for a usable broker has its own window (backing_readiness.go, 150 s for
	// the 90 s Kafka startup probe), which the 120 s window must not cut.
	brokers := make(
		map[string]string,
	)

	for _, expectation := range expectations {
		if _, ok := brokers[expectation.BackingResource]; ok {
			continue
		}

		pod, err := v.resolveKafkaPodBounded(
			ctx,
			namespace,
			expectation.BackingResource,
		)
		if err != nil {
			return fmt.Errorf(
				"Kafka async qualification failed: resolve Kafka pod for queue %s: %w",
				expectation.Queue,
				err,
			)
		}

		brokers[expectation.BackingResource] = pod
	}

	windowCtx, cancel := context.WithTimeout(
		ctx,
		window,
	)
	defer cancel()

	states := make(
		[]*kafkaQueueQualification,
		0,
		len(expectations),
	)

	podsByBacking := make(
		map[string]string,
	)

	var pods []string

	for _, expectation := range expectations {
		pod, resolved :=
			podsByBacking[expectation.BackingResource]

		if !resolved {
			pod = brokers[expectation.BackingResource]

			podsByBacking[expectation.BackingResource] = pod
			pods = append(pods, pod)

			// The broker protocol check proves the pod serves the
			// Kafka API. It is a per-broker fact, so it runs once
			// per window instead of once per queue per poll.
			if _, err := v.runKafkaCLI(
				windowCtx,
				namespace,
				pod,
				"/opt/kafka/bin/kafka-broker-api-versions.sh",
				"--bootstrap-server",
				"localhost:9092",
			); err != nil {
				return v.kafkaQualificationFailure(
					ctx,
					windowCtx,
					window,
					0,
					states,
					fmt.Errorf(
						"Kafka broker protocol check failed for backing resource %s: %w",
						expectation.BackingResource,
						err,
					),
				)
			}
		}

		states = append(
			states,
			&kafkaQueueQualification{
				expectation: expectation,
				pod:         pod,
				reason:      "Kafka async state has not been observed",
			},
		)
	}

	// deadlineNonAnswers counts snapshot stages that reached their own
	// per-command deadline while the window was still open. Such a stage
	// is a non-answer, not a Kafka verdict (errKafkaCommandDeadline), so
	// it leaves its broker's queues unhealthy for this round and polling
	// continues, under the same total budget the post-activation traffic
	// verifier uses (kafkaTrafficDescribeAttempts, D6-PCR-02). Every other
	// observation error stays fatal at once, and admission still requires
	// every queue healthy in one complete snapshot (QW-1v2).
	deadlineNonAnswers := 0

	for snapshots := 1; ; snapshots++ {
		for _, pod := range pods {
			podStates := make(
				[]*kafkaQueueQualification,
				0,
				len(states),
			)

			for _, state := range states {
				if state.pod == pod {
					podStates = append(podStates, state)
				}
			}

			if err := v.observeKafkaSnapshot(
				windowCtx,
				namespace,
				pod,
				podStates,
			); err != nil {
				if errors.Is(err, errKafkaCommandDeadline) &&
					windowCtx.Err() == nil {
					deadlineNonAnswers++

					if deadlineNonAnswers < kafkaTrafficDescribeAttempts {
						for _, state := range podStates {
							// observeKafkaSnapshot already
							// reset healthy; it can only be
							// set after the last stage.
							state.healthy = false

							if state.reason != kafkaNotReevaluatedReason {
								state.reason = fmt.Sprintf(
									"Kafka snapshot returned no answer: %v",
									err,
								)
							}
						}

						continue
					}

					err = fmt.Errorf(
						"%w (after %d per-command deadline non-answers)",
						err,
						deadlineNonAnswers,
					)
				}

				return v.kafkaQualificationFailure(
					ctx,
					windowCtx,
					window,
					snapshots,
					states,
					err,
				)
			}
		}

		if kafkaAllHealthyInSnapshot(states) {
			return nil
		}

		timer := time.NewTimer(
			pollInterval,
		)

		select {
		case <-windowCtx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}

			return v.kafkaQualificationFailure(
				ctx,
				windowCtx,
				window,
				snapshots,
				states,
				nil,
			)

		case <-timer.C:
		}
	}
}

// kafkaAllHealthyInSnapshot is the Kafka provider admission invariant: it is
// true iff every queue expectation passed every predicate against the
// snapshot of this polling round. Health seen in an earlier round never
// counts, so admission cannot combine observations from different snapshots.
func kafkaAllHealthyInSnapshot(
	states []*kafkaQueueQualification,
) bool {
	for _, state := range states {
		if !state.healthy {
			return false
		}
	}

	return true
}

// kafkaQualificationFailure turns an observation error or window expiry into
// the terminal error. When the window (or its parent) ended, the error names
// the last observed state of every queue; otherwise the observation error is
// fatal on its own and is returned unchanged.
func (
	v kubectlAsyncQualificationVerifier,
) kafkaQualificationFailure(
	parent context.Context,
	windowCtx context.Context,
	window time.Duration,
	snapshots int,
	states []*kafkaQueueQualification,
	cause error,
) error {
	windowErr := windowCtx.Err()

	if windowErr == nil {
		return cause
	}

	scope := fmt.Sprintf(
		"Kafka async qualification window %s expired",
		window,
	)

	if parentErr := parent.Err(); parentErr != nil {
		scope = "Kafka async qualification canceled by parent context"
		windowErr = parentErr
	}

	diagnostics := kafkaQualificationDiagnostics(
		states,
	)

	if cause != nil {
		return fmt.Errorf(
			"%s after %d snapshot(s) during observation (%v); last state: %s: %w",
			scope,
			snapshots,
			cause,
			diagnostics,
			windowErr,
		)
	}

	return fmt.Errorf(
		"%s after %d snapshot(s) before queues settled; last state: %s: %w",
		scope,
		snapshots,
		diagnostics,
		windowErr,
	)
}

func kafkaQualificationDiagnostics(
	states []*kafkaQueueQualification,
) string {
	if len(states) == 0 {
		return "no Kafka queue observed"
	}

	parts := make(
		[]string,
		0,
		len(states),
	)

	for _, state := range states {
		status := state.reason

		if state.healthy {
			status = "healthy in last snapshot"
		} else if state.wasHealthy &&
			state.reason != kafkaNotReevaluatedReason {
			status += " (regressed after an earlier healthy snapshot)"
		}

		parts = append(
			parts,
			fmt.Sprintf(
				"queue %s group %s: %s",
				state.expectation.Queue,
				state.expectation.Consumer,
				status,
			),
		)
	}

	return strings.Join(parts, "; ")
}

func (
	v kubectlAsyncQualificationVerifier,
) kafkaCommandTimeoutValue() time.Duration {
	if v.kafkaCommandTimeout > 0 {
		return v.kafkaCommandTimeout
	}

	return defaultKafkaCommandTimeout
}

func (
	v kubectlAsyncQualificationVerifier,
) resolveKafkaPodBounded(
	ctx context.Context,
	namespace string,
	backingResource string,
) (string, error) {
	// each lookup is one bounded kubectl call; the wait for a usable broker
	// is bounded by the Kafka backing readiness window (backing_readiness.go)
	return v.waitForUsableBackingPod(
		ctx,
		"kafka",
		backingResource,
		func(waitCtx context.Context) (string, error) {
			commandCtx, cancel := context.WithTimeout(
				waitCtx,
				v.kafkaCommandTimeoutValue(),
			)
			defer cancel()

			return v.resolveKafkaPod(
				commandCtx,
				namespace,
				backingResource,
			)
		},
	)
}

// runKafkaCLI executes one Kafka CLI tool inside the broker pod under its own
// bounded context derived from ctx.
func (
	v kubectlAsyncQualificationVerifier,
) runKafkaCLI(
	ctx context.Context,
	namespace string,
	pod string,
	command ...string,
) (kubectlResult, error) {
	timeout := v.kafkaCommandTimeoutValue()

	commandCtx, cancel := context.WithTimeout(
		ctx,
		timeout,
	)
	defer cancel()

	args := append(
		[]string{
			"exec",
			"-n",
			namespace,
			pod,
			"--",
		},
		command...,
	)

	result, err := v.runner.Run(
		commandCtx,
		args...,
	)
	if err == nil {
		return result, nil
	}

	if ctx.Err() == nil &&
		commandCtx.Err() != nil {
		return kubectlResult{}, kafkaCommandDeadlineError{
			err: fmt.Errorf(
				"Kafka CLI %s exceeded per-command deadline %s: %w: %w",
				command[0],
				timeout,
				err,
				commandCtx.Err(),
			),
		}
	}

	// The tool's own output stays available to the caller, so a
	// non-zero exit that reports a transient cluster condition can be
	// classified (D6-PCR-02).
	return result, err
}

// errKafkaCommandDeadline marks a Kafka CLI execution that reached its own
// per-command deadline while its parent context was still live. It is a
// non-answer, not a Kafka verdict: callers with an attempt budget retry it
// (D6-PCR-02).
var errKafkaCommandDeadline = errors.New(
	"Kafka CLI per-command deadline exceeded",
)

type kafkaCommandDeadlineError struct {
	err error
}

func (e kafkaCommandDeadlineError) Error() string {
	return e.err.Error()
}

func (e kafkaCommandDeadlineError) Unwrap() error {
	return e.err
}

func (e kafkaCommandDeadlineError) Is(target error) bool {
	return target == errKafkaCommandDeadline
}

// observeKafkaSnapshot takes one staged snapshot of a broker and evaluates
// every queue expectation served by it against that snapshot alone. Each
// stage is one JVM invocation shared by all queues, and a later stage runs
// only when at least one queue has passed the earlier ones. Every queue
// starts the snapshot unhealthy and every predicate, including the DLQ
// invariant, is re-evaluated for every queue; no earlier result carries over.
func (
	v kubectlAsyncQualificationVerifier,
) observeKafkaSnapshot(
	ctx context.Context,
	namespace string,
	pod string,
	states []*kafkaQueueQualification,
) error {
	for _, state := range states {
		if state.healthy {
			state.wasHealthy = true
			state.reason = kafkaNotReevaluatedReason
		}

		state.healthy = false
	}

	topicsResult, err := v.runKafkaCLI(
		ctx,
		namespace,
		pod,
		"/opt/kafka/bin/kafka-topics.sh",
		"--bootstrap-server",
		"localhost:9092",
		"--list",
	)
	if err != nil {
		return fmt.Errorf(
			"list Kafka topics for queues %s: %w",
			kafkaQueueNames(states),
			err,
		)
	}

	topics, err := parseKafkaNameList(
		topicsResult.Stdout,
	)
	if err != nil {
		return fmt.Errorf(
			"parse Kafka topics for queues %s: %w",
			kafkaQueueNames(states),
			err,
		)
	}

	for _, state := range states {
		dlq := state.expectation.Queue + ".dlq"

		if _, present := topics[dlq]; present {
			// K6 qualification runs against a fresh ephemeral
			// Kafka workload. A healthy world must therefore
			// never have created its DLQ topic.
			return deadLetterError{
				message: fmt.Sprintf(
					"Kafka DLQ topic %s exists during healthy qualification",
					dlq,
				),
			}
		}
	}

	pending := make(
		[]*kafkaQueueQualification,
		0,
		len(states),
	)

	for _, state := range states {
		if _, present :=
			topics[state.expectation.Queue]; !present {
			state.reason = fmt.Sprintf(
				"Kafka topic %s is not present",
				state.expectation.Queue,
			)

			continue
		}

		pending = append(pending, state)
	}

	if len(pending) == 0 {
		return nil
	}

	groupsResult, err := v.runKafkaCLI(
		ctx,
		namespace,
		pod,
		"/opt/kafka/bin/kafka-consumer-groups.sh",
		"--bootstrap-server",
		"localhost:9092",
		"--list",
	)
	if err != nil {
		return fmt.Errorf(
			"list Kafka consumer groups for queues %s: %w",
			kafkaQueueNames(pending),
			err,
		)
	}

	groups, err := parseKafkaNameList(
		groupsResult.Stdout,
	)
	if err != nil {
		return fmt.Errorf(
			"parse Kafka consumer groups for queues %s: %w",
			kafkaQueueNames(pending),
			err,
		)
	}

	pending = kafkaFilterPending(
		pending,
		func(state *kafkaQueueQualification) string {
			if _, present :=
				groups[state.expectation.Consumer]; !present {
				return fmt.Sprintf(
					"Kafka consumer group %s is not present",
					state.expectation.Consumer,
				)
			}

			return ""
		},
	)

	if len(pending) == 0 {
		return nil
	}

	membersResult, err := v.runKafkaCLI(
		ctx,
		namespace,
		pod,
		"/opt/kafka/bin/kafka-consumer-groups.sh",
		"--bootstrap-server",
		"localhost:9092",
		"--describe",
		"--all-groups",
		"--members",
	)
	if err != nil {
		return fmt.Errorf(
			"inspect Kafka consumer group members for queues %s: %w",
			kafkaQueueNames(pending),
			err,
		)
	}

	memberRows, err := splitKafkaAllGroupsOutput(
		membersResult.Stdout,
		"CONSUMER-ID",
	)
	if err != nil {
		return fmt.Errorf(
			"parse Kafka consumer group members for queues %s: %w",
			kafkaQueueNames(pending),
			err,
		)
	}

	var memberErr error

	pending = kafkaFilterPending(
		pending,
		func(state *kafkaQueueQualification) string {
			if memberErr != nil {
				return state.reason
			}

			group := state.expectation.Consumer

			active, err := kafkaGroupHasActiveMember(
				[]byte(strings.Join(memberRows[group], "\n")),
				group,
			)
			if err != nil {
				memberErr = fmt.Errorf(
					"parse Kafka consumer group %s for queue %s: %w",
					group,
					state.expectation.Queue,
					err,
				)

				return state.reason
			}

			if !active {
				return fmt.Sprintf(
					"Kafka consumer group %s has no active member",
					group,
				)
			}

			return ""
		},
	)

	if memberErr != nil {
		return memberErr
	}

	if len(pending) == 0 {
		return nil
	}

	progressResult, err := v.runKafkaCLI(
		ctx,
		namespace,
		pod,
		"/opt/kafka/bin/kafka-consumer-groups.sh",
		"--bootstrap-server",
		"localhost:9092",
		"--describe",
		"--all-groups",
	)
	if err != nil {
		return fmt.Errorf(
			"inspect Kafka consumer progress for queues %s: %w",
			kafkaQueueNames(pending),
			err,
		)
	}

	progressRows, err := splitKafkaAllGroupsOutput(
		progressResult.Stdout,
		"TOPIC",
	)
	if err != nil {
		return fmt.Errorf(
			"parse Kafka consumer progress for queues %s: %w",
			kafkaQueueNames(pending),
			err,
		)
	}

	for _, state := range pending {
		reason, err := evaluateKafkaQueueProgress(
			progressRows[state.expectation.Consumer],
			state.expectation,
		)
		if err != nil {
			return err
		}

		if reason != "" {
			state.reason = reason
			continue
		}

		state.healthy = true
		state.reason = ""
	}

	return nil
}

func kafkaFilterPending(
	pending []*kafkaQueueQualification,
	notReady func(*kafkaQueueQualification) string,
) []*kafkaQueueQualification {
	next := pending[:0:0]

	for _, state := range pending {
		if reason := notReady(state); reason != "" {
			state.reason = reason
			continue
		}

		next = append(next, state)
	}

	return next
}

func evaluateKafkaQueueProgress(
	rows []string,
	expectation asyncExpectation,
) (string, error) {
	group := expectation.Consumer
	queue := expectation.Queue

	assigned := false

	for _, row := range rows {
		fields := strings.Fields(row)

		if len(fields) >= 2 &&
			fields[1] == queue {
			assigned = true
			break
		}
	}

	if !assigned {
		// The group exists and has an active member, but no
		// partition of this topic is assigned to it or committed
		// by it yet (for example mid-rebalance). Not converged.
		return fmt.Sprintf(
			"Kafka consumer group %s has no partition assignment or offset for queue %s",
			group,
			queue,
		), nil
	}

	progress, err := parseKafkaTrafficObservation(
		[]byte(strings.Join(rows, "\n")),
		group,
		queue,
	)
	if err != nil {
		return "", fmt.Errorf(
			"parse Kafka consumer progress for group %s queue %s: %w",
			group,
			queue,
			err,
		)
	}

	if !progress.Active {
		return fmt.Sprintf(
			"Kafka consumer group %s has no active consumer for queue %s",
			group,
			queue,
		), nil
	}

	if progress.CurrentOffset <= 0 {
		return fmt.Sprintf(
			"Kafka consumer group %s current offset=%d has not advanced for queue %s",
			group,
			progress.CurrentOffset,
			queue,
		), nil
	}

	if progress.Lag != 0 {
		return fmt.Sprintf(
			"Kafka consumer group %s lag=%d for queue %s",
			group,
			progress.Lag,
			queue,
		), nil
	}

	return "", nil
}

// splitKafkaAllGroupsOutput splits `kafka-consumer-groups.sh --describe
// --all-groups [--members]` stdout into data rows keyed by group. The tool
// prints one header block per group; informational group-state messages go
// to stderr in the pinned image but are tolerated on stdout. Any other
// message line (for example "Error: ...") fails closed.
func splitKafkaAllGroupsOutput(
	raw []byte,
	secondHeaderColumn string,
) (map[string][]string, error) {
	rows := make(
		map[string][]string,
	)

	for _, line := range strings.Split(
		string(raw),
		"\n",
	) {
		text := strings.TrimSpace(line)

		if text == "" {
			continue
		}

		if kafkaGroupStateNotice(text) {
			continue
		}

		if strings.HasPrefix(text, "Error") ||
			strings.HasPrefix(text, "Warning") ||
			strings.HasPrefix(text, "Consumer group") {
			return nil, fmt.Errorf(
				"unexpected Kafka consumer-group message %q",
				text,
			)
		}

		fields := strings.Fields(text)

		if fields[0] == "GROUP" {
			if len(fields) < 2 ||
				fields[1] != secondHeaderColumn {
				return nil, fmt.Errorf(
					"unexpected Kafka consumer-group header %q",
					text,
				)
			}

			continue
		}

		if len(fields) < 2 {
			return nil, fmt.Errorf(
				"Kafka consumer-group row %q has fewer than 2 fields",
				text,
			)
		}

		rows[fields[0]] = append(
			rows[fields[0]],
			text,
		)
	}

	return rows, nil
}

func kafkaGroupStateNotice(
	text string,
) bool {
	text = strings.TrimPrefix(text, "Warning: ")

	return strings.HasPrefix(text, "Consumer group '") &&
		(strings.HasSuffix(text, "' has no active members.") ||
			strings.HasSuffix(text, "' is rebalancing."))
}

func kafkaQueueNames(
	states []*kafkaQueueQualification,
) string {
	names := make(
		[]string,
		0,
		len(states),
	)

	for _, state := range states {
		names = append(
			names,
			state.expectation.Queue,
		)
	}

	return strings.Join(names, ",")
}
