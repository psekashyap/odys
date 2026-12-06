package liveworld

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// QW-1v2: the deploy-time Kafka async qualification treated one snapshot
// stage that reached its own per-command deadline as fatal, although that
// deadline is a non-answer (errKafkaCommandDeadline). Attempt
// ep-5e0000795e5e5e5e5e5e failed a healthy world on a single slow
// `kafka-consumer-groups.sh --describe --all-groups` with the 120s window
// still open. A deadline now leaves the round non-admissible and polling
// continues, bounded by kafkaTrafficDescribeAttempts total non-answers and
// the unchanged window.

// qw1v2HangFirstRunner hangs the first `hangCalls` calls of one command
// kind until their own context ends, then delegates every call to the CP9
// fake broker.
type qw1v2HangFirstRunner struct {
	inner     *cp9KafkaRunner
	kind      string
	hangCalls int

	mu     sync.Mutex
	hung   int
	hungTo []time.Duration
}

func (r *qw1v2HangFirstRunner) Run(
	ctx context.Context,
	args ...string,
) (kubectlResult, error) {
	if cp9KafkaCommandKind(args) == r.kind {
		r.mu.Lock()
		hang := r.hung < r.hangCalls

		if hang {
			r.hung++

			if deadline, ok := ctx.Deadline(); ok {
				r.hungTo = append(r.hungTo, time.Until(deadline))
			} else {
				r.hungTo = append(r.hungTo, -1)
			}
		}
		r.mu.Unlock()

		if hang {
			<-ctx.Done()

			return kubectlResult{}, errors.New(
				"kubectl command canceled: " + ctx.Err().Error(),
			)
		}
	}

	return r.inner.Run(ctx, args...)
}

func (r *qw1v2HangFirstRunner) hungCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.hung
}

const qw1v2CommandTimeout = 40 * time.Millisecond

func qw1v2Verifier(
	runner kubectlRunner,
	window time.Duration,
) kubectlAsyncQualificationVerifier {
	verifier := cp9Verifier(runner, window)
	verifier.kafkaCommandTimeout = qw1v2CommandTimeout

	return verifier
}

func TestQW1v2SingleSnapshotDeadlineThenHealthySnapshotAdmits(t *testing.T) {
	queues := cp9Queues()

	for _, kind := range []string{"topics", "groups", "members", "progress"} {
		kind := kind

		t.Run(kind, func(t *testing.T) {
			inner := &cp9KafkaRunner{
				world: func(int) cp9KafkaWorld {
					return cp9HealthyWorld(queues)
				},
			}

			runner := &qw1v2HangFirstRunner{
				inner:     inner,
				kind:      kind,
				hangCalls: 1,
			}

			if err := qw1v2Verifier(runner, 10*time.Second).Verify(
				context.Background(),
				cp9Prepared(queues),
			); err != nil {
				t.Fatalf(
					"one %s deadline then a healthy snapshot rejected: %v",
					kind, err,
				)
			}

			if got := runner.hungCount(); got != 1 {
				t.Fatalf("hung calls=%d want 1", got)
			}

			// The per-command bound still applies to the call
			// that hung.
			for _, remaining := range runner.hungTo {
				if remaining < 0 || remaining > qw1v2CommandTimeout {
					t.Fatalf(
						"hung call had remaining deadline %s; want <= %s",
						remaining, qw1v2CommandTimeout,
					)
				}
			}

			// Exactly one further complete snapshot admitted the
			// world; the broker check and pod resolution stay once
			// per window.
			for check, want := range map[string]int{
				"pods":     1,
				"broker":   1,
				"progress": 1,
			} {
				if got := inner.count(check); got != want {
					t.Fatalf(
						"%s ran %d times; want %d (calls=%v)",
						check, got, want, inner.calls,
					)
				}
			}

			inner.mu.Lock()
			defer inner.mu.Unlock()

			if inner.noDeadline != 0 {
				t.Fatalf("%d Kafka commands ran without a deadline", inner.noDeadline)
			}
		})
	}
}

