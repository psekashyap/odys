package liveworld

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// CP9: Kafka async qualification runs under one provider-level window with
// shared per-poll snapshots instead of per-queue budgets that repeat the same
// JVM-backed discovery.

func cp9ObserveSingleKafkaQueue(
	verifier kubectlAsyncQualificationVerifier,
	ctx context.Context,
	namespace string,
	pod string,
	expectation asyncExpectation,
) (bool, string, error) {
	state := &kafkaQueueQualification{
		expectation: expectation,
		pod:         pod,
	}

	err := verifier.observeKafkaSnapshot(
		ctx,
		namespace,
		pod,
		[]*kafkaQueueQualification{state},
	)

	return state.healthy, state.reason, err
}

type cp9KafkaGroupState struct {
	// members lists active consumer IDs; empty means the group exists
	// but is Empty (header-only --members block).
	members []string

	// offsets maps topic -> "current logEnd consumerID" row values.
	offsets map[string]cp9KafkaOffsetRow
}

type cp9KafkaOffsetRow struct {
	current  string
	logEnd   int64
	consumer string
}

type cp9KafkaWorld struct {
	topics []string
	groups map[string]cp9KafkaGroupState
}

type cp9KafkaRunner struct {
	mu sync.Mutex

	// world returns the broker state seen by the given snapshot
	// (1-based, counted by topic listings).
	world func(snapshot int) cp9KafkaWorld

	// podWorld, when set, replaces world with broker-specific state
	// keyed by the exec target pod.
	podWorld func(pod string, snapshot int) cp9KafkaWorld

	errByKind map[string]error
	hangKind  string
	delayKind map[string]time.Duration
	pods      map[string]string
	counts    map[string]int
	calls     [][]string
	deadlines []time.Time
	// deadlineKinds[i] is the command kind of deadlines[i]
	deadlineKinds []string
	noDeadline    int
}

func (r *cp9KafkaRunner) Run(
	ctx context.Context,
	args ...string,
) (kubectlResult, error) {
	kind := cp9KafkaCommandKind(args)

	r.mu.Lock()

	if r.counts == nil {
		r.counts = make(map[string]int)
	}

	r.counts[kind]++
	r.calls = append(r.calls, append([]string(nil), args...))

	if deadline, ok := ctx.Deadline(); ok {
		r.deadlines = append(r.deadlines, deadline)
		r.deadlineKinds = append(r.deadlineKinds, kind)
	} else {
		r.noDeadline++
	}

	snapshot := r.counts["topics"]
	injected := r.errByKind[kind]
	hang := r.hangKind == kind
	delay := r.delayKind[kind]

	r.mu.Unlock()

	if hang {
		<-ctx.Done()

		return kubectlResult{}, fmt.Errorf(
			"kubectl command canceled: %w",
			ctx.Err(),
		)
	}

	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()

		select {
		case <-ctx.Done():
			return kubectlResult{}, fmt.Errorf(
				"kubectl command canceled: %w",
				ctx.Err(),
			)
		case <-timer.C:
		}
	}

	if injected != nil {
		return kubectlResult{}, injected
	}

	if kind == "pods" {
		backing := strings.TrimPrefix(args[5], "app.kubernetes.io/name=")

		pod := backing + "-pod"

		if named, ok := r.pods[backing]; ok {
			pod = named
		}

		return kubectlResult{
			Stdout: []byte(cp9KafkaPodJSON(pod)),
		}, nil
	}

	if kind == "broker" {
		return kubectlResult{}, nil
	}

	if snapshot == 0 {
		snapshot = 1
	}

	var world cp9KafkaWorld

	if r.podWorld != nil {
		world = r.podWorld(args[3], snapshot)
	} else {
		world = r.world(snapshot)
	}

	switch kind {
	case "topics":
		return kubectlResult{
			Stdout: []byte("\n" + strings.Join(world.topics, "\n") + "\n"),
		}, nil

	case "groups":
		names := make([]string, 0, len(world.groups))

		for _, name := range cp9SortedGroups(world) {
			names = append(names, name)
		}

		return kubectlResult{
			Stdout: []byte("\n" + strings.Join(names, "\n") + "\n"),
		}, nil

	case "members":
		return cp9RenderMembers(world), nil

	case "progress":
		return cp9RenderProgress(world), nil
	}

	return kubectlResult{}, fmt.Errorf(
		"unexpected CP9 kubectl call: %v",
		args,
	)
}

func (r *cp9KafkaRunner) count(kind string) int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.counts[kind]
}

func cp9KafkaCommandKind(args []string) string {
	joined := strings.Join(args, " ")

	switch {
	case len(args) >= 2 && args[0] == "get" && args[1] == "pods":
		return "pods"
	case strings.Contains(joined, "kafka-broker-api-versions.sh"):
		return "broker"
	case strings.Contains(joined, "kafka-topics.sh") &&
		strings.HasSuffix(joined, "--list"):
		return "topics"
	case strings.Contains(joined, "kafka-consumer-groups.sh") &&
		strings.HasSuffix(joined, "--list"):
		return "groups"
	case strings.Contains(joined, "--describe --all-groups --members"):
		return "members"
	case strings.Contains(joined, "--describe --all-groups"):
		return "progress"
	}

	return "other"
}

func cp9KafkaPodJSON(pod string) string {
	return `{"items":[{"metadata":{"name":"` + pod + `"},` +
		`"status":{"phase":"Running","containerStatuses":` +
		`[{"name":"kafka","ready":true}]}}]}`
}

func cp9SortedGroups(world cp9KafkaWorld) []string {
	names := make([]string, 0, len(world.groups))

	for name := range world.groups {
		names = append(names, name)
	}

	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}

	return names
}

