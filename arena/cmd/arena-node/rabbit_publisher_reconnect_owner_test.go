package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type d4blk1OwnedCloseCounter struct {
	mu    sync.Mutex
	calls int
}

func (c *d4blk1OwnedCloseCounter) close() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.calls++
	return nil
}

func (c *d4blk1OwnedCloseCounter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.calls
}

func TestD4BLK1RabbitRuntimeReconnectPolicyIsBounded(
	t *testing.T,
) {
	policy := rabbitPublisherReconnectPolicy()

	if policy.MaxAttempts <= 0 ||
		policy.MaxAttempts > 3 {
		t.Fatalf(
			"runtime reconnect max attempts=%d want 1..3",
			policy.MaxAttempts,
		)
	}

	if policy.AttemptTimeout <= 0 ||
		policy.AttemptTimeout > 500*time.Millisecond {
		t.Fatalf(
			"runtime reconnect attempt timeout=%s want >0 and <=500ms",
			policy.AttemptTimeout,
		)
	}

	if policy.Backoff <= 0 ||
		policy.Backoff > 500*time.Millisecond {
		t.Fatalf(
			"runtime reconnect backoff=%s want >0 and <=500ms",
			policy.Backoff,
		)
	}

	worstCase :=
		time.Duration(policy.MaxAttempts)*policy.AttemptTimeout +
			time.Duration(policy.MaxAttempts-1)*policy.Backoff

	if worstCase > 2*time.Second {
		t.Fatalf(
			"runtime reconnect worst-case=%s want <=2s",
			worstCase,
		)
	}
}

func TestD4BLK1RabbitReconnectRetryIsBoundedAndEventuallySucceeds(
	t *testing.T,
) {
	attempts := 0

	session := &d4blk1PublishSession{}

	opener := rabbitPublisherRetryingOpener(
		startupRetryPolicy{
			MaxAttempts:    3,
			AttemptTimeout: 100 * time.Millisecond,
			Backoff:        time.Millisecond,
		},
		func(
			context.Context,
		) (*rabbitPublisherOwnedSession, error) {
			attempts++

			if attempts < 3 {
				return nil, errors.New(
					"synthetic RabbitMQ unavailable",
				)
			}

			return &rabbitPublisherOwnedSession{
				session: session,
				close:   func() error { return nil },
			}, nil
		},
	)

	opened, err := opener(context.Background())
	if err != nil {
		t.Fatalf(
			"bounded reconnect did not recover: %v",
			err,
		)
	}

	if opened == nil || opened.session != session {
		t.Fatal(
			"bounded reconnect returned wrong session",
		)
	}

	if attempts != 3 {
		t.Fatalf(
			"reconnect attempts=%d want=3",
			attempts,
		)
	}
}

func TestD4BLK1RabbitReconnectRetryStopsAtBudget(
	t *testing.T,
) {
	attempts := 0

	opener := rabbitPublisherRetryingOpener(
		startupRetryPolicy{
			MaxAttempts:    3,
			AttemptTimeout: 100 * time.Millisecond,
			Backoff:        time.Millisecond,
		},
		func(
			context.Context,
		) (*rabbitPublisherOwnedSession, error) {
			attempts++
			return nil, errors.New(
				"synthetic RabbitMQ unavailable",
			)
		},
	)

	opened, err := opener(context.Background())
	if err == nil {
		t.Fatal(
			"permanently unavailable RabbitMQ unexpectedly recovered",
		)
	}

	if opened != nil {
		t.Fatal(
			"failed reconnect returned resources",
		)
	}

	if attempts != 3 {
		t.Fatalf(
			"reconnect attempts=%d want=3",
			attempts,
		)
	}
}

func TestD4BLK1RabbitReconnectOwnerClosesOnlyOwnedReplacementResources(
	t *testing.T,
) {
	firstSession := &d4blk1PublishSession{}
	secondSession := &d4blk1PublishSession{}

	firstClose := &d4blk1OwnedCloseCounter{}
	secondClose := &d4blk1OwnedCloseCounter{}

	openCalls := 0

	owner := newRabbitPublisherReconnectOwner(
		func(
			context.Context,
		) (*rabbitPublisherOwnedSession, error) {
			openCalls++

			switch openCalls {
			case 1:
				return &rabbitPublisherOwnedSession{
					session: firstSession,
					close:   firstClose.close,
				}, nil

			case 2:
				return &rabbitPublisherOwnedSession{
					session: secondSession,
					close:   secondClose.close,
				}, nil

			default:
				return nil, errors.New(
					"unexpected reconnect open",
				)
			}
		},
	)

	openedFirst, err := owner.Open(
		context.Background(),
	)
	if err != nil {
		t.Fatalf(
			"first replacement open failed: %v",
			err,
		)
	}

	if openedFirst != firstSession {
		t.Fatal(
			"first replacement returned wrong session",
		)
	}

	if got := firstClose.count(); got != 0 {
		t.Fatalf(
			"first replacement closed immediately: calls=%d",
			got,
		)
	}

	openedSecond, err := owner.Open(
		context.Background(),
	)
	if err != nil {
		t.Fatalf(
			"second replacement open failed: %v",
			err,
		)
	}

	if openedSecond != secondSession {
		t.Fatal(
			"second replacement returned wrong session",
		)
	}

	if got := firstClose.count(); got != 1 {
		t.Fatalf(
			"superseded replacement close calls=%d want=1",
			got,
		)
	}

	if got := secondClose.count(); got != 0 {
		t.Fatalf(
			"current replacement closed before shutdown: calls=%d",
			got,
		)
	}

	if err := owner.Close(); err != nil {
		t.Fatalf(
			"owner shutdown failed: %v",
			err,
		)
	}

	if got := secondClose.count(); got != 1 {
		t.Fatalf(
			"current replacement shutdown close calls=%d want=1",
			got,
		)
	}

	// Shutdown must be idempotent.
	if err := owner.Close(); err != nil {
		t.Fatalf(
			"second owner shutdown failed: %v",
			err,
		)
	}

	if got := secondClose.count(); got != 1 {
		t.Fatalf(
			"idempotent shutdown close calls=%d want=1",
			got,
		)
	}
}
