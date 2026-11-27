package liveworld

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// D6-PCR-02: a Kafka CLI read that reaches its own per-command deadline is
// a non-answer and is retried within the existing attempt budget; G13 failed
// a healthy world on its first such deadline. Every attempt keeps its own
// bounded deadline and the 30 s default is unchanged.

// d6pcScriptRunner fails the first N calls of a command kind in a scripted
// way and delegates the rest to the world.
type d6pcScriptRunner struct {
	world *d6pcKafkaWorld

	kind    string
	failN   int
	failure func(ctx context.Context) (kubectlResult, error)
	cancel  context.CancelFunc

	mu        sync.Mutex
	counts    map[string]int
	deadlines []time.Duration
}

func (r *d6pcScriptRunner) Run(ctx context.Context, args ...string) (kubectlResult, error) {
	kind := d6pcCommandKind(args)

	r.mu.Lock()
	if r.counts == nil {
		r.counts = map[string]int{}
	}
	r.counts[kind]++
	n := r.counts[kind]
	if deadline, ok := ctx.Deadline(); ok && kind != "other" {
		r.deadlines = append(r.deadlines, time.Until(deadline))
	}
	r.mu.Unlock()

	if kind == r.kind && n <= r.failN {
		if r.cancel != nil {
			r.cancel()
		}

		return r.failure(ctx)
	}

	return r.world.Run(ctx, args...)
}

func d6pcHangUntilDone(ctx context.Context) (kubectlResult, error) {
	<-ctx.Done()

	return kubectlResult{}, ctx.Err()
}

const d6pcTestCommandTimeout = 40 * time.Millisecond

func d6pcRetryVerify(
	ctx context.Context,
	runner *d6pcScriptRunner,
) error {
	return kubectlTrafficQualificationVerifier{
		runner: runner, prober: runner.world, sampleCount: 3, pollInterval: time.Millisecond,
		kafkaCommandTimeout: d6pcTestCommandTimeout, kafkaBackoff: time.Millisecond,
	}.Verify(ctx, d6pcKafkaPrepared(runner.world.queues))
}

func TestD6PCR02DefaultPerCommandDeadlineUnchanged(t *testing.T) {
	if defaultKafkaCommandTimeout != 30*time.Second || kafkaTrafficDescribeAttempts != 3 {
		t.Fatalf("command timeout=%s attempts=%d; want the unchanged 30s and 3", defaultKafkaCommandTimeout, kafkaTrafficDescribeAttempts)
	}
}

func TestD6PCR02TimeoutsWithinAttemptBudgetAreRetried(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kind  string
		failN int
	}{
		{"describe_timeout_then_success", "describe", 1},
		{"describe_timeout_timeout_then_success", "describe", 2},
		{"topic_list_timeout_then_success", "topics", 1},
		{"topic_list_timeout_timeout_then_success", "topics", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			world := &d6pcKafkaWorld{queues: d6pcQueues(17)}
			runner := &d6pcScriptRunner{world: world, kind: tc.kind, failN: tc.failN, failure: d6pcHangUntilDone}

			if err := d6pcRetryVerify(context.Background(), runner); err != nil {
				t.Fatalf("%d per-command timeout(s) within the attempt budget failed the world: %v", tc.failN, err)
			}

			for i, bound := range runner.deadlines {
				if bound > d6pcTestCommandTimeout {
					t.Fatalf("attempt %d deadline headroom %s exceeds its per-command bound %s", i, bound, d6pcTestCommandTimeout)
				}
			}
		})
	}
}

func TestD6PCR02AllAttemptsTimingOutFails(t *testing.T) {
	world := &d6pcKafkaWorld{queues: d6pcQueues(17)}
	runner := &d6pcScriptRunner{world: world, kind: "describe", failN: 1 << 30, failure: d6pcHangUntilDone}

	err := d6pcRetryVerify(context.Background(), runner)

	if err == nil {
		t.Fatal("a describe that always times out qualified the world")
	}

	for _, want := range []string{"exceeded per-command deadline", "after 3 attempts", "baseline unavailable"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error=%q lacks %q", err, want)
		}
	}

	if !errors.Is(err, errKafkaCommandDeadline) {
		t.Fatalf("error=%v is not a per-command deadline", err)
	}

	if runner.counts["describe"] != kafkaTrafficDescribeAttempts {
		t.Fatalf("describes=%d want %d", runner.counts["describe"], kafkaTrafficDescribeAttempts)
	}
}

