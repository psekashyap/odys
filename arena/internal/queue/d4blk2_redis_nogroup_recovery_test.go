package queue

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
)

type d4blk2NoGroupStore struct {
	mu sync.Mutex

	createStarts []string
	readCalls    int
	acked        int

	recoveryCreateErr error
	delivered         bool
}

func (s *d4blk2NoGroupStore) Add(
	context.Context,
	string,
	map[string]any,
) (string, error) {
	return "dlq-1-0", nil
}

func (s *d4blk2NoGroupStore) CreateGroup(
	_ context.Context,
	_ string,
	_ string,
	start string,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.createStarts = append(
		s.createStarts,
		start,
	)

	if len(s.createStarts) == 1 {
		// Normal startup creation.
		return nil
	}

	// Runtime recreation result.
	return s.recoveryCreateErr
}

func (s *d4blk2NoGroupStore) ReadGroup(
	ctx context.Context,
	_ string,
	_ string,
	_ string,
	_ int64,
	_ time.Duration,
) ([]RawMessage, error) {
	s.mu.Lock()
	s.readCalls++

	if s.readCalls == 1 {
		s.mu.Unlock()

		return nil, errors.New(
			"NOGROUP No such key 'orders_events' " +
				"or consumer group 'svc-worker'",
		)
	}

	groupRecreated := len(s.createStarts) >= 2

	if groupRecreated && !s.delivered {
		s.delivered = true
		s.mu.Unlock()

		return []RawMessage{
			{
				ID: "2-0",
				Values: map[string]any{
					fieldEventID: "evt-after-nogroup",
					fieldPayload: "payload",
				},
			},
		}, nil
	}

	s.mu.Unlock()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()

	case <-time.After(5 * time.Millisecond):
		return nil, nil
	}
}

func (s *d4blk2NoGroupStore) Ack(
	_ context.Context,
	_ string,
	_ string,
	ids ...string,
) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.acked += len(ids)

	return int64(len(ids)), nil
}

func (s *d4blk2NoGroupStore) Len(
	context.Context,
	string,
) (int64, error) {
	return 0, nil
}

func TestD4BLK2RedisNOGROUPRecreatesGroupAndContinues(
	t *testing.T,
) {
	tests := []struct {
		name              string
		recoveryCreateErr error
	}{
		{
			name: "create succeeds",
		},
		{
			name: "concurrent recreation already won",
			recoveryCreateErr: errors.New(
				"BUSYGROUP Consumer Group name already exists",
			),
		},
	}

	for _, tc := range tests {
		tc := tc

		t.Run(tc.name, func(t *testing.T) {
			store := &d4blk2NoGroupStore{
				recoveryCreateErr: tc.recoveryCreateErr,
			}

			runner := NewConsumerRunner(
				store,
				"svc-worker",
			)

			ctx, cancel := context.WithCancel(
				context.Background(),
			)
			defer cancel()

			handled := make(chan struct{}, 1)
			done := make(chan error, 1)

			go func() {
				done <- runner.Run(
					ctx,
					config.ConsumerConfig{
						Queue:       "orders_events",
						Concurrency: 1,
					},
					func(
						context.Context,
						Message,
					) error {
						select {
						case handled <- struct{}{}:
						default:
						}

						return nil
					},
				)
			}()

			select {
			case <-handled:

			case <-time.After(750 * time.Millisecond):
				t.Fatal(
					"consumer did not recover from NOGROUP",
				)
			}

			ackDeadline := time.Now().Add(
				500 * time.Millisecond,
			)

			for {
				store.mu.Lock()
				acked := store.acked
				store.mu.Unlock()

				if acked == 1 {
					break
				}

				if time.Now().After(ackDeadline) {
					t.Fatalf(
						"acked=%d want=1",
						acked,
					)
				}

				time.Sleep(5 * time.Millisecond)
			}

			cancel()

			select {
			case err := <-done:
				if err != nil {
					t.Fatalf(
						"runner returned error: %v",
						err,
					)
				}

			case <-time.After(time.Second):
				t.Fatal(
					"runner did not stop after cancellation",
				)
			}

			store.mu.Lock()
			starts := append(
				[]string(nil),
				store.createStarts...,
			)
			store.mu.Unlock()

			if len(starts) != 2 {
				t.Fatalf(
					"CreateGroup calls=%d want=2; starts=%v",
					len(starts),
					starts,
				)
			}

			for i, start := range starts {
				if start != "0" {
					t.Fatalf(
						"CreateGroup call %d start=%q want=0",
						i+1,
						start,
					)
				}
			}
		})
	}
}

type d4blk2OrdinaryRedisFailureStore struct {
	d4blk2NoGroupStore
}

