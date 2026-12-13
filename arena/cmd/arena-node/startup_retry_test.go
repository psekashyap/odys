package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDay4AStartupDependencyRetryEventuallySucceeds(
	t *testing.T,
) {
	t.Parallel()

	attempts := 0

	err := retryStartupDependency(
		context.Background(),
		startupRetryPolicy{
			MaxAttempts:    3,
			AttemptTimeout: time.Second,
			Backoff:        time.Millisecond,
		},
		func(context.Context) error {
			attempts++

			if attempts < 3 {
				return errors.New("dependency unavailable")
			}

			return nil
		},
	)

	if err != nil {
		t.Fatalf(
			"transient dependency did not recover: %v",
			err,
		)
	}

	if attempts != 3 {
		t.Fatalf(
			"attempts=%d want 3",
			attempts,
		)
	}
}

func TestDay4AStartupDependencyRetryStopsAtBudget(
	t *testing.T,
) {
	t.Parallel()

	attempts := 0
	wantErr := errors.New("dependency unavailable")

	err := retryStartupDependency(
		context.Background(),
		startupRetryPolicy{
			MaxAttempts:    3,
			AttemptTimeout: time.Second,
			Backoff:        time.Millisecond,
		},
		func(context.Context) error {
			attempts++
			return wantErr
		},
	)

	if !errors.Is(err, wantErr) {
		t.Fatalf(
			"error=%v want wrapped terminal error %v",
			err,
			wantErr,
		)
	}

	if attempts != 3 {
		t.Fatalf(
			"attempts=%d want exactly 3",
			attempts,
		)
	}
}

func TestDay4AStartupDependencyRetryHonorsCancellation(
	t *testing.T,
) {
	t.Parallel()

	ctx, cancel := context.WithCancel(
		context.Background(),
	)

	attempts := 0

	err := retryStartupDependency(
		ctx,
		startupRetryPolicy{
			MaxAttempts:    100,
			AttemptTimeout: time.Second,
			Backoff:        time.Hour,
		},
		func(context.Context) error {
			attempts++
			cancel()
			return errors.New("dependency unavailable")
		},
	)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf(
			"error=%v want context cancellation",
			err,
		)
	}

	if attempts != 1 {
		t.Fatalf(
			"attempts=%d want 1 before cancellation",
			attempts,
		)
	}
}

func TestDay4AProductionStartupRetryWindowIsBounded(
	t *testing.T,
) {
	t.Parallel()

	policy := productionStartupRetryPolicy()

	if policy.MaxAttempts != 6 {
		t.Fatalf(
			"MaxAttempts=%d want 6",
			policy.MaxAttempts,
		)
	}

	if policy.AttemptTimeout != time.Second {
		t.Fatalf(
			"AttemptTimeout=%s want 1s",
			policy.AttemptTimeout,
		)
	}

	if policy.Backoff != time.Second {
		t.Fatalf(
			"Backoff=%s want 1s",
			policy.Backoff,
		)
	}

	perPhase :=
		time.Duration(policy.MaxAttempts)*policy.AttemptTimeout +
			time.Duration(policy.MaxAttempts-1)*policy.Backoff

	if perPhase != 11*time.Second {
		t.Fatalf(
			"per-phase startup retry budget=%s want 11s",
			perPhase,
		)
	}
}