// Rendering mirrors the pinned apache/kafka 4.3.1 CLI: one blank line and a
// padded header per group block, group-state notices on stderr.
func cp9RenderMembers(world cp9KafkaWorld) kubectlResult {
	var stdout, stderr strings.Builder

	for _, name := range cp9SortedGroups(world) {
		group := world.groups[name]

		stdout.WriteString(
			"\nGROUP           CONSUMER-ID                          HOST            CLIENT-ID       #PARTITIONS     \n",
		)

		if len(group.members) == 0 {
			stderr.WriteString(
				"\n\nConsumer group '" + name + "' has no active members.\n",
			)
		}

		for _, member := range group.members {
			stdout.WriteString(
				fmt.Sprintf(
					"%-15s %-36s %-15s %-15s %-15d \n",
					name,
					member,
					"/10.244.0.17",
					"kgo",
					1,
				),
			)
		}
	}

	return kubectlResult{
		Stdout: []byte(stdout.String()),
		Stderr: []byte(stderr.String()),
	}
}

func cp9RenderProgress(world cp9KafkaWorld) kubectlResult {
	var stdout strings.Builder

	for _, name := range cp9SortedGroups(world) {
		group := world.groups[name]

		if len(group.offsets) == 0 {
			continue
		}

		stdout.WriteString(
			"\nGROUP           TOPIC           PARTITION  CURRENT-OFFSET  LOG-END-OFFSET  LAG             CONSUMER-ID                          HOST            CLIENT-ID\n",
		)

		topics := make([]string, 0, len(group.offsets))

		for topic := range group.offsets {
			topics = append(topics, topic)
		}

		for i := 1; i < len(topics); i++ {
			for j := i; j > 0 && topics[j] < topics[j-1]; j-- {
				topics[j], topics[j-1] = topics[j-1], topics[j]
			}
		}

		for _, topic := range topics {
			row := group.offsets[topic]

			lag := "-"

			if row.current != "-" {
				current, _ := strconv.ParseInt(row.current, 10, 64)
				lag = strconv.FormatInt(row.logEnd-current, 10)
			}

			host, client := "/10.244.0.17", "kgo"

			if row.consumer == "-" {
				host, client = "-", "-"
			}

			stdout.WriteString(
				fmt.Sprintf(
					"%-15s %-15s %-10d %-15s %-15d %-15s %-36s %-15s %s\n",
					name,
					topic,
					0,
					row.current,
					row.logEnd,
					lag,
					row.consumer,
					host,
					client,
				),
			)
		}
	}

	return kubectlResult{
		Stdout: []byte(stdout.String()),
	}
}

type cp9Queue struct {
	queue string
	group string
}

func cp9Queues() []cp9Queue {
	return []cp9Queue{
		{queue: "queue-001", group: "svc-013"},
		{queue: "queue-002", group: "svc-014"},
		{queue: "queue-003", group: "svc-015"},
	}
}

func cp9Prepared(queues []cp9Queue) PreparedDeployment {
	prepared := day4ATrafficPreparedFixture()

	prepared.asyncExpectations = nil

	for _, queue := range queues {
		prepared.asyncExpectations = append(
			prepared.asyncExpectations,
			asyncExpectation{
				Provider:        "kafka",
				Queue:           queue.queue,
				Consumer:        queue.group,
				BackingResource: "mq-kafka-001",
			},
		)
	}

	return prepared
}

func cp9HealthyGroup(queue string) cp9KafkaGroupState {
	return cp9KafkaGroupState{
		members: []string{"kgo-" + queue},
		offsets: map[string]cp9KafkaOffsetRow{
			queue: {current: "3", logEnd: 3, consumer: "kgo-" + queue},
		},
	}
}

func cp9HealthyWorld(queues []cp9Queue) cp9KafkaWorld {
	world := cp9KafkaWorld{
		groups: make(map[string]cp9KafkaGroupState),
	}

	for _, queue := range queues {
		world.topics = append(world.topics, queue.queue)
		world.groups[queue.group] = cp9HealthyGroup(queue.queue)
	}

	world.topics = append(world.topics, "__consumer_offsets")

	return world
}

func cp9Verifier(
	runner kubectlRunner,
	window time.Duration,
) kubectlAsyncQualificationVerifier {
	return kubectlAsyncQualificationVerifier{
		runner:       runner,
		pollInterval: time.Millisecond,
		kafkaWindow:  window,
	}
}

func TestCP9ThreeKafkaQueuesShareOneSnapshot(t *testing.T) {
	queues := cp9Queues()

	runner := &cp9KafkaRunner{
		world: func(int) cp9KafkaWorld {
			return cp9HealthyWorld(queues)
		},
	}

	if err := cp9Verifier(runner, 5*time.Second).Verify(
		context.Background(),
		cp9Prepared(queues),
	); err != nil {
		t.Fatalf("healthy three-queue Kafka world rejected: %v", err)
	}

	for kind, want := range map[string]int{
		"pods":     1,
		"broker":   1,
		"topics":   1,
		"groups":   1,
		"members":  1,
		"progress": 1,
		"other":    0,
	} {
		if got := runner.count(kind); got != want {
			t.Fatalf(
				"three queues ran %q %d times; want %d (calls=%v)",
				kind, got, want, runner.calls,
			)
		}
	}

	for _, call := range runner.calls {
		joined := strings.Join(call, " ")

		if strings.Contains(joined, "--group") {
			t.Fatalf("per-group describe repeated discovery: %v", call)
		}
	}
}

// cp9Lagging makes a queue's group lag on its topic: a retryable,
// not-yet-healthy state.
func cp9Lagging(world cp9KafkaWorld, queue cp9Queue) {
	world.groups[queue.group] = cp9KafkaGroupState{
		members: []string{"kgo-" + queue.queue},
		offsets: map[string]cp9KafkaOffsetRow{
			queue.queue: {current: "1", logEnd: 3, consumer: "kgo-" + queue.queue},
		},
	}
}

// cp9Memberless makes a queue's group Empty: committed offsets, no member.
func cp9Memberless(world cp9KafkaWorld, queue cp9Queue) {
	world.groups[queue.group] = cp9KafkaGroupState{
		offsets: map[string]cp9KafkaOffsetRow{
			queue.queue: {current: "3", logEnd: 3, consumer: "-"},
		},
	}
}

