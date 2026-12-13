package liveworld

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Batched snapshot, feasibility and progress-evidence tests.

func d6pcExpectations(queueCount int, rate float64) []asyncExpectation {
	var expectations []asyncExpectation

	for _, queue := range d6pcQueues(queueCount) {
		expectations = append(expectations, asyncExpectation{
			Provider:        "kafka",
			Queue:           queue.queue,
			Consumer:        queue.group,
			BackingResource: "mq-kafka-001",
			Noise:           queueNoiseModel{ArrivalPerSecond: rate},
		})
	}

	return expectations
}

func TestD6PCR01QualificationPlanIsQueueCountIndependentAndFeasible(t *testing.T) {
	if got := kafkaTrafficQualificationCommands(1, defaultTrafficQualificationSampleCount); got != 20 {
		t.Fatalf("one broker plans %d Kafka executions; want 20", got)
	}

	// Every Kafka world of the earlier live campaign (2..30 queues, slowest modelled
	// queue 0.05 records/s in G13) must stay feasible.
	for _, queueCount := range []int{1, 17, 30} {
		for _, rate := range []float64{0, 0.05, 0.5, 4} {
			if err := checkKafkaTrafficQualificationFeasible(
				d6pcExpectations(queueCount, rate),
				defaultTrafficQualificationSampleCount,
				defaultTrafficQualificationPollInterval,
			); err != nil {
				t.Fatalf("%d queues at %.2f records/s refused: %v", queueCount, rate, err)
			}
		}
	}

	if err := checkKafkaTrafficQualificationFeasible(
		[]asyncExpectation{{Provider: "rabbitmq", Queue: "queue-001", Consumer: "svc-001", BackingResource: "mq-rabbit-001"}},
		defaultTrafficQualificationSampleCount,
		defaultTrafficQualificationPollInterval,
	); err != nil {
		t.Fatalf("a non-Kafka world was judged by the Kafka budget: %v", err)
	}
}

func TestD6PCR01InfeasibleKafkaQualificationIsRefused(t *testing.T) {
	brokers := d6pcExpectations(3, 1)
	for i := range brokers {
		brokers[i].BackingResource = brokers[i].Queue + "-broker"
	}

	slow := d6pcExpectations(17, 1)
	slow[8].Noise.ArrivalPerSecond = 0.04

	for name, expectations := range map[string][]asyncExpectation{
		"too_many_brokers": brokers,
		"queue_too_slow":   slow,
	} {
		err := checkKafkaTrafficQualificationFeasible(
			expectations,
			defaultTrafficQualificationSampleCount,
			defaultTrafficQualificationPollInterval,
		)
		if !errors.Is(err, ErrKafkaTrafficQualificationInfeasible) {
			t.Fatalf("%s: error=%v want ErrKafkaTrafficQualificationInfeasible", name, err)
		}
	}

	// The running qualification applies the same check before any
	// Kafka command.
	world := &d6pcKafkaWorld{queues: d6pcQueues(17)}
	prepared := d6pcKafkaPrepared(world.queues)
	prepared.asyncExpectations[8].Noise.ArrivalPerSecond = 0.04

	err := kubectlTrafficQualificationVerifier{
		runner: world, prober: world, sampleCount: defaultTrafficQualificationSampleCount, pollInterval: time.Millisecond,
	}.Verify(context.Background(), prepared)

	if !errors.Is(err, ErrKafkaTrafficQualificationInfeasible) || world.kafkaExecs != 0 {
		t.Fatalf("error=%v kafkaExecs=%d; want refusal before any Kafka command", err, world.kafkaExecs)
	}
}

// d6pcHangRunner hangs the Kafka commands whose kind is listed until their
// context ends, and delegates everything else to the world.
type d6pcHangRunner struct {
	world *d6pcKafkaWorld
	hang  func(kind string) bool

	mu     sync.Mutex
	counts map[string]int
}

