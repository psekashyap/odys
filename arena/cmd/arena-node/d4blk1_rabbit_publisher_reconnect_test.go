package main

import (
	"context"
	"errors"
	"sync"
	"testing"

	amqp "github.com/rabbitmq/amqp091-go"
)

type d4blk1PublishSession struct {
	mu sync.Mutex

	calls          int
	eventIDs       []string
	err            error
	needsReconnect bool
}

func (s *d4blk1PublishSession) PublishConfirmed(
	_ context.Context,
	_ string,
	eventID string,
	_ amqp.Table,
	_ []byte,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.calls++
	s.eventIDs = append(s.eventIDs, eventID)

	return s.err
}

func (s *d4blk1PublishSession) NeedsReconnect() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.needsReconnect
}

func (s *d4blk1PublishSession) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.calls
}

func TestD4BLK1RabbitPublisherReconnectsWithoutReplayingIndeterminatePublish(
	t *testing.T,
) {
	staleErr := errors.New("synthetic stale RabbitMQ channel")

	stale := &d4blk1PublishSession{
		err:            staleErr,
		needsReconnect: true,
	}
	fresh := &d4blk1PublishSession{}

	openCalls := 0

	session := newRabbitRecoveringPublishSession(
		stale,
		func(
			context.Context,
		) (rabbitReconnectablePublishSession, error) {
			openCalls++
			return fresh, nil
		},
	)

	firstErr := session.PublishConfirmed(
		context.Background(),
		"orders-events",
		"event-before-reconnect",
		amqp.Table{
			"event_id": "event-before-reconnect",
		},
		[]byte("first"),
	)
	if !errors.Is(firstErr, staleErr) {
		t.Fatalf(
			"first publish error=%v want stale error",
			firstErr,
		)
	}

	if got := stale.callCount(); got != 1 {
		t.Fatalf(
			"stale session calls=%d want=1",
			got,
		)
	}

	if got := fresh.callCount(); got != 0 {
		t.Fatalf(
			"failed event was replayed on replacement session: calls=%d",
			got,
		)
	}

	if openCalls != 1 {
		t.Fatalf(
			"reconnect opens=%d want=1",
			openCalls,
		)
	}

	secondErr := session.PublishConfirmed(
		context.Background(),
		"orders-events",
		"event-after-reconnect",
		amqp.Table{
			"event_id": "event-after-reconnect",
		},
		[]byte("second"),
	)
	if secondErr != nil {
		t.Fatalf(
			"publish after reconnect failed: %v",
			secondErr,
		)
	}

	if got := stale.callCount(); got != 1 {
		t.Fatalf(
			"stale session reused after reconnect: calls=%d",
			got,
		)
	}

	if got := fresh.callCount(); got != 1 {
		t.Fatalf(
			"replacement session calls=%d want=1",
			got,
		)
	}

	if openCalls != 1 {
		t.Fatalf(
			"reconnect opens after healthy publish=%d want=1",
			openCalls,
		)
	}
}

func TestD4BLK1RabbitPublisherDoesNotReconnectReusableSession(
	t *testing.T,
) {
	publishErr := errors.New("synthetic reusable publish failure")

	sessionBefore := &d4blk1PublishSession{
		err:            publishErr,
		needsReconnect: false,
	}

	openCalls := 0

	session := newRabbitRecoveringPublishSession(
		sessionBefore,
		func(
			context.Context,
		) (rabbitReconnectablePublishSession, error) {
			openCalls++
			return &d4blk1PublishSession{}, nil
		},
	)

	err := session.PublishConfirmed(
		context.Background(),
		"orders-events",
		"event-reusable-error",
		nil,
		[]byte("payload"),
	)
	if !errors.Is(err, publishErr) {
		t.Fatalf(
			"publish error=%v want=%v",
			err,
			publishErr,
		)
	}

	if openCalls != 0 {
		t.Fatalf(
			"reconnect opens=%d want=0 for reusable session",
			openCalls,
		)
	}
}