func cp9RequireSharedDiscoveryPerSnapshot(
	t *testing.T,
	runner *cp9KafkaRunner,
	snapshots int,
) {
	t.Helper()

	for _, kind := range []string{"topics", "groups", "members", "progress"} {
		if got := runner.count(kind); got != snapshots {
			t.Fatalf(
				"%s ran %d times over %d snapshots; want one per snapshot (counts=%v)",
				kind, got, snapshots, runner.counts,
			)
		}
	}

	if got := runner.count("broker") + runner.count("pods"); got != 2 {
		t.Fatalf("broker/pod setup ran %d times; want once each per window", got)
	}

	runner.mu.Lock()
	defer runner.mu.Unlock()

	for _, call := range runner.calls {
		if strings.Contains(strings.Join(call, " "), "--group") {
			t.Fatalf("per-group describe introduced: %v", call)
		}
	}
}

func TestCP9AdmissionRequiresAllQueuesHealthyInOneSnapshot(t *testing.T) {
	queues := cp9Queues()
	a, b := queues[0], queues[1]

	runner := &cp9KafkaRunner{
		world: func(snapshot int) cp9KafkaWorld {
			world := cp9HealthyWorld(queues)

			switch snapshot {
			case 1:
				// A healthy, B lagging.
				cp9Lagging(world, b)
			case 2:
				// A lost its member, B healthy. Never
				// simultaneously healthy so far.
				cp9Memberless(world, a)
			}

			// Snapshot 3: every queue healthy at once.
			return world
		},
	}

	if err := cp9Verifier(runner, 5*time.Second).Verify(
		context.Background(),
		cp9Prepared(queues),
	); err != nil {
		t.Fatalf("coherent healthy snapshot rejected: %v", err)
	}

	// Admission happened on snapshot 3, the first in which A and B were
	// healthy together, not on snapshot 2.
	cp9RequireSharedDiscoveryPerSnapshot(t, runner, 3)
}

func TestCP9AlternatingQueueHealthNeverAdmitsAndFailsClosed(t *testing.T) {
	queues := cp9Queues()
	a, b := queues[0], queues[1]

	runner := &cp9KafkaRunner{
		world: func(snapshot int) cp9KafkaWorld {
			world := cp9HealthyWorld(queues)

			if snapshot%2 == 1 {
				cp9Lagging(world, b)
			} else {
				cp9Memberless(world, a)
			}

			return world
		},
	}

	err := cp9Verifier(runner, 80*time.Millisecond).Verify(
		context.Background(),
		cp9Prepared(queues),
	)

	cp9RequireWindowFailure(t, err, "regressed after an earlier healthy snapshot")

	if got := runner.count("topics"); got < 3 {
		t.Fatalf("alternation observed over %d snapshots; want at least 3", got)
	}
}

func TestCP9QueueRegressionAfterHealthySnapshotBlocksAdmission(t *testing.T) {
	queues := cp9Queues()
	a, b := queues[0], queues[1]

	cases := map[string]struct {
		regress func(world *cp9KafkaWorld)
		reason  string
	}{
		"member_lost": {
			regress: func(world *cp9KafkaWorld) { cp9Memberless(*world, a) },
			reason:  "Kafka consumer group svc-013 has no active member",
		},
		"lag_returns": {
			regress: func(world *cp9KafkaWorld) { cp9Lagging(*world, a) },
			reason:  "Kafka consumer group svc-013 lag=2 for queue queue-001",
		},
		"assignment_lost": {
			regress: func(world *cp9KafkaWorld) {
				world.groups[a.group] = cp9KafkaGroupState{
					members: []string{"kgo-queue-001"},
					offsets: map[string]cp9KafkaOffsetRow{
						"other-topic": {current: "1", logEnd: 1, consumer: "kgo-queue-001"},
					},
				}
			},
			reason: "Kafka consumer group svc-013 has no partition assignment or offset for queue queue-001",
		},
		"offset_unavailable": {
			regress: func(world *cp9KafkaWorld) {
				world.groups[a.group] = cp9KafkaGroupState{
					members: []string{"kgo-queue-001"},
					offsets: map[string]cp9KafkaOffsetRow{
						a.queue: {current: "-", logEnd: 0, consumer: "kgo-queue-001"},
					},
				}
			},
			reason: "Kafka consumer group svc-013 current offset=0 has not advanced for queue queue-001",
		},
		"group_disappears": {
			regress: func(world *cp9KafkaWorld) { delete(world.groups, a.group) },
			reason:  "Kafka consumer group svc-013 is not present",
		},
		"topic_disappears": {
			regress: func(world *cp9KafkaWorld) {
				world.topics = []string{"queue-002", "queue-003", "__consumer_offsets"}
			},
			reason: "Kafka topic queue-001 is not present",
		},
	}

	for name, tc := range cases {
		tc := tc

		t.Run(name, func(t *testing.T) {
			runner := &cp9KafkaRunner{
				world: func(snapshot int) cp9KafkaWorld {
					world := cp9HealthyWorld(queues)

					if snapshot == 1 {
						// A healthy; B keeps the provider pending.
						cp9Lagging(world, b)
					} else {
						// B healthy; A regressed and stays so.
						tc.regress(&world)
					}

					return world
				},
			}

			err := cp9Verifier(runner, 60*time.Millisecond).Verify(
				context.Background(),
				cp9Prepared(queues),
			)

			cp9RequireWindowFailure(
				t,
				err,
				"queue queue-001 group svc-013: "+tc.reason+
					" (regressed after an earlier healthy snapshot)",
				"queue queue-002 group svc-014: healthy in last snapshot",
			)
		})
	}
}

