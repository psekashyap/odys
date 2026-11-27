package queue

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/redis/go-redis/v9"
)

type RawMessage struct {
	ID     string
	Values map[string]any
}

// Store is the minimal Redis Streams surface Arena needs.
// Keeping go-redis command objects behind this boundary makes queue semantics
// deterministic and unit-testable without weakening real Redis integration.
type Store interface {
	Add(context.Context, string, map[string]any) (string, error)
	ReadGroup(
		context.Context,
		string,
		string,
		string,
		int64,
		time.Duration,
	) ([]RawMessage, error)
	Ack(context.Context, string, string, ...string) (int64, error)
	CreateGroup(context.Context, string, string, string) error
	Len(context.Context, string) (int64, error)
}

// GroupBacklogStore is an optional capability used only where a consumer
// group exists. It reports work outstanding for that group rather than the
// Redis Stream's retained history length.
type GroupBacklogStore interface {
	GroupBacklog(
		context.Context,
		string,
		string,
	) (int64, error)
}

// PendingRecoveryStore is optional. RedisStore implements it with XAUTOCLAIM,
// allowing a restarted consumer to recover stale entries from the group's PEL
// without expanding the minimal Store interface required by unit-test fakes.
type PendingRecoveryStore interface {
	RecoverPending(
		context.Context,
		string,
		string,
		string,
		time.Duration,
		int64,
	) ([]RawMessage, error)
}

type RedisStore struct {
	client *redis.Client
}

func NewRedisStore(client *redis.Client) *RedisStore {
	return &RedisStore{client: client}
}

func (s *RedisStore) Add(
	ctx context.Context,
	stream string,
	values map[string]any,
) (string, error) {
	return s.client.XAdd(ctx, &redis.XAddArgs{
		Stream: stream,
		Values: values,
	}).Result()
}

func (s *RedisStore) ReadGroup(
	ctx context.Context,
	group string,
	consumer string,
	stream string,
	count int64,
	block time.Duration,
) ([]RawMessage, error) {
	result, err := s.client.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    group,
		Consumer: consumer,
		Streams:  []string{stream, ">"},
		Count:    count,
		Block:    block,
	}).Result()

	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var messages []RawMessage

	for _, streamResult := range result {
		for _, message := range streamResult.Messages {
			messages = append(messages, RawMessage{
				ID:     message.ID,
				Values: message.Values,
			})
		}
	}

	return messages, nil
}

func (s *RedisStore) RecoverPending(
	ctx context.Context,
	group string,
	consumer string,
	stream string,
	minIdle time.Duration,
	count int64,
) ([]RawMessage, error) {
	messages, _, err := s.client.XAutoClaim(
		ctx,
		&redis.XAutoClaimArgs{
			Stream:   stream,
			Group:    group,
			Consumer: consumer,
			MinIdle:  minIdle,
			Start:    "0-0",
			Count:    count,
		},
	).Result()

	if errors.Is(err, redis.Nil) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	result := make(
		[]RawMessage,
		0,
		len(messages),
	)

	for _, message := range messages {
		result = append(
			result,
			RawMessage{
				ID:     message.ID,
				Values: message.Values,
			},
		)
	}

	return result, nil
}

func (s *RedisStore) Ack(
	ctx context.Context,
	stream string,
	group string,
	ids ...string,
) (int64, error) {
	return s.client.XAck(ctx, stream, group, ids...).Result()
}

func (s *RedisStore) CreateGroup(
	ctx context.Context,
	stream string,
	group string,
	start string,
) error {
	return s.client.XGroupCreateMkStream(
		ctx,
		stream,
		group,
		start,
	).Err()
}

func (s *RedisStore) Len(
	ctx context.Context,
	stream string,
) (int64, error) {
	return s.client.XLen(ctx, stream).Result()
}

func (s *RedisStore) GroupBacklog(
	ctx context.Context,
	stream string,
	group string,
) (int64, error) {
	groups, err := s.client.XInfoGroups(ctx, stream).Result()
	if err != nil {
		return 0, err
	}

	for _, info := range groups {
		if info.Name != group {
			continue
		}

		pending := info.Pending
		if pending < 0 {
			pending = 0
		}

		// Redis may report lag as -1 when it cannot currently determine it.
		// Never export an unknown value as a negative Prometheus gauge.
		lag := info.Lag
		if lag < 0 {
			lag = 0
		}

		if lag > math.MaxInt64-pending {
			return 0, fmt.Errorf("consumer group backlog overflow")
		}

		return pending + lag, nil
	}

	return 0, fmt.Errorf("consumer group not found")
}