func d6pcCommandKind(args []string) string {
	joined := strings.Join(args, " ")

	switch {
	case strings.Contains(joined, "kafka-topics.sh"):
		return "topics"
	case strings.Contains(joined, "kafka-consumer-groups.sh"):
		return "describe"
	}

	return "other"
}

func (r *d6pcHangRunner) Run(ctx context.Context, args ...string) (kubectlResult, error) {
	kind := d6pcCommandKind(args)

	r.mu.Lock()
	if r.counts == nil {
		r.counts = map[string]int{}
	}
	r.counts[kind]++
	r.mu.Unlock()

	if kind != "other" && r.hang(kind) {
		<-ctx.Done()

		return kubectlResult{}, ctx.Err()
	}

	return r.world.Run(ctx, args...)
}

// A hung topic listing ends at its own per-command deadline, is retried
// within the attempt budget, and then fails with a bounded error.
func TestD6PCR01HungTopicListingTerminatesBounded(t *testing.T) {
	world := &d6pcKafkaWorld{queues: d6pcQueues(17)}
	runner := &d6pcHangRunner{world: world, hang: func(kind string) bool { return kind == "topics" }}

	started := time.Now()

	err := kubectlTrafficQualificationVerifier{
		runner: runner, prober: world, sampleCount: 3, pollInterval: time.Millisecond,
		kafkaCommandTimeout: 30 * time.Millisecond, kafkaBackoff: time.Millisecond,
	}.Verify(context.Background(), d6pcKafkaPrepared(world.queues))

	if err == nil {
		t.Fatal("a world whose topic listing never answers was qualified")
	}

	for _, want := range []string{"list Kafka topics", "exceeded per-command deadline", "after 3 attempts"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error=%q lacks %q", err, want)
		}
	}

	if runner.counts["topics"] != kafkaTrafficDescribeAttempts {
		t.Fatalf("topic listings=%d want %d", runner.counts["topics"], kafkaTrafficDescribeAttempts)
	}

	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("hung topic listing took %s to fail", elapsed)
	}
}

// The whole post-activation qualification is bounded by its declared
// budget and fails closed when the budget is spent.
func TestD6PCR01QualificationBudgetFailsClosed(t *testing.T) {
	world := &d6pcKafkaWorld{queues: d6pcQueues(3)}
	runner := &d6pcHangRunner{world: world, hang: func(kind string) bool { return kind == "describe" }}

	err := kubectlTrafficQualificationVerifier{
		runner: runner, prober: world, sampleCount: 3, pollInterval: time.Millisecond,
		kafkaCommandTimeout: 5 * time.Second, kafkaBudget: 100 * time.Millisecond,
	}.Verify(context.Background(), d6pcKafkaPrepared(world.queues))

	if err == nil || !strings.Contains(err.Error(), "exceeded its declared budget 100ms") {
		t.Fatalf("error=%v want declared-budget failure", err)
	}
}

type d6pcFixtureQueues struct {
	Queues []struct {
		Queue    string `json:"queue"`
		Consumer string `json:"consumer"`
	} `json:"queues"`
}

func d6pcLoadFixtureExpectations(t *testing.T, name string) []asyncExpectation {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join("testdata", "kafka-consumer-groups", name))
	if err != nil {
		t.Fatal(err)
	}

	var fixture d6pcFixtureQueues
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}

	var expectations []asyncExpectation

	for _, queue := range fixture.Queues {
		expectations = append(expectations, asyncExpectation{
			Provider: "kafka", Queue: queue.Queue, Consumer: queue.Consumer, BackingResource: "mq-kafka-001",
		})
	}

	return expectations
}

func d6pcLoadFixture(t *testing.T, name string) []byte {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join("testdata", "kafka-consumer-groups", name))
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