func TestCP9ConsumersConvergingAfterNotReadyQualifyWithinWindow(t *testing.T) {
	queues := cp9Queues()

	runner := &cp9KafkaRunner{
		world: func(snapshot int) cp9KafkaWorld {
			world := cp9HealthyWorld(queues)

			switch snapshot {
			case 1:
				// Consumers have not created their groups yet.
				world.groups = map[string]cp9KafkaGroupState{}
			case 2:
				// Groups exist but members are still joining.
				for name := range world.groups {
					world.groups[name] = cp9KafkaGroupState{}
				}
			case 3:
				// Members assigned; no record consumed yet.
				for _, queue := range queues {
					world.groups[queue.group] = cp9KafkaGroupState{
						members: []string{"kgo-" + queue.queue},
						offsets: map[string]cp9KafkaOffsetRow{
							queue.queue: {current: "-", logEnd: 0, consumer: "kgo-" + queue.queue},
						},
					}
				}
			}

			return world
		},
	}

	if err := cp9Verifier(runner, 5*time.Second).Verify(
		context.Background(),
		cp9Prepared(queues),
	); err != nil {
		t.Fatalf("converging Kafka consumers rejected: %v", err)
	}

	if got := runner.count("topics"); got != 4 {
		t.Fatalf("snapshots=%d want 4", got)
	}

	if got := runner.count("broker"); got != 1 {
		t.Fatalf("broker checks=%d want 1 per window", got)
	}

	if got := runner.count("pods"); got != 1 {
		t.Fatalf("pod resolutions=%d want 1 per window", got)
	}
}

func cp9RequireWindowFailure(
	t *testing.T,
	err error,
	wantReasons ...string,
) {
	t.Helper()

	if err == nil {
		t.Fatal("non-converging Kafka world qualified")
	}

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error=%v; want context deadline exceeded", err)
	}

	if !strings.Contains(err.Error(), "window") ||
		!strings.Contains(err.Error(), "last state") {
		t.Fatalf("error lacks window diagnostics: %v", err)
	}

	for _, reason := range wantReasons {
		if !strings.Contains(err.Error(), reason) {
			t.Fatalf("error=%v; want last-state reason %q", err, reason)
		}
	}
}

func TestCP9ConsumerGroupNeverConvergingFailsClosed(t *testing.T) {
	queues := cp9Queues()

	runner := &cp9KafkaRunner{
		world: func(int) cp9KafkaWorld {
			world := cp9HealthyWorld(queues)
			world.groups["svc-015"] = cp9KafkaGroupState{}

			return world
		},
	}

	err := cp9Verifier(runner, 60*time.Millisecond).Verify(
		context.Background(),
		cp9Prepared(queues),
	)

	cp9RequireWindowFailure(
		t,
		err,
		"queue queue-001 group svc-013: healthy in last snapshot",
		"queue queue-003 group svc-015: Kafka consumer group svc-015 has no active member",
	)
}

func TestCP9MissingTopicFailsQualification(t *testing.T) {
	queues := cp9Queues()

	runner := &cp9KafkaRunner{
		world: func(int) cp9KafkaWorld {
			world := cp9HealthyWorld(queues)
			world.topics = []string{"queue-001", "queue-003"}

			return world
		},
	}

	err := cp9Verifier(runner, 60*time.Millisecond).Verify(
		context.Background(),
		cp9Prepared(queues),
	)

	cp9RequireWindowFailure(
		t,
		err,
		"Kafka topic queue-002 is not present",
	)

	// With no topic present at all, no group discovery is attempted.
	empty := &cp9KafkaRunner{
		world: func(int) cp9KafkaWorld {
			return cp9KafkaWorld{topics: []string{"__consumer_offsets"}}
		},
	}

	err = cp9Verifier(empty, 30*time.Millisecond).Verify(
		context.Background(),
		cp9Prepared(queues),
	)

	cp9RequireWindowFailure(t, err, "Kafka topic queue-001 is not present")

	if empty.count("groups")+empty.count("members")+empty.count("progress") != 0 {
		t.Fatalf("group discovery ran without any topic: %v", empty.counts)
	}
}

func TestCP9MissingConsumerGroupFailsQualification(t *testing.T) {
	queues := cp9Queues()

	runner := &cp9KafkaRunner{
		world: func(int) cp9KafkaWorld {
			world := cp9HealthyWorld(queues)
			delete(world.groups, "svc-014")

			return world
		},
	}

	err := cp9Verifier(runner, 60*time.Millisecond).Verify(
		context.Background(),
		cp9Prepared(queues),
	)

	cp9RequireWindowFailure(
		t,
		err,
		"Kafka consumer group svc-014 is not present",
	)
}

func TestCP9GroupWithoutRequiredMemberOrAssignmentDoesNotQualify(t *testing.T) {
	queue := []cp9Queue{{queue: "queue-001", group: "svc-013"}}

	cases := map[string]struct {
		group  cp9KafkaGroupState
		reason string
	}{
		"empty_group_committed_offsets": {
			// Empty group: header-only --members block and
			// committed offsets with no consumer.
			group: cp9KafkaGroupState{
				offsets: map[string]cp9KafkaOffsetRow{
					"queue-001": {current: "3", logEnd: 3, consumer: "-"},
				},
			},
			reason: "has no active member",
		},
		"member_without_topic_assignment": {
			group: cp9KafkaGroupState{
				members: []string{"kgo-1"},
				offsets: map[string]cp9KafkaOffsetRow{
					"other-topic": {current: "1", logEnd: 1, consumer: "kgo-1"},
				},
			},
			reason: "no partition assignment or offset for queue queue-001",
		},
		"member_but_partition_unassigned": {
			group: cp9KafkaGroupState{
				members: []string{"kgo-1"},
				offsets: map[string]cp9KafkaOffsetRow{
					"queue-001": {current: "3", logEnd: 3, consumer: "-"},
				},
			},
			reason: "has no active consumer for queue queue-001",
		},
		"member_assigned_nothing_consumed": {
			group: cp9KafkaGroupState{
				members: []string{"kgo-1"},
				offsets: map[string]cp9KafkaOffsetRow{
					"queue-001": {current: "-", logEnd: 0, consumer: "kgo-1"},
				},
			},
			reason: "current offset=0 has not advanced",
		},
		"member_assigned_lagging": {
			group: cp9KafkaGroupState{
				members: []string{"kgo-1"},
				offsets: map[string]cp9KafkaOffsetRow{
					"queue-001": {current: "2", logEnd: 5, consumer: "kgo-1"},
				},
			},
			reason: "lag=3",
		},
	}

	for name, tc := range cases {
		tc := tc

		t.Run(name, func(t *testing.T) {
			runner := &cp9KafkaRunner{
				world: func(int) cp9KafkaWorld {
					world := cp9HealthyWorld(queue)
					world.groups["svc-013"] = tc.group

					return world
				},
			}

			err := cp9Verifier(runner, 30*time.Millisecond).Verify(
				context.Background(),
				cp9Prepared(queue),
			)

			cp9RequireWindowFailure(t, err, tc.reason)
		})
	}
}

