package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDay4AStartupDependencyRetryBoundsEachAttempt(
	t *testing.T,
) {
	t.Parallel()

	policy := startupRetryPolicy{
		MaxAttempts:    2,
		Backoff:        5 * time.Millisecond,
		AttemptTimeout: 20 * time.Millisecond,
	}

	attempts := 0
	allAttemptsHadDeadline := true

	started := time.Now()

	err := retryStartupDependency(
		context.Background(),
		policy,
		func(ctx context.Context) error {
			attempts++

			if _, ok := ctx.Deadline(); !ok {
				allAttemptsHadDeadline = false
				return errors.New(
					"attempt context has no deadline",
				)
			}

			<-ctx.Done()

			return ctx.Err()
		},
	)

	elapsed := time.Since(started)

	if err == nil {
		t.Fatal("retry unexpectedly succeeded")
	}

	if !allAttemptsHadDeadline {
		t.Fatal(
			"startup retry passed an unbounded attempt context",
		)
	}

	if attempts != policy.MaxAttempts {
		t.Fatalf(
			"attempts=%d want %d",
			attempts,
			policy.MaxAttempts,
		)
	}

	// Deliberately generous scheduler allowance.
	// The operation itself hangs until its attempt deadline.
	if elapsed > 250*time.Millisecond {
		t.Fatalf(
			"retry took %s; per-attempt timeout is not bounding wall clock",
			elapsed,
		)
	}
}

func TestDay4AProductionStartupRetryFitsStartupProbeEnvelope(
	t *testing.T,
) {
	t.Parallel()

	policy := productionStartupRetryPolicy()

	if policy.AttemptTimeout <= 0 {
		t.Fatalf(
			"AttemptTimeout=%s want >0",
			policy.AttemptTimeout,
		)
	}

	if policy.MaxAttempts <= 0 {
		t.Fatalf(
			"MaxAttempts=%d want >0",
			policy.MaxAttempts,
		)
	}

	perPhase :=
		time.Duration(policy.MaxAttempts)*policy.AttemptTimeout +
			time.Duration(policy.MaxAttempts-1)*policy.Backoff

	// A queue-backed actor can initialize two dependency phases:
	// configured datastore(s), followed by Redis Streams transport.
	worstCaseSequential := 2 * perPhase

	// Current generated startupProbe envelope is 30s.
	// Keep at least 5s of scheduler/runtime margin rather than
	// designing the retry budget exactly against kubelet's deadline.
	const maxRetryBudget = 25 * time.Second

	if worstCaseSequential > maxRetryBudget {
		t.Fatalf(
			"sequential startup retry budget=%s exceeds %s",
			worstCaseSequential,
			maxRetryBudget,
		)
	}
}
