package liveworld

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Permanent producer-stimulus matrix:
//
// A: previously idle producer
// B: missing producer mapping
// C: producer request failure
// D: HTTP succeeds but producer queue does not advance
// E: producer advances but consumer does not
// F: healthy pre/post producer + consumer proof
// G: one producer owns multiple queues; one stimulus, per-queue proof
// H: multiple producers; stable lexical order, one request per unique producer
//
// I is covered by TestDay4AAsyncQualificationBlocksTrafficActivation.
// J is covered by the existing Redis/Rabbit provider qualification regressions.

type d6BLK2Stimulator struct {
	calls         []string
	errByProducer map[string]error
}

func (s *d6BLK2Stimulator) Probe(
	_ context.Context,
	_ string,
	producer string,
) error {
	s.calls = append(s.calls, producer)

	if s.errByProducer == nil {
		return nil
	}

	return s.errByProducer[producer]
}

type d6BLK2KafkaRunner struct {
	inner       kubectlRunner
	snapshots   [][]byte
	offsetCalls int
}

func (r *d6BLK2KafkaRunner) Run(
	ctx context.Context,
	args ...string,
) (kubectlResult, error) {
	if strings.Contains(
		strings.Join(args, " "),
		"kafka-get-offsets.sh",
	) {
		if r.offsetCalls >= len(r.snapshots) {
			return kubectlResult{}, fmt.Errorf(
				"unexpected Kafka offset snapshot call %d",
				r.offsetCalls+1,
			)
		}

		result := kubectlResult{
			Stdout: append(
				[]byte(nil),
				r.snapshots[r.offsetCalls]...,
			),
		}

		r.offsetCalls++

		return result, nil
	}

	return r.inner.Run(ctx, args...)
}

func d6BLK2Prepared(
	producers ...string,
) PreparedDeployment {
	queues := cp9Queues()

	if len(producers) > len(queues) {
		panic("too many D6-BLK-2 producers")
	}

	prepared := cp9Prepared(queues)

	prepared.asyncExpectations = append(
		[]asyncExpectation(nil),
		prepared.asyncExpectations[:len(producers)]...,
	)

	for index, producer := range producers {
		prepared.asyncExpectations[index].Producer = producer
	}

	return prepared
}

func d6BLK2HealthyRunner() *cp9KafkaRunner {
	queues := cp9Queues()

	return &cp9KafkaRunner{
		world: func(int) cp9KafkaWorld {
			return cp9HealthyWorld(queues)
		},
	}
}

func d6BLK2Offsets(
	expectations []asyncExpectation,
	values map[string]int64,
) []byte {
	var builder strings.Builder

	for _, expectation := range expectations {
		fmt.Fprintf(
			&builder,
			"%s:0:%d\n",
			expectation.Queue,
			values[expectation.Queue],
		)
	}

	return []byte(builder.String())
}

func d6BLK2Verifier(
	runner kubectlRunner,
	stimulator asyncProducerStimulator,
	window time.Duration,
) kubectlAsyncQualificationVerifier {
	return kubectlAsyncQualificationVerifier{
		runner:                  runner,
		producerStimulator:      stimulator,
		requireProducerStimulus: true,
		pollInterval:            time.Millisecond,
		kafkaWindow:             window,
	}
}

func TestD6BLK2AIdleProducerGetsDeterministicStimulus(
	t *testing.T,
) {
	prepared := d6BLK2Prepared("svc-idle")
	queue := prepared.asyncExpectations[0].Queue

	runner := &d6BLK2KafkaRunner{
		inner: d6BLK2HealthyRunner(),
		snapshots: [][]byte{
			d6BLK2Offsets(
				prepared.asyncExpectations,
				map[string]int64{queue: 0},
			),
			d6BLK2Offsets(
				prepared.asyncExpectations,
				map[string]int64{queue: 3},
			),
		},
	}

	stimulator := &d6BLK2Stimulator{}

	err := d6BLK2Verifier(
		runner,
		stimulator,
		250*time.Millisecond,
	).Verify(
		context.Background(),
		prepared,
	)

	if err != nil {
		t.Fatalf(
			"idle producer qualification failed: %v",
			err,
		)
	}

	if !reflect.DeepEqual(
		stimulator.calls,
		[]string{"svc-idle"},
	) {
		t.Fatalf(
			"stimulus calls=%v want [svc-idle]",
			stimulator.calls,
		)
	}

	if runner.offsetCalls != 2 {
		t.Fatalf(
			"offset snapshots=%d want=2",
			runner.offsetCalls,
		)
	}
}