func TestCP9KafkaCLIFailureIsSurfacedImmediately(t *testing.T) {
	queues := cp9Queues()

	for _, kind := range []string{"broker", "topics", "groups", "members", "progress"} {
		kind := kind

		t.Run(kind, func(t *testing.T) {
			injected := errors.New("kubectl command failed: exit status 1")

			runner := &cp9KafkaRunner{
				world: func(int) cp9KafkaWorld {
					return cp9HealthyWorld(queues)
				},
				errByKind: map[string]error{kind: injected},
			}

			started := time.Now()

			err := cp9Verifier(runner, 10*time.Second).Verify(
				context.Background(),
				cp9Prepared(queues),
			)

			if !errors.Is(err, injected) {
				t.Fatalf("error=%v; want injected CLI failure", err)
			}

			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("CLI failure misreported as deadline: %v", err)
			}

			if elapsed := time.Since(started); elapsed > 2*time.Second {
				t.Fatalf("CLI failure waited %s for the window", elapsed)
			}

			if runner.count("topics") > 1 {
				t.Fatalf("CLI failure was retried: %v", runner.counts)
			}
		})
	}

	t.Run("cli_error_text_on_stdout", func(t *testing.T) {
		runner := &cp9KafkaRunner{
			world: func(int) cp9KafkaWorld {
				return cp9HealthyWorld(queues)
			},
		}

		verifier := cp9Verifier(
			&cp9StdoutOverrideRunner{
				inner: runner,
				kind:  "progress",
				stdout: "\nError: Executing consumer group command failed due to " +
					"org.apache.kafka.common.errors.TimeoutException\n",
			},
			10*time.Second,
		)

		err := verifier.Verify(context.Background(), cp9Prepared(queues))

		if err == nil ||
			!strings.Contains(err.Error(), "unexpected Kafka consumer-group message") {
			t.Fatalf("stdout CLI error=%v; want fail-closed parse error", err)
		}
	})
}

type cp9StdoutOverrideRunner struct {
	inner  *cp9KafkaRunner
	kind   string
	stdout string
}

func (r *cp9StdoutOverrideRunner) Run(
	ctx context.Context,
	args ...string,
) (kubectlResult, error) {
	result, err := r.inner.Run(ctx, args...)

	if err == nil && cp9KafkaCommandKind(args) == r.kind {
		result.Stdout = []byte(r.stdout)
	}

	return result, err
}

func TestCP9HangingKafkaCommandIsBoundedByCommandContext(t *testing.T) {
	queues := cp9Queues()

	runner := &cp9KafkaRunner{
		world: func(int) cp9KafkaWorld {
			return cp9HealthyWorld(queues)
		},
		hangKind: "members",
	}

	verifier := cp9Verifier(runner, 10*time.Second)
	verifier.kafkaCommandTimeout = 40 * time.Millisecond

	started := time.Now()

	err := verifier.Verify(context.Background(), cp9Prepared(queues))

	elapsed := time.Since(started)

	if err == nil ||
		!errors.Is(err, context.DeadlineExceeded) ||
		!strings.Contains(err.Error(), "exceeded per-command deadline") {
		t.Fatalf("hanging command error=%v", err)
	}

	if elapsed > 2*time.Second {
		t.Fatalf("hanging command took %s; want command-deadline bound", elapsed)
	}
}

func TestCP9ProviderWindowBoundsTotalLatency(t *testing.T) {
	queues := cp9Queues()

	runner := &cp9KafkaRunner{
		world: func(int) cp9KafkaWorld {
			world := cp9HealthyWorld(queues)

			for name := range world.groups {
				world.groups[name] = cp9KafkaGroupState{}
			}

			return world
		},
		// Each CLI call is slow relative to the window, so the
		// window expires mid-command.
		delayKind: map[string]time.Duration{
			"topics":  15 * time.Millisecond,
			"groups":  15 * time.Millisecond,
			"members": 15 * time.Millisecond,
		},
	}

	window := 100 * time.Millisecond

	started := time.Now()

	err := cp9Verifier(runner, window).Verify(
		context.Background(),
		cp9Prepared(queues),
	)

	elapsed := time.Since(started)

	cp9RequireWindowFailure(t, err, "has no active member")

	// Three queues never converge. Per-queue windows would need at
	// least 3x the window; the provider window bounds the total.
	if elapsed >= 2*window {
		t.Fatalf(
			"three non-converging queues took %s; want one shared window of %s",
			elapsed,
			window,
		)
	}

	runner.mu.Lock()
	defer runner.mu.Unlock()

	if runner.noDeadline != 0 {
		t.Fatalf("%d Kafka commands ran without a deadline", runner.noDeadline)
	}

	limit := started.Add(window + 50*time.Millisecond)
	// the broker pod lookup runs before the provider window opens, under the
	// Kafka backing readiness window (backing_readiness.go): a broker that is
	// not yet usable is waited for, never judged by the convergence window
	lookupLimit := started.Add(backingReadinessWindow("kafka") + 50*time.Millisecond)

	for i, deadline := range runner.deadlines {
		if runner.deadlineKinds[i] == "pods" {
			if deadline.After(lookupLimit) {
				t.Fatalf("broker lookup deadline %s exceeds the backing readiness window ending by %s", deadline, lookupLimit)
			}

			continue
		}

		if deadline.After(limit) {
			t.Fatalf(
				"command deadline %s exceeds provider window ending by %s",
				deadline,
				limit,
			)
		}
	}
}