func TestQW1v2RepeatedSnapshotDeadlinesFailWithDeadlineError(t *testing.T) {
	queues := cp9Queues()

	inner := &cp9KafkaRunner{
		world: func(int) cp9KafkaWorld {
			return cp9HealthyWorld(queues)
		},
	}

	runner := &qw1v2HangFirstRunner{
		inner:     inner,
		kind:      "progress",
		hangCalls: 1 << 20,
	}

	started := time.Now()

	err := qw1v2Verifier(runner, 10*time.Second).Verify(
		context.Background(),
		cp9Prepared(queues),
	)

	elapsed := time.Since(started)

	if err == nil {
		t.Fatal("persistently hanging progress describe qualified")
	}

	if !errors.Is(err, errKafkaCommandDeadline) ||
		!errors.Is(err, context.DeadlineExceeded) ||
		!strings.Contains(err.Error(), "exceeded per-command deadline") ||
		!strings.Contains(err.Error(), "inspect Kafka consumer progress") {
		t.Fatalf("persistent deadline error=%v", err)
	}

	if strings.Contains(err.Error(), "window") {
		t.Fatalf("budget exhaustion misreported as window expiry: %v", err)
	}

	if got := runner.hungCount(); got != kafkaTrafficDescribeAttempts {
		t.Fatalf(
			"hung calls=%d want exactly %d non-answers",
			got, kafkaTrafficDescribeAttempts,
		)
	}

	if elapsed > 2*time.Second {
		t.Fatalf("persistent deadline took %s; want budget bound", elapsed)
	}
}

func TestQW1v2DeadlineThenPartialHealthDoesNotAdmit(t *testing.T) {
	queues := cp9Queues()
	b := queues[1]

	t.Run("partial_then_healthy_admits_on_complete_snapshot", func(t *testing.T) {
		// The fake world advances per topic listing. Snapshot 1
		// times out at the progress stage; snapshot 2 has queue B
		// lagging; snapshot 3 is fully healthy.
		inner := &cp9KafkaRunner{
			world: func(snapshot int) cp9KafkaWorld {
				world := cp9HealthyWorld(queues)

				if snapshot == 2 {
					cp9Lagging(world, b)
				}

				return world
			},
		}

		runner := &qw1v2HangFirstRunner{
			inner:     inner,
			kind:      "progress",
			hangCalls: 1,
		}

		if err := qw1v2Verifier(runner, 10*time.Second).Verify(
			context.Background(),
			cp9Prepared(queues),
		); err != nil {
			t.Fatalf("eventually healthy world rejected: %v", err)
		}

		if got := inner.count("topics"); got != 3 {
			t.Fatalf(
				"admitted after %d snapshots; want 3 (not on the deadlined or partial one)",
				got,
			)
		}
	})

	t.Run("partial_persisting_fails_closed_at_window", func(t *testing.T) {
		inner := &cp9KafkaRunner{
			world: func(int) cp9KafkaWorld {
				world := cp9HealthyWorld(queues)
				cp9Lagging(world, b)

				return world
			},
		}

		runner := &qw1v2HangFirstRunner{
			inner:     inner,
			kind:      "progress",
			hangCalls: 1,
		}

		err := qw1v2Verifier(runner, 200*time.Millisecond).Verify(
			context.Background(),
			cp9Prepared(queues),
		)

		cp9RequireWindowFailure(
			t,
			err,
			"queue queue-001 group svc-013: healthy in last snapshot",
			"queue queue-002 group svc-014: Kafka consumer group svc-014 lag=2",
		)

		if errors.Is(err, errKafkaCommandDeadline) {
			t.Fatalf("window failure carries a stale deadline cause: %v", err)
		}
	})
}