func TestD6PCR02NonTransientFailuresAreNotRetried(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure func(ctx context.Context) (kubectlResult, error)
		want    string
	}{
		{
			name: "genuine_kafka_error",
			failure: func(context.Context) (kubectlResult, error) {
				return kubectlResult{Stdout: []byte(
					"Error: Executing consumer group command failed due to org.apache.kafka.common.errors.GroupAuthorizationException: not authorized\n",
				)}, nil
			},
			want: "GroupAuthorizationException",
		},
		{
			name: "tool_exit_without_transient_condition",
			failure: func(context.Context) (kubectlResult, error) {
				return kubectlResult{Stderr: []byte("Error: unrecognized option --bogus\n")},
					errors.New("kubectl command failed: exit status 1")
			},
			want: "exit status 1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			world := &d6pcKafkaWorld{queues: d6pcQueues(17)}
			runner := &d6pcScriptRunner{world: world, kind: "describe", failN: 1 << 30, failure: tc.failure}

			err := d6pcRetryVerify(context.Background(), runner)

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error=%v want %q", err, tc.want)
			}

			if runner.counts["describe"] != 1 {
				t.Fatalf("a non-transient failure was retried: describes=%d", runner.counts["describe"])
			}
		})
	}
}

// A tool exit whose own output reports a transient Kafka condition (an admin
// client TimeoutException) is a timed-out operation and is retried.
func TestD6PCR02ToolReportedTimeoutIsRetried(t *testing.T) {
	world := &d6pcKafkaWorld{queues: d6pcQueues(17)}
	runner := &d6pcScriptRunner{world: world, kind: "describe", failN: 1, failure: func(context.Context) (kubectlResult, error) {
		return kubectlResult{Stderr: []byte(
			"Error: Executing consumer group command failed due to org.apache.kafka.common.errors.TimeoutException: Timed out waiting for a node assignment. Call: describeGroups\n",
		)}, errors.New("kubectl command failed: exit status 1")
	}}

	if err := d6pcRetryVerify(context.Background(), runner); err != nil {
		t.Fatalf("a tool-reported timeout was not retried: %v", err)
	}
}

// Explicit cancellation of the qualification is never retried.
func TestD6PCR02CancellationIsNotRetried(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	world := &d6pcKafkaWorld{queues: d6pcQueues(17)}
	runner := &d6pcScriptRunner{world: world, kind: "describe", failN: 1 << 30, failure: d6pcHangUntilDone, cancel: cancel}

	err := d6pcRetryVerify(ctx, runner)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v want cancellation", err)
	}

	if runner.counts["describe"] != 1 {
		t.Fatalf("cancellation was retried: describes=%d", runner.counts["describe"])
	}
}

// Invalid configuration fails before any Kafka command.
func TestD6PCR02InvalidConfigurationIsNotRetried(t *testing.T) {
	world := &d6pcKafkaWorld{queues: d6pcQueues(3)}
	runner := &d6pcScriptRunner{world: world, kind: "describe"}
	prepared := d6pcKafkaPrepared(world.queues)
	prepared.asyncExpectations[1].Provider = "rabbitmq"

	err := kubectlTrafficQualificationVerifier{
		runner: runner, prober: world, sampleCount: 3, pollInterval: time.Millisecond,
		kafkaCommandTimeout: d6pcTestCommandTimeout, kafkaBackoff: time.Millisecond,
	}.Verify(context.Background(), prepared)

	if err == nil {
		t.Fatal("mixed async providers were accepted")
	}

	if runner.counts["describe"]+runner.counts["topics"] != 0 {
		t.Fatalf("invalid configuration ran Kafka commands: %v", runner.counts)
	}
}