func TestCP9SnapshotPollingHonorsParentContext(t *testing.T) {
	queues := cp9Queues()

	runner := &cp9KafkaRunner{
		world: func(int) cp9KafkaWorld {
			world := cp9HealthyWorld(queues)
			world.groups = map[string]cp9KafkaGroupState{}

			return world
		},
	}

	parent, cancel := context.WithTimeout(
		context.Background(),
		40*time.Millisecond,
	)
	defer cancel()

	parentDeadline, _ := parent.Deadline()

	started := time.Now()

	err := cp9Verifier(runner, 10*time.Second).Verify(parent, cp9Prepared(queues))

	elapsed := time.Since(started)

	if err == nil ||
		!errors.Is(err, context.DeadlineExceeded) ||
		!strings.Contains(err.Error(), "canceled by parent context") ||
		!strings.Contains(err.Error(), "Kafka consumer group svc-013 is not present") {
		t.Fatalf("parent cancellation error=%v", err)
	}

	if elapsed > time.Second {
		t.Fatalf("parent cancellation took %s", elapsed)
	}

	runner.mu.Lock()
	defer runner.mu.Unlock()

	for _, deadline := range runner.deadlines {
		if deadline.After(parentDeadline) {
			t.Fatalf(
				"command deadline %s exceeds parent deadline %s",
				deadline,
				parentDeadline,
			)
		}
	}
}

func TestCP9KafkaDLQAppearingAfterHealthySnapshotFailsClosed(t *testing.T) {
	queues := cp9Queues()

	runner := &cp9KafkaRunner{
		world: func(snapshot int) cp9KafkaWorld {
			world := cp9HealthyWorld(queues)

			if snapshot == 1 {
				world.groups["svc-015"] = cp9KafkaGroupState{}
			} else {
				world.topics = append(world.topics, "queue-001.dlq")
			}

			return world
		},
	}

	err := cp9Verifier(runner, 5*time.Second).Verify(
		context.Background(),
		cp9Prepared(queues),
	)

	if err == nil ||
		!strings.Contains(err.Error(), "DLQ topic queue-001.dlq exists") {
		t.Fatalf("previously healthy queue DLQ error=%v", err)
	}

	// The DLQ is a fatal invariant, not a convergence state: it fails on
	// the snapshot that observes it instead of waiting for the window.
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("DLQ failure waited for the window: %v", err)
	}

	if got := runner.count("topics"); got != 2 {
		t.Fatalf("snapshots=%d want 2 (healthy queue-001, then DLQ)", got)
	}
}

func TestCP9ParsesPinnedKafkaCLIAllGroupsOutput(t *testing.T) {
	// Captured from apache/kafka 4.3.1 (the pinned image digest
	// 77e3df90...) with an isolated local broker. Group-state notices
	// were written to stderr, not stdout.
	members := "\n" +
		"GROUP           CONSUMER-ID                                           HOST            CLIENT-ID        #PARTITIONS     \n" +
		"svc-011         console-consumer-855ea2a5-43bc-4914-9857-f4656f979beb /127.0.0.1      console-consumer 1               \n" +
		"\n" +
		"GROUP           CONSUMER-ID                                           HOST            CLIENT-ID        #PARTITIONS     \n" +
		"svc-012         console-consumer-eda494ec-60e8-41d7-9183-8887197d9628 /127.0.0.1      console-consumer 1               \n" +
		"\n" +
		"GROUP           CONSUMER-ID     HOST            CLIENT-ID       #PARTITIONS     \n"

	progress := "\n" +
		"GROUP           TOPIC           PARTITION  CURRENT-OFFSET  LOG-END-OFFSET  LAG             CONSUMER-ID                                           HOST            CLIENT-ID\n" +
		"svc-011         queue-001       0          1               1               0               console-consumer-855ea2a5-43bc-4914-9857-f4656f979beb /127.0.0.1      console-consumer\n" +
		"\n" +
		"GROUP           TOPIC           PARTITION  CURRENT-OFFSET  LOG-END-OFFSET  LAG             CONSUMER-ID                                           HOST            CLIENT-ID\n" +
		"svc-012         queue-002       0          1               1               0               console-consumer-eda494ec-60e8-41d7-9183-8887197d9628 /127.0.0.1      console-consumer\n" +
		"\n" +
		"GROUP           TOPIC           PARTITION  CURRENT-OFFSET  LOG-END-OFFSET  LAG             CONSUMER-ID     HOST            CLIENT-ID\n" +
		"svc-013         queue-003       0          1               1               0               -               -               -\n"

	memberRows, err := splitKafkaAllGroupsOutput([]byte(members), "CONSUMER-ID")
	if err != nil {
		t.Fatalf("parse pinned --members output: %v", err)
	}

	progressRows, err := splitKafkaAllGroupsOutput([]byte(progress), "TOPIC")
	if err != nil {
		t.Fatalf("parse pinned offsets output: %v", err)
	}

	for group, wantActive := range map[string]bool{
		"svc-011": true,
		"svc-012": true,
		"svc-013": false,
	} {
		active, err := kafkaGroupHasActiveMember(
			[]byte(strings.Join(memberRows[group], "\n")),
			group,
		)
		if err != nil {
			t.Fatalf("member rows for %s: %v", group, err)
		}

		if active != wantActive {
			t.Fatalf("group %s active=%v want %v", group, active, wantActive)
		}
	}

	for _, tc := range []struct {
		queue, group, reason string
	}{
		{queue: "queue-001", group: "svc-011"},
		{queue: "queue-002", group: "svc-012"},
		{queue: "queue-003", group: "svc-013", reason: "has no active consumer"},
	} {
		reason, err := evaluateKafkaQueueProgress(
			progressRows[tc.group],
			asyncExpectation{Provider: "kafka", Queue: tc.queue, Consumer: tc.group, BackingResource: "b"},
		)
		if err != nil {
			t.Fatalf("progress %s: %v", tc.queue, err)
		}

		if (tc.reason == "" && reason != "") ||
			(tc.reason != "" && !strings.Contains(reason, tc.reason)) {
			t.Fatalf("progress %s reason=%q want %q", tc.queue, reason, tc.reason)
		}
	}

	// No groups at all: the pinned CLI prints nothing on stdout.
	rows, err := splitKafkaAllGroupsOutput([]byte("\n"), "TOPIC")
	if err != nil || len(rows) != 0 {
		t.Fatalf("empty output rows=%v err=%v", rows, err)
	}

	// Group-state notices are tolerated if a runner merges stderr.
	if _, err := splitKafkaAllGroupsOutput(
		[]byte("\nConsumer group 'svc-013' has no active members.\n"+
			"\nWarning: Consumer group 'svc-014' is rebalancing.\n"),
		"TOPIC",
	); err != nil {
		t.Fatalf("group-state notice rejected: %v", err)
	}

	for _, bad := range []string{
		"Error: Executing consumer group command failed due to x\n",
		"Consumer group 'svc-013' does not exist.\n",
		"GROUP TOPIC PARTITION\nGROUP CONSUMER-ID HOST\n",
		"svc-013\n",
	} {
		if _, err := splitKafkaAllGroupsOutput([]byte(bad), "TOPIC"); err == nil {
			t.Fatalf("malformed all-groups output accepted: %q", bad)
		}
	}
}