func (s *d4blk2OrdinaryRedisFailureStore) ReadGroup(
	ctx context.Context,
	_ string,
	_ string,
	_ string,
	_ int64,
	_ time.Duration,
) ([]RawMessage, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()

	default:
		return nil, errors.New(
			"WRONGTYPE Operation against a key holding the wrong kind of value",
		)
	}
}

func TestD4BLK2DoesNotRecreateGroupForNonNOGROUPError(
	t *testing.T,
) {
	store := &d4blk2OrdinaryRedisFailureStore{}

	runner := NewConsumerRunner(
		store,
		"svc-worker",
	)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		250*time.Millisecond,
	)
	defer cancel()

	err := runner.Run(
		ctx,
		config.ConsumerConfig{
			Queue:       "orders_events",
			Concurrency: 1,
		},
		func(
			context.Context,
			Message,
		) error {
			return nil
		},
	)

	if err != nil {
		t.Fatalf(
			"runner returned error: %v",
			err,
		)
	}

	store.mu.Lock()
	createCalls := len(store.createStarts)
	store.mu.Unlock()

	if createCalls != 1 {
		t.Fatalf(
			"CreateGroup calls=%d want=1 for non-NOGROUP error",
			createCalls,
		)
	}
}

type d4blk2PendingNoGroupStore struct {
	d4blk2NoGroupStore

	pendingCalls int
}

func (s *d4blk2PendingNoGroupStore) RecoverPending(
	_ context.Context,
	_ string,
	_ string,
	_ string,
	_ time.Duration,
	_ int64,
) ([]RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.pendingCalls++

	if s.pendingCalls == 1 {
		return nil, errors.New(
			"NOGROUP No such key 'orders_events' " +
				"or consumer group 'svc-worker'",
		)
	}

	return nil, nil
}

func (s *d4blk2PendingNoGroupStore) ReadGroup(
	ctx context.Context,
	_ string,
	_ string,
	_ string,
	_ int64,
	_ time.Duration,
) ([]RawMessage, error) {
	s.mu.Lock()

	groupRecreated := len(s.createStarts) >= 2

	if groupRecreated && !s.delivered {
		s.delivered = true
		s.mu.Unlock()

		return []RawMessage{
			{
				ID: "3-0",
				Values: map[string]any{
					fieldEventID: "evt-after-pending-nogroup",
					fieldPayload: "payload",
				},
			},
		}, nil
	}

	s.mu.Unlock()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()

	case <-time.After(5 * time.Millisecond):
		return nil, nil
	}
}

func TestD4BLK2RedisPendingRecoveryNOGROUPRecreatesGroupAndContinues(
	t *testing.T,
) {
	store := &d4blk2PendingNoGroupStore{}

	runner := NewConsumerRunner(
		store,
		"svc-worker",
	)

	ctx, cancel := context.WithCancel(
		context.Background(),
	)
	defer cancel()

	handled := make(chan struct{}, 1)
	done := make(chan error, 1)

	go func() {
		done <- runner.Run(
			ctx,
			config.ConsumerConfig{
				Queue:       "orders_events",
				Concurrency: 1,
			},
			func(
				context.Context,
				Message,
			) error {
				select {
				case handled <- struct{}{}:
				default:
				}

				return nil
			},
		)
	}()

	select {
	case <-handled:

	case <-time.After(750 * time.Millisecond):
		t.Fatal(
			"consumer did not recover when RecoverPending returned NOGROUP",
		)
	}

	ackDeadline := time.Now().Add(
		500 * time.Millisecond,
	)

	for {
		store.mu.Lock()
		acked := store.acked
		store.mu.Unlock()

		if acked == 1 {
			break
		}

		if time.Now().After(ackDeadline) {
			t.Fatalf(
				"acked=%d want=1",
				acked,
			)
		}

		time.Sleep(5 * time.Millisecond)
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf(
				"runner returned error: %v",
				err,
			)
		}

	case <-time.After(time.Second):
		t.Fatal(
			"runner did not stop after cancellation",
		)
	}

	store.mu.Lock()
	starts := append(
		[]string(nil),
		store.createStarts...,
	)
	pendingCalls := store.pendingCalls
	store.mu.Unlock()

	if pendingCalls < 1 {
		t.Fatalf(
			"RecoverPending calls=%d want>=1",
			pendingCalls,
		)
	}

	if len(starts) != 2 {
		t.Fatalf(
			"CreateGroup calls=%d want=2; starts=%v",
			len(starts),
			starts,
		)
	}

	for i, start := range starts {
		if start != "0" {
			t.Fatalf(
				"CreateGroup call %d start=%q want=0",
				i+1,
				start,
			)
		}
	}
}