func TestD6BLK2BMissingProducerFailsBeforeObservation(
	t *testing.T,
) {
	prepared := d6BLK2Prepared("")

	runner := &d6BLK2KafkaRunner{
		inner: d6BLK2HealthyRunner(),
	}

	stimulator := &d6BLK2Stimulator{}

	err := d6BLK2Verifier(
		runner,
		stimulator,
		100*time.Millisecond,
	).Verify(
		context.Background(),
		prepared,
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"ASYNC_QUALIFICATION_PLAN_INVALID",
		) {
		t.Fatalf(
			"missing producer error=%v",
			err,
		)
	}

	if runner.offsetCalls != 0 {
		t.Fatalf(
			"missing producer reached offset observation: %d",
			runner.offsetCalls,
		)
	}

	if len(stimulator.calls) != 0 {
		t.Fatalf(
			"missing producer triggered stimulus: %v",
			stimulator.calls,
		)
	}
}

func TestD6BLK2CProducerRequestFailureFailsClosed(
	t *testing.T,
) {
	prepared := d6BLK2Prepared("svc-failing")

	runner := &d6BLK2KafkaRunner{
		inner: d6BLK2HealthyRunner(),
		snapshots: [][]byte{
			d6BLK2Offsets(
				prepared.asyncExpectations,
				map[string]int64{},
			),
		},
	}

	stimulator := &d6BLK2Stimulator{
		errByProducer: map[string]error{
			"svc-failing": errors.New(
				"synthetic request failure",
			),
		},
	}

	err := d6BLK2Verifier(
		runner,
		stimulator,
		100*time.Millisecond,
	).Verify(
		context.Background(),
		prepared,
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"ASYNC_PRODUCER_STIMULUS_FAILED",
		) {
		t.Fatalf(
			"producer request failure error=%v",
			err,
		)
	}

	if runner.offsetCalls != 1 {
		t.Fatalf(
			"offset snapshots=%d want only pre=1",
			runner.offsetCalls,
		)
	}

	if !reflect.DeepEqual(
		stimulator.calls,
		[]string{"svc-failing"},
	) {
		t.Fatalf(
			"producer calls=%v",
			stimulator.calls,
		)
	}
}

func TestD6BLK2DHTTPGreenWithoutNewProducerProgressFails(
	t *testing.T,
) {
	prepared := d6BLK2Prepared("svc-no-progress")
	queue := prepared.asyncExpectations[0].Queue

	snapshot := d6BLK2Offsets(
		prepared.asyncExpectations,
		map[string]int64{queue: 3},
	)

	runner := &d6BLK2KafkaRunner{
		inner: d6BLK2HealthyRunner(),
		snapshots: [][]byte{
			snapshot,
			snapshot,
		},
	}

	stimulator := &d6BLK2Stimulator{}

	err := d6BLK2Verifier(
		runner,
		stimulator,
		250*time.Millisecond,
	).Verify(
		context.Background(),
		prepared,
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"produced no new progress",
		) {
		t.Fatalf(
			"unchanged producer LEO error=%v",
			err,
		)
	}

	if len(stimulator.calls) != 1 {
		t.Fatalf(
			"stimulus calls=%v want exactly one",
			stimulator.calls,
		)
	}
}