func TestCP9NoSeedServiceOrQueueSpecialCasing(t *testing.T) {
	source, err := os.ReadFile("kafka_qualification.go")
	if err != nil {
		t.Fatal(err)
	}

	for _, forbidden := range []string{"svc-0", "queue-0", "161", "seed"} {
		if strings.Contains(string(source), forbidden) {
			t.Fatalf("kafka_qualification.go contains special case %q", forbidden)
		}
	}

	// Arbitrary queue/group names and a second broker qualify
	// through the same generic path.
	queues := []cp9Queue{
		{queue: "orders", group: "billing-consumer"},
		{queue: "audit.events", group: "ledger"},
	}

	prepared := cp9Prepared(queues)
	prepared.asyncExpectations[1].BackingResource = "mq-kafka-002"

	// Each broker holds only its own queue, so a verifier that read one
	// broker's state for the other's expectation would fail.
	perBroker := map[string]cp9KafkaWorld{
		"mq-kafka-001-pod": cp9HealthyWorld(queues[:1]),
		"mq-kafka-002-pod": cp9HealthyWorld(queues[1:]),
	}

	runner := &cp9KafkaRunner{
		podWorld: func(pod string, _ int) cp9KafkaWorld {
			return perBroker[pod]
		},
	}

	if err := cp9Verifier(runner, 5*time.Second).Verify(
		context.Background(),
		prepared,
	); err != nil {
		t.Fatalf("generic Kafka names rejected: %v", err)
	}

	// Broker 1 serving both queues must not satisfy the expectation
	// that belongs to broker 2.
	crossed := &cp9KafkaRunner{
		podWorld: func(pod string, _ int) cp9KafkaWorld {
			if pod == "mq-kafka-001-pod" {
				return cp9HealthyWorld(queues)
			}

			return cp9KafkaWorld{topics: []string{"__consumer_offsets"}}
		},
	}

	err = cp9Verifier(crossed, 30*time.Millisecond).Verify(
		context.Background(),
		prepared,
	)

	cp9RequireWindowFailure(t, err, "queue audit.events group ledger: Kafka topic audit.events is not present")

	if got := runner.count("broker"); got != 2 {
		t.Fatalf("broker checks=%d want one per backing broker", got)
	}

	if got := runner.count("topics"); got != 2 {
		t.Fatalf("topic listings=%d want one per broker snapshot", got)
	}
}

func TestCP9KafkaDefaultsAreBoundedAndRedisRabbitBudgetUnchanged(t *testing.T) {
	if defaultAsyncQualificationTimeout != 10*time.Second {
		t.Fatalf("Redis/RabbitMQ per-expectation timeout changed: %s", defaultAsyncQualificationTimeout)
	}

	if defaultAsyncQualificationPollInterval != 100*time.Millisecond {
		t.Fatalf("Redis/RabbitMQ poll interval changed: %s", defaultAsyncQualificationPollInterval)
	}

	if defaultKafkaQualificationWindow <= 0 ||
		defaultKafkaQualificationWindow > 3*time.Minute {
		t.Fatalf("Kafka window %s is not a bounded sub-3-minute window", defaultKafkaQualificationWindow)
	}

	if defaultKafkaCommandTimeout <= 0 ||
		defaultKafkaCommandTimeout >= defaultKafkaQualificationWindow {
		t.Fatalf("Kafka command timeout %s must be positive and below the window", defaultKafkaCommandTimeout)
	}

	if defaultKafkaQualificationPollInterval <= 0 ||
		defaultKafkaQualificationPollInterval > 5*time.Second {
		t.Fatalf("Kafka poll interval %s is not a short backoff", defaultKafkaQualificationPollInterval)
	}
}

func TestCP9RedisExpectationBudgetIgnoresKafkaWindow(t *testing.T) {
	prepared := day4ATrafficPreparedFixture()

	prepared.asyncExpectations = []asyncExpectation{
		{Queue: "queue-001", Consumer: "svc-017", BackingResource: "ds-002"},
	}

	// Redis group never settles (lag stays nonzero).
	runner := &cp9RedisNeverSettlesRunner{}

	started := time.Now()

	err := (kubectlAsyncQualificationVerifier{
		runner:       runner,
		timeout:      40 * time.Millisecond,
		pollInterval: time.Millisecond,
		kafkaWindow:  10 * time.Second,
		// the settle window (consumerSettleWindow) at its test scale
		backingWindow: 40 * time.Millisecond,
	}).Verify(context.Background(), prepared)

	elapsed := time.Since(started)

	if err == nil ||
		!strings.Contains(err.Error(), "did not settle before async qualification deadline") ||
		!errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Redis timeout error=%v", err)
	}

	if elapsed > time.Second {
		t.Fatalf("Redis expectation used Kafka window: %s", elapsed)
	}

	if strings.Contains(strings.Join(runner.flat(), " "), "kafka") {
		t.Fatal("Redis qualification invoked Kafka tooling")
	}
}

