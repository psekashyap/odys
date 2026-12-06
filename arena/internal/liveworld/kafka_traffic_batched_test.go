package liveworld

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// D6-PCR-01: post-activation Kafka traffic qualification takes one bounded
// snapshot per stage instead of per queue. G6 (Q=25) spent 31 minutes in
// 500 serialized in-broker CLI execs and exhausted the fixed 45-minute gate
// budget mid-observation; G13 (Q=30) was on the same course.
//
// These tests use only the verifier's pre-existing fields, so they run
// unchanged against the per-queue implementation (where the command-count
// and per-command-bound tests fail) and against the batched one.

type d6pcKafkaQueue struct {
	queue string
	group string
}

// d6pcKafkaFault scripts one broken queue in an otherwise healthy world.
type d6pcKafkaFault struct {
	missingTopic string
	missingGroup string
	stuckProduce string
	stuckConsume string
	divergingLag string
	inactive     string
	dlqQueue     string
	dlqFromEpoch int
	// lateQueue carries no record until epoch lateFromEpoch: a healthy
	// low-rate queue whose progress needs more than the fixed samples.
	lateQueue     string
	lateFromEpoch int
}

// d6pcKafkaWorld is a Kafka broker whose state advances with every ingress
// probe: epoch 0 is the pre-traffic baseline and epoch k is the state after
// the k-th sample's probe, so the per-queue and batched implementations,
// which both describe after the probe, observe identical offsets.
type d6pcKafkaWorld struct {
	mu sync.Mutex

	queues []d6pcKafkaQueue
	fault  d6pcKafkaFault
	epoch  int

	calls      [][]string
	kafkaExecs int
	// boundAtCall is the per-call deadline headroom of every Kafka exec;
	// a negative value means the call had no deadline.
	boundAtCall []time.Duration
}

func d6pcQueues(count int) []d6pcKafkaQueue {
	queues := make([]d6pcKafkaQueue, 0, count)

	for i := 1; i <= count; i++ {
		// Groups own up to three queues, as in G13 (30 queues, 18 groups).
		queues = append(queues, d6pcKafkaQueue{
			queue: fmt.Sprintf("queue-%03d", i),
			group: fmt.Sprintf("svc-%03d", 100+(i+2)/3),
		})
	}

	return queues
}

func (w *d6pcKafkaWorld) Probe(
	_ context.Context,
	_ string,
	_ string,
) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.epoch++

	return nil
}

func (w *d6pcKafkaWorld) offsets(
	queue string,
	epoch int,
) (current int64, logEnd int64) {
	logEnd = 10 + 7*int64(epoch)

	if queue == w.fault.stuckProduce {
		logEnd = 10
	}

	if queue == w.fault.lateQueue && epoch < w.fault.lateFromEpoch {
		logEnd = 10
	}

	lag := int64(0)

	if queue == w.fault.divergingLag {
		lag = int64(epoch * (epoch + 1) / 2)
	}

	current = logEnd - lag

	if queue == w.fault.stuckConsume {
		current = 10
	}

	return current, logEnd
}

func (w *d6pcKafkaWorld) renderGroup(
	out *strings.Builder,
	group string,
	epoch int,
) {
	if group == w.fault.missingGroup {
		return
	}

	out.WriteString(
		"\nGROUP           TOPIC           PARTITION  CURRENT-OFFSET  LOG-END-OFFSET  LAG             CONSUMER-ID                              HOST            CLIENT-ID\n",
	)

	for _, queue := range w.queues {
		if queue.group != group {
			continue
		}

		current, logEnd := w.offsets(queue.queue, epoch)

		consumer, host, client := "kgo-"+queue.queue, "/10.244.2.186", "kgo"

		if queue.queue == w.fault.inactive && epoch > 0 {
			consumer, host, client = "-", "-", "-"
		}

		out.WriteString(fmt.Sprintf(
			"%-15s %-15s %-10d %-15d %-15d %-15d %-40s %-15s %s\n",
			group,
			queue.queue,
			0,
			current,
			logEnd,
			logEnd-current,
			consumer,
			host,
			client,
		))
	}
}

func (w *d6pcKafkaWorld) groups() []string {
	seen := map[string]struct{}{}

	var groups []string

	for _, queue := range w.queues {
		if _, ok := seen[queue.group]; !ok {
			seen[queue.group] = struct{}{}
			groups = append(groups, queue.group)
		}
	}

	sort.Strings(groups)

	return groups
}

func (w *d6pcKafkaWorld) Run(
	ctx context.Context,
	args ...string,
) (kubectlResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.calls = append(w.calls, append([]string(nil), args...))
	joined := strings.Join(args, " ")

	if len(args) >= 2 && args[0] == "get" && args[1] == "pods" {
		return kubectlResult{Stdout: []byte(cp9KafkaPodJSON("mq-kafka-001-pod"))}, nil
	}

	if len(args) == 0 || args[0] != "exec" || !strings.Contains(joined, "/opt/kafka/bin/") {
		return kubectlResult{}, fmt.Errorf("unexpected D6-PCR-01 kubectl call: %v", args)
	}

	w.kafkaExecs++

	if deadline, ok := ctx.Deadline(); ok {
		w.boundAtCall = append(w.boundAtCall, time.Until(deadline))
	} else {
		w.boundAtCall = append(w.boundAtCall, -1)
	}

	var out strings.Builder

	switch {
	case strings.Contains(joined, "kafka-topics.sh") && strings.HasSuffix(joined, "--list"):
		out.WriteString("__consumer_offsets\n")

		for _, queue := range w.queues {
			if queue.queue != w.fault.missingTopic {
				out.WriteString(queue.queue + "\n")
			}
		}

		if w.fault.dlqQueue != "" && w.epoch >= w.fault.dlqFromEpoch {
			out.WriteString(w.fault.dlqQueue + ".dlq\n")
		}

	case strings.Contains(joined, "--describe --all-groups"):
		for _, group := range w.groups() {
			w.renderGroup(&out, group, w.epoch)
		}

	case strings.Contains(joined, "--describe --group "):
		group := args[len(args)-1]

		w.renderGroup(&out, group, w.epoch)

	default:
		return kubectlResult{}, fmt.Errorf("unexpected D6-PCR-01 Kafka command: %v", args)
	}

	return kubectlResult{Stdout: []byte(out.String())}, nil
}