func TestD6BLK2EProducerProgressWithoutConsumerFails(
	t *testing.T,
) {
	prepared := d6BLK2Prepared("svc-producer")
	expectation := prepared.asyncExpectations[0]

	queues := cp9Queues()

	inner := &cp9KafkaRunner{
		world: func(int) cp9KafkaWorld {
			world := cp9HealthyWorld(queues)

			delete(
				world.groups,
				expectation.Consumer,
			)

			return world
		},
	}

	runner := &d6BLK2KafkaRunner{
		inner: inner,
		snapshots: [][]byte{
			d6BLK2Offsets(
				prepared.asyncExpectations,
				map[string]int64{
					expectation.Queue: 0,
				},
			),
		},
	}

	stimulator := &d6BLK2Stimulator{}

	err := d6BLK2Verifier(
		runner,
		stimulator,
		40*time.Millisecond,
	).Verify(
		context.Background(),
		prepared,
	)

	if err == nil {
		t.Fatal(
			"consumer non-progress was accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		"consumer group "+expectation.Consumer,
	) {
		t.Fatalf(
			"consumer failure error=%v",
			err,
		)
	}

	if runner.offsetCalls != 1 {
		t.Fatalf(
			"post producer snapshot occurred despite consumer failure: %d",
			runner.offsetCalls,
		)
	}
}

func TestD6BLK2FHealthyPathUsesDeltaNotAbsoluteOffset(
	t *testing.T,
) {
	prepared := d6BLK2Prepared("svc-healthy")
	queue := prepared.asyncExpectations[0].Queue

	runner := &d6BLK2KafkaRunner{
		inner: d6BLK2HealthyRunner(),
		snapshots: [][]byte{
			d6BLK2Offsets(
				prepared.asyncExpectations,
				map[string]int64{queue: 2},
			),
			d6BLK2Offsets(
				prepared.asyncExpectations,
				map[string]int64{queue: 3},
			),
		},
	}

	stimulator := &d6BLK2Stimulator{}

	if err := d6BLK2Verifier(
		runner,
		stimulator,
		250*time.Millisecond,
	).Verify(
		context.Background(),
		prepared,
	); err != nil {
		t.Fatalf(
			"healthy producer+consumer path failed: %v",
			err,
		)
	}
}

func TestD6BLK2GSharedProducerRunsOnceAndQueuesVerifySeparately(
	t *testing.T,
) {
	prepared := d6BLK2Prepared(
		"svc-shared",
		"svc-shared",
	)

	pre := d6BLK2Offsets(
		prepared.asyncExpectations,
		map[string]int64{},
	)

	postValues := map[string]int64{}

	for _, expectation := range prepared.asyncExpectations {
		postValues[expectation.Queue] = 3
	}

	runner := &d6BLK2KafkaRunner{
		inner: d6BLK2HealthyRunner(),
		snapshots: [][]byte{
			pre,
			d6BLK2Offsets(
				prepared.asyncExpectations,
				postValues,
			),
		},
	}

	stimulator := &d6BLK2Stimulator{}

	if err := d6BLK2Verifier(
		runner,
		stimulator,
		250*time.Millisecond,
	).Verify(
		context.Background(),
		prepared,
	); err != nil {
		t.Fatalf(
			"shared producer healthy path failed: %v",
			err,
		)
	}

	if !reflect.DeepEqual(
		stimulator.calls,
		[]string{"svc-shared"},
	) {
		t.Fatalf(
			"shared producer calls=%v want one",
			stimulator.calls,
		)
	}

	// Prove each queue must independently advance.
	failingPost := map[string]int64{
		prepared.asyncExpectations[0].Queue: 3,
		prepared.asyncExpectations[1].Queue: 0,
	}

	failingRunner := &d6BLK2KafkaRunner{
		inner: d6BLK2HealthyRunner(),
		snapshots: [][]byte{
			pre,
			d6BLK2Offsets(
				prepared.asyncExpectations,
				failingPost,
			),
		},
	}

	failingStimulator := &d6BLK2Stimulator{}

	err := d6BLK2Verifier(
		failingRunner,
		failingStimulator,
		250*time.Millisecond,
	).Verify(
		context.Background(),
		prepared,
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			prepared.asyncExpectations[1].Queue,
		) {
		t.Fatalf(
			"per-queue producer proof error=%v",
			err,
		)
	}

	if !reflect.DeepEqual(
		failingStimulator.calls,
		[]string{"svc-shared"},
	) {
		t.Fatalf(
			"shared producer was stimulated more than once: %v",
			failingStimulator.calls,
		)
	}
}

func TestD6BLK2HUniqueProducersRunInStableLexicalOrder(
	t *testing.T,
) {
	prepared := d6BLK2Prepared(
		"svc-z",
		"svc-a",
		"svc-z",
	)

	post := map[string]int64{}

	for _, expectation := range prepared.asyncExpectations {
		post[expectation.Queue] = 3
	}

	runner := &d6BLK2KafkaRunner{
		inner: d6BLK2HealthyRunner(),
		snapshots: [][]byte{
			d6BLK2Offsets(
				prepared.asyncExpectations,
				map[string]int64{},
			),
			d6BLK2Offsets(
				prepared.asyncExpectations,
				post,
			),
		},
	}

	stimulator := &d6BLK2Stimulator{}

	if err := d6BLK2Verifier(
		runner,
		stimulator,
		250*time.Millisecond,
	).Verify(
		context.Background(),
		prepared,
	); err != nil {
		t.Fatalf(
			"multiple producer qualification failed: %v",
			err,
		)
	}

	want := []string{
		"svc-a",
		"svc-z",
	}

	if !reflect.DeepEqual(
		stimulator.calls,
		want,
	) {
		t.Fatalf(
			"producer order=%v want=%v",
			stimulator.calls,
			want,
		)
	}
}
