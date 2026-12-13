package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/datastore"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
	"github.com/redis/go-redis/v9"
)

type startupRetryPolicy struct {
	MaxAttempts    int
	AttemptTimeout time.Duration
	Backoff        time.Duration
}

type startupDependencyError struct {
	attempts int
	cause    error
}

func (e *startupDependencyError) Error() string {
	if e == nil {
		return "startup dependency unavailable"
	}

	return fmt.Sprintf(
		"startup dependency unavailable after %d attempts: %v",
		e.attempts,
		e.cause,
	)
}

func (e *startupDependencyError) Unwrap() error {
	if e == nil {
		return nil
	}

	return e.cause
}

func isStartupDependencyError(err error) bool {
	var target *startupDependencyError
	return errors.As(err, &target)
}

func productionStartupRetryPolicy() startupRetryPolicy {
	return startupRetryPolicy{
		MaxAttempts:    6,
		AttemptTimeout: time.Second,
		Backoff:        time.Second,
	}
}

func retryStartupDependency(
	ctx context.Context,
	policy startupRetryPolicy,
	operation func(context.Context) error,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"startup retry context is required",
		)
	}

	if operation == nil {
		return fmt.Errorf(
			"startup retry operation is required",
		)
	}

	if policy.MaxAttempts <= 0 {
		return fmt.Errorf(
			"startup retry max attempts must be > 0",
		)
	}

	if policy.AttemptTimeout <= 0 {
		return fmt.Errorf(
			"startup retry attempt timeout must be > 0",
		)
	}

	if policy.Backoff < 0 {
		return fmt.Errorf(
			"startup retry backoff must be >= 0",
		)
	}

	var lastErr error

	for attempt := 1; attempt <= policy.MaxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		attemptCtx, cancelAttempt := context.WithTimeout(
			ctx,
			policy.AttemptTimeout,
		)

		err := operation(attemptCtx)

		cancelAttempt()
		if err == nil {
			return nil
		}

		lastErr = err

		if err := ctx.Err(); err != nil {
			return err
		}

		if attempt == policy.MaxAttempts {
			break
		}

		timer := time.NewTimer(
			policy.Backoff,
		)

		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}

			return ctx.Err()

		case <-timer.C:
		}
	}

	return &startupDependencyError{
		attempts: policy.MaxAttempts,
		cause:    lastErr,
	}
}

func openConfiguredBackendsWithStartupRetry(
	ctx context.Context,
	cfg config.Config,
) (map[string]datastore.Backend, error) {
	var backends map[string]datastore.Backend

	err := retryStartupDependency(
		ctx,
		productionStartupRetryPolicy(),
		func(attemptCtx context.Context) error {
			opened, openErr := datastore.OpenConfiguredBackends(
				attemptCtx,
				cfg,
			)
			if openErr != nil {
				return openErr
			}

			backends = opened
			return nil
		},
	)
	if err != nil {
		return nil, err
	}

	return backends, nil
}

func openQueueStoreWithStartupRetry(
	ctx context.Context,
	getenv func(string) string,
) (*redis.Client, arenaqueue.Store, error) {
	var (
		client *redis.Client
		store  arenaqueue.Store
	)

	err := retryStartupDependency(
		ctx,
		productionStartupRetryPolicy(),
		func(attemptCtx context.Context) error {
			openedClient, openedStore, openErr := openQueueStore(
				attemptCtx,
				getenv,
			)
			if openErr != nil {
				return openErr
			}

			client = openedClient
			store = openedStore
			return nil
		},
	)
	if err != nil {
		return nil, nil, err
	}

	return client, store, nil
}