func TestQW1v2WindowExpiryStillReportedAroundDeadlines(t *testing.T) {
	queues := cp9Queues()

	t.Run("never_converging_after_one_deadline", func(t *testing.T) {
		inner := &cp9KafkaRunner{
			world: func(int) cp9KafkaWorld {
				world := cp9HealthyWorld(queues)
				world.groups["svc-015"] = cp9KafkaGroupState{}

				return world
			},
		}

		runner := &qw1v2HangFirstRunner{
			inner:     inner,
			kind:      "members",
			hangCalls: 1,
		}

		err := qw1v2Verifier(runner, 200*time.Millisecond).Verify(
			context.Background(),
			cp9Prepared(queues),
		)

		cp9RequireWindowFailure(
			t,
			err,
			"Kafka consumer group svc-015 has no active member",
		)
	})

	t.Run("window_ends_inside_a_hanging_command", func(t *testing.T) {
		// The per-command bound exceeds the window, so the window
		// ends first: that is a window expiry, never a retryable
		// per-command non-answer.
		inner := &cp9KafkaRunner{
			world: func(int) cp9KafkaWorld {
				return cp9HealthyWorld(queues)
			},
		}

		runner := &qw1v2HangFirstRunner{
			inner:     inner,
			kind:      "progress",
			hangCalls: 1 << 20,
		}

		verifier := cp9Verifier(runner, 100*time.Millisecond)
		verifier.kafkaCommandTimeout = 10 * time.Second

		started := time.Now()

		err := verifier.Verify(context.Background(), cp9Prepared(queues))

		cp9RequireWindowFailure(t, err)

		if !strings.Contains(err.Error(), "expired") {
			t.Fatalf("error=%v; want window expiry", err)
		}

		if errors.Is(err, errKafkaCommandDeadline) {
			t.Fatalf("window expiry classified as per-command deadline: %v", err)
		}

		if got := runner.hungCount(); got != 1 {
			t.Fatalf("hung calls=%d want 1", got)
		}

		if elapsed := time.Since(started); elapsed > 2*time.Second {
			t.Fatalf("window expiry took %s", elapsed)
		}
	})
}

func TestQW1v2DeadlineThenGenuineFailureStaysFatal(t *testing.T) {
	queues := cp9Queues()

	t.Run("cli_error", func(t *testing.T) {
		injected := errors.New("kubectl command failed: exit status 1")

		inner := &cp9KafkaRunner{
			world: func(int) cp9KafkaWorld {
				return cp9HealthyWorld(queues)
			},
			errByKind: map[string]error{"progress": injected},
		}

		runner := &qw1v2HangFirstRunner{
			inner:     inner,
			kind:      "progress",
			hangCalls: 1,
		}

		err := qw1v2Verifier(runner, 10*time.Second).Verify(
			context.Background(),
			cp9Prepared(queues),
		)

		if !errors.Is(err, injected) || errors.Is(err, errKafkaCommandDeadline) {
			t.Fatalf("error=%v; want the genuine CLI failure", err)
		}

		if got := inner.count("topics"); got != 2 {
			t.Fatalf("CLI failure retried: %d snapshots", got)
		}
	})

	t.Run("dlq_topic", func(t *testing.T) {
		inner := &cp9KafkaRunner{
			world: func(snapshot int) cp9KafkaWorld {
				world := cp9HealthyWorld(queues)

				if snapshot >= 2 {
					world.topics = append(world.topics, "queue-001.dlq")
				}

				return world
			},
		}

		runner := &qw1v2HangFirstRunner{
			inner:     inner,
			kind:      "progress",
			hangCalls: 1,
		}

		err := qw1v2Verifier(runner, 10*time.Second).Verify(
			context.Background(),
			cp9Prepared(queues),
		)

		var dlq deadLetterError

		if !errors.As(err, &dlq) {
			t.Fatalf("error=%v; want DLQ fail-fast", err)
		}

		if got := inner.count("topics"); got != 2 {
			t.Fatalf("DLQ failure retried: %d snapshots", got)
		}
	})
}