// d6pcPerGroupDescribe is what `--describe --group <group>` prints for one
// group: its header block and rows, cut from an --all-groups snapshot.
func d6pcPerGroupDescribe(all []byte, group string) []byte {
	var out strings.Builder

	for _, line := range strings.Split(string(all), "\n") {
		fields := strings.Fields(line)

		if len(fields) > 0 && (fields[0] == "GROUP" || fields[0] == group) {
			out.WriteString(line + "\n")
		}
	}

	return []byte(out.String())
}

// Preserved live evidence (apache/kafka 4.3.1 `--describe --all-groups`
// stdout from the G13 and G6 samplers): the batched snapshot parse must
// yield, for every queue, exactly what the per-group parse of the same
// group's describe yields.
func TestD6PCR01BatchedParseMatchesPerGroupParseOnLiveEvidence(t *testing.T) {
	for _, tc := range []struct {
		expectations string
		snapshot     string
		queues       int
	}{
		{"seed-435852-expectations.json", "seed-435852-describe-all-groups-0005.txt", 30},
		{"seed-435852-expectations.json", "seed-435852-describe-all-groups-0017.txt", 30},
		{"seed-167591-expectations.json", "seed-167591-describe-all-groups-0125.txt", 25},
	} {
		expectations := d6pcLoadFixtureExpectations(t, tc.expectations)
		snapshot := d6pcLoadFixture(t, tc.snapshot)

		if len(expectations) != tc.queues {
			t.Fatalf("%s: %d queues want %d", tc.expectations, len(expectations), tc.queues)
		}

		rows, err := splitKafkaTrafficGroups(snapshot)
		if err != nil {
			t.Fatalf("%s: batched split failed: %v", tc.snapshot, err)
		}

		for _, expectation := range expectations {
			perGroup, err := parseKafkaTrafficObservation(
				d6pcPerGroupDescribe(snapshot, expectation.Consumer),
				expectation.Consumer,
				expectation.Queue,
			)
			if err != nil {
				t.Fatalf("%s %s: per-group parse failed: %v", tc.snapshot, expectation.Queue, err)
			}

			batched, err := observeKafkaTrafficQueue(rows, expectation)
			if err != nil {
				t.Fatalf("%s %s: batched observation failed: %v", tc.snapshot, expectation.Queue, err)
			}

			if batched != perGroup {
				t.Fatalf("%s %s: batched=%+v per-group=%+v", tc.snapshot, expectation.Queue, batched, perGroup)
			}

			if !batched.Active || batched.Lag != 0 || batched.Partitions != 1 {
				t.Fatalf("%s %s: healthy live queue observed as %+v", tc.snapshot, expectation.Queue, batched)
			}
		}
	}
}

// d6pcReplayRunner answers describes with successive preserved snapshots
// and topic listings with the fixture's topics.
type d6pcReplayRunner struct {
	topics    []byte
	snapshots [][]byte

	mu         sync.Mutex
	describes  int
	kafkaExecs int
}

func (r *d6pcReplayRunner) Run(_ context.Context, args ...string) (kubectlResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(args) >= 2 && args[0] == "get" && args[1] == "pods" {
		return kubectlResult{Stdout: []byte(cp9KafkaPodJSON("mq-kafka-001-pod"))}, nil
	}

	r.kafkaExecs++

	switch d6pcCommandKind(args) {
	case "topics":
		return kubectlResult{Stdout: r.topics}, nil
	case "describe":
		index := r.describes
		if index >= len(r.snapshots) {
			index = len(r.snapshots) - 1
		}
		r.describes++

		return kubectlResult{Stdout: r.snapshots[index]}, nil
	}

	return kubectlResult{}, errors.New("unexpected replay call")
}

type d6pcNoopProber struct{}

func (d6pcNoopProber) Probe(context.Context, string, string) error { return nil }