func d6pcKafkaPrepared(queues []d6pcKafkaQueue) PreparedDeployment {
	prepared := day4ATrafficPreparedFixture()

	prepared.trafficIngress = []string{"svc-000"}
	prepared.trafficManifestBytes = []byte("d6pcr01-traffic")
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

func d6pcVerifyKafkaWorld(
	t *testing.T,
	world *d6pcKafkaWorld,
	sampleCount int,
) error {
	t.Helper()

	return kubectlTrafficQualificationVerifier{
		runner:       world,
		prober:       world,
		sampleCount:  sampleCount,
		pollInterval: time.Millisecond,
	}.Verify(
		context.Background(),
		d6pcKafkaPrepared(world.queues),
	)
}

// The production qualification (6 samples) must run the same bounded number
// of external Kafka executions at 1, 17 and 30 queues: per broker one
// baseline listing and describe, then per sample two listings and one
// describe.
func TestD6PCR01KafkaTrafficCommandCountIndependentOfQueueCount(t *testing.T) {
	const sampleCount = defaultTrafficQualificationSampleCount
	want := 2 + 3*sampleCount

	for _, queueCount := range []int{1, 17, 30} {
		world := &d6pcKafkaWorld{queues: d6pcQueues(queueCount)}

		if err := d6pcVerifyKafkaWorld(t, world, sampleCount); err != nil {
			t.Fatalf("healthy %d-queue Kafka world rejected: %v", queueCount, err)
		}

		if world.kafkaExecs != want {
			t.Fatalf(
				"%d queues ran %d external Kafka executions; want %d independent of queue count",
				queueCount, world.kafkaExecs, want,
			)
		}
	}
}

// Every external Kafka execution, topic listings included, must carry its
// own per-command deadline (30 s), not merely the parent's.
func TestD6PCR01KafkaTrafficEveryCommandHasPerCommandDeadline(t *testing.T) {
	world := &d6pcKafkaWorld{queues: d6pcQueues(3)}

	if err := d6pcVerifyKafkaWorld(t, world, 3); err != nil {
		t.Fatalf("healthy Kafka world rejected: %v", err)
	}

	for i, bound := range world.boundAtCall {
		call := strings.Join(world.calls[i+1], " ")

		if bound < 0 {
			t.Fatalf("Kafka execution %d has no deadline: %s", i, call)
		}

		if bound > defaultKafkaCommandTimeout+time.Second {
			t.Fatalf("Kafka execution %d deadline %s exceeds the per-command bound %s: %s",
				i, bound, defaultKafkaCommandTimeout, call)
		}
	}
}

// Every queue is still verified, and every scientific predicate still fails
// closed, at small and large queue counts. Each fault is placed on a queue
// in the middle of the world so earlier queues cannot mask it.
func TestD6PCR01KafkaTrafficVerdictsAtScale(t *testing.T) {
	for _, queueCount := range []int{1, 17, 30} {
		queues := d6pcQueues(queueCount)
		target := queues[len(queues)/2]

		cases := []struct {
			name  string
			fault d6pcKafkaFault
			want  string
		}{
			{"healthy", d6pcKafkaFault{}, ""},
			{"missing_topic", d6pcKafkaFault{missingTopic: target.queue}, "Kafka primary topic " + target.queue + " is missing"},
			{"missing_consumer_group", d6pcKafkaFault{missingGroup: target.group}, "has no rows for topic"},
			{"produce_not_progressing", d6pcKafkaFault{stuckProduce: target.queue}, "Kafka queue " + target.queue + " produced no progress"},
			{"consume_not_progressing", d6pcKafkaFault{stuckConsume: target.queue}, "Kafka queue " + target.queue + " consumed no progress"},
			{"lag_divergence", d6pcKafkaFault{divergingLag: target.queue}, "Kafka backlog sustained divergence"},
			{"inactive_consumer", d6pcKafkaFault{inactive: target.queue}, "has no active consumer for queue " + target.queue},
			{"dlq_before_traffic", d6pcKafkaFault{dlqQueue: target.queue}, "Kafka DLQ topic " + target.queue + ".dlq exists"},
			{"dlq_after_ingress", d6pcKafkaFault{dlqQueue: target.queue, dlqFromEpoch: 2}, "Kafka DLQ topic " + target.queue + ".dlq exists"},
		}

		for _, tc := range cases {
			t.Run(fmt.Sprintf("q%d/%s", queueCount, tc.name), func(t *testing.T) {
				world := &d6pcKafkaWorld{queues: queues, fault: tc.fault}

				err := d6pcVerifyKafkaWorld(t, world, 3)

				if tc.want == "" {
					if err != nil {
						t.Fatalf("healthy world rejected: %v", err)
					}

					return
				}

				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error=%v want substring %q", err, tc.want)
				}
			})
		}
	}
}