type cp9RedisNeverSettlesRunner struct {
	mu    sync.Mutex
	calls [][]string
}

func (r *cp9RedisNeverSettlesRunner) flat() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	var out []string

	for _, call := range r.calls {
		out = append(out, call...)
	}

	return out
}

func (r *cp9RedisNeverSettlesRunner) Run(
	ctx context.Context,
	args ...string,
) (kubectlResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, append([]string(nil), args...))
	r.mu.Unlock()

	joined := strings.Join(args, " ")

	switch {
	case strings.HasPrefix(joined, "get pods"):
		return kubectlResult{Stdout: []byte(
			`{"items":[{"metadata":{"name":"ds-002-pod"},"status":{"phase":"Running",` +
				`"containerStatuses":[{"name":"redis","ready":true}]}}]}`,
		)}, nil
	case strings.Contains(joined, "XINFO GROUPS"):
		return kubectlResult{Stdout: []byte(
			day4ARedisGroupOutput("svc-017", 0, "1789768967586-0", 1, 4),
		)}, nil
	case strings.Contains(joined, "XLEN"):
		return kubectlResult{Stdout: []byte("0\n")}, nil
	}

	return kubectlResult{}, fmt.Errorf("unexpected Redis call: %v", args)
}

func TestCP9RabbitMQExpectationBudgetIgnoresKafkaWindow(t *testing.T) {
	prepared := day4ATrafficPreparedFixture()

	prepared.asyncExpectations = []asyncExpectation{
		{Provider: "rabbitmq", Queue: "queue-001", Consumer: "svc-017", BackingResource: "mq-rabbit-001"},
	}

	runner := &cp9RabbitNoConsumerRunner{}

	started := time.Now()

	err := (kubectlAsyncQualificationVerifier{
		runner:       runner,
		timeout:      40 * time.Millisecond,
		pollInterval: time.Millisecond,
		kafkaWindow:  10 * time.Second,
		// the settle window (consumerSettleWindow) at its test scale
		backingWindow: 40 * time.Millisecond,
	}).Verify(context.Background(), prepared)

	elapsed := time.Since(started)

	if err == nil ||
		!strings.Contains(err.Error(), "did not settle before RabbitMQ qualification deadline") ||
		!strings.Contains(err.Error(), "queue has no consumers") ||
		!errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RabbitMQ timeout error=%v", err)
	}

	if elapsed > time.Second {
		t.Fatalf("RabbitMQ expectation used Kafka window: %s", elapsed)
	}
}

type cp9RabbitNoConsumerRunner struct{}

func (cp9RabbitNoConsumerRunner) Run(
	_ context.Context,
	args ...string,
) (kubectlResult, error) {
	joined := strings.Join(args, " ")

	switch {
	case strings.HasPrefix(joined, "get pods"):
		return kubectlResult{Stdout: []byte(
			`{"items":[{"metadata":{"name":"mq-rabbit-001-pod"},"status":{"phase":"Running",` +
				`"containerStatuses":[{"name":"rabbitmq","ready":true}]}}]}`,
		)}, nil
	case strings.Contains(joined, "rabbitmq-diagnostics"):
		return kubectlResult{}, nil
	case strings.Contains(joined, "list_queues"):
		return kubectlResult{Stdout: []byte("queue-001\t0\t0\t0\n")}, nil
	}

	return kubectlResult{}, fmt.Errorf("unexpected RabbitMQ call: %v", args)
}

func TestCP9CommandContextCancellationKillsKubectlSubprocess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process semantics required")
	}

	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	fake := filepath.Join(dir, "kubectl")

	script := "#!/bin/sh\necho $$ > " + pidFile + "\nexec sleep 30\n"

	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	verifier := kubectlAsyncQualificationVerifier{
		runner:              execKubectlRunner{binary: fake},
		kafkaCommandTimeout: 150 * time.Millisecond,
	}

	started := time.Now()

	_, err := verifier.runKafkaCLI(
		context.Background(),
		"arena-cp9",
		"mq-kafka-001-pod",
		"/opt/kafka/bin/kafka-topics.sh",
		"--bootstrap-server",
		"localhost:9092",
		"--list",
	)

	if err == nil ||
		!errors.Is(err, context.DeadlineExceeded) ||
		!strings.Contains(err.Error(), "exceeded per-command deadline") {
		t.Fatalf("hung kubectl error=%v", err)
	}

	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("hung kubectl returned after %s", elapsed)
	}

	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("fake kubectl never started: %v", err)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}

	// exec.CommandContext killed and reaped the process before Run
	// returned, so signal 0 must find no such process.
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		_ = syscall.Kill(pid, syscall.SIGKILL)

		t.Fatalf("kubectl subprocess %d survived cancellation: kill(0)=%v", pid, err)
	}
}

func TestCP9KafkaQualificationLeavesNoGoroutines(t *testing.T) {
	queues := cp9Queues()

	settle := func() int {
		runtime.GC()

		return runtime.NumGoroutine()
	}

	before := settle()

	for i := 0; i < 5; i++ {
		runner := &cp9KafkaRunner{
			world: func(int) cp9KafkaWorld {
				return cp9HealthyWorld(queues)
			},
			hangKind: "progress",
		}

		verifier := cp9Verifier(runner, 30*time.Millisecond)
		verifier.kafkaCommandTimeout = 10 * time.Millisecond

		_ = verifier.Verify(context.Background(), cp9Prepared(queues))
	}

	deadline := time.Now().Add(2 * time.Second)

	after := settle()

	for after > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		after = settle()
	}

	if after > before {
		t.Fatalf("goroutines before=%d after=%d", before, after)
	}
}