// The 30-queue G13 world, replayed from its live snapshots, qualifies with
// 2 + 3*3 Kafka executions.
func TestD6PCR01LiveG13EvidenceQualifiesBatched(t *testing.T) {
	expectations := d6pcLoadFixtureExpectations(t, "seed-435852-expectations.json")

	topics := "__consumer_offsets\n"
	for _, expectation := range expectations {
		topics += expectation.Queue + "\n"
	}

	runner := &d6pcReplayRunner{topics: []byte(topics)}
	for _, sample := range []string{"0005", "0009", "0013", "0017"} {
		runner.snapshots = append(runner.snapshots, d6pcLoadFixture(t, "seed-435852-describe-all-groups-"+sample+".txt"))
	}

	prepared := day4ATrafficPreparedFixture()
	prepared.trafficIngress = []string{"svc-000"}
	prepared.trafficManifestBytes = []byte("d6pcr01-g13")
	prepared.asyncExpectations = expectations

	err := kubectlTrafficQualificationVerifier{
		runner: runner, prober: d6pcNoopProber{}, sampleCount: 3, pollInterval: time.Millisecond,
	}.Verify(context.Background(), prepared)
	if err != nil {
		t.Fatalf("live G13 evidence rejected: %v", err)
	}

	if runner.kafkaExecs != 2+3*3 || runner.describes != 4 {
		t.Fatalf("kafkaExecs=%d describes=%d want 11 and 4", runner.kafkaExecs, runner.describes)
	}
}

// A healthy low-rate queue whose first record arrives after the fixed
// samples is awaited, one bounded snapshot per extra sample, and qualifies.
func TestD6PCR01LowRateQueueProgressIsAwaited(t *testing.T) {
	queues := d6pcQueues(17)
	world := &d6pcKafkaWorld{queues: queues, fault: d6pcKafkaFault{lateQueue: queues[8].queue, lateFromEpoch: 6}}
	prepared := d6pcKafkaPrepared(queues)

	for i := range prepared.asyncExpectations {
		prepared.asyncExpectations[i].Noise = queueNoiseModel{ArrivalPerSecond: 10}
	}

	err := kubectlTrafficQualificationVerifier{
		runner: world, prober: world, sampleCount: 3, pollInterval: time.Millisecond,
	}.Verify(context.Background(), prepared)
	if err != nil {
		t.Fatalf("healthy low-rate queue rejected: %v", err)
	}

	if want := 2 + 3*6; world.kafkaExecs != want {
		t.Fatalf("kafkaExecs=%d want %d (3 per sample, 6 samples)", world.kafkaExecs, want)
	}
}

// A queue with a modelled rate that never progresses still fails, after the
// bounded wait its rate justifies; without a modelled rate it fails after
// the fixed samples exactly as before.
func TestD6PCR01StuckQueueStillFails(t *testing.T) {
	for _, tc := range []struct {
		name      string
		rate      float64
		wantExecs func(int) bool
	}{
		{"modelled_rate", 10, func(n int) bool { return n > 2+3*3 }},
		{"no_modelled_rate", 0, func(n int) bool { return n == 2+3*3 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queues := d6pcQueues(17)
			world := &d6pcKafkaWorld{queues: queues, fault: d6pcKafkaFault{stuckProduce: queues[8].queue}}
			prepared := d6pcKafkaPrepared(queues)

			for i := range prepared.asyncExpectations {
				prepared.asyncExpectations[i].Noise = queueNoiseModel{ArrivalPerSecond: tc.rate}
			}

			started := time.Now()

			err := kubectlTrafficQualificationVerifier{
				runner: world, prober: world, sampleCount: 3, pollInterval: time.Millisecond,
			}.Verify(context.Background(), prepared)

			if err == nil || !strings.Contains(err.Error(), "Kafka queue "+queues[8].queue+" produced no progress") {
				t.Fatalf("error=%v want no-progress failure", err)
			}

			if !tc.wantExecs(world.kafkaExecs) {
				t.Fatalf("kafkaExecs=%d unexpected", world.kafkaExecs)
			}

			if elapsed := time.Since(started); elapsed > 5*time.Second {
				t.Fatalf("stuck queue took %s to fail", elapsed)
			}
		})
	}
}
