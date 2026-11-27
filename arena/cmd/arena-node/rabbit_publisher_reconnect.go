package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

type rabbitReconnectablePublishSession interface {
	PublishConfirmed(
		context.Context,
		string,
		string,
		amqp.Table,
		[]byte,
	) error

	NeedsReconnect() bool
}

type rabbitPublishSessionOpener func(
	context.Context,
) (rabbitReconnectablePublishSession, error)

type rabbitRecoveringPublishSession struct {
	mu sync.Mutex

	session rabbitReconnectablePublishSession
	opener  rabbitPublishSessionOpener
}

func newRabbitRecoveringPublishSession(
	session rabbitReconnectablePublishSession,
	opener rabbitPublishSessionOpener,
) *rabbitRecoveringPublishSession {
	return &rabbitRecoveringPublishSession{
		session: session,
		opener:  opener,
	}
}

func (s *rabbitRecoveringPublishSession) PublishConfirmed(
	ctx context.Context,
	queueName string,
	eventID string,
	headers amqp.Table,
	payload []byte,
) error {
	if s == nil {
		return fmt.Errorf(
			"RabbitMQ recovering publish session is required",
		)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.session == nil {
		return fmt.Errorf(
			"RabbitMQ publish session is required",
		)
	}

	err := s.session.PublishConfirmed(
		ctx,
		queueName,
		eventID,
		headers,
		payload,
	)
	if err == nil {
		return nil
	}

	return s.recoverAfterFailedPublish(ctx, err)
}

// rabbitPoisonPublisher is the DLQ capability of a publish session
// (arenaqueue.AMQPPublishSession implements it).
type rabbitPoisonPublisher interface {
	PublishPoisonConfirmed(
		context.Context,
		string,
		amqp.Table,
		[]byte,
	) error
}

// rabbitDLQPublisher is what the RabbitMQ consumer runner needs for its
// poison/DLQ path: the same confirmed-publish surface as the application
// publisher plus poison publishing.
type rabbitDLQPublisher interface {
	PublishConfirmed(
		context.Context,
		string,
		string,
		amqp.Table,
		[]byte,
	) error
	rabbitPoisonPublisher
}

var _ rabbitDLQPublisher = (*rabbitRecoveringPublishSession)(nil)

// PublishPoisonConfirmed is the consumer's DLQ publish through the same
// recovering session (and reconnect owner) as the application publisher: a
// failure on a session that needs reconnecting replaces the session for the
// next publish, and the failed poison message is never replayed here (the
// consumer leaves it unacknowledged, so the broker redelivers it).
func (s *rabbitRecoveringPublishSession) PublishPoisonConfirmed(
	ctx context.Context,
	queueName string,
	headers amqp.Table,
	payload []byte,
) error {
	if s == nil {
		return fmt.Errorf(
			"RabbitMQ recovering publish session is required",
		)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.session == nil {
		return fmt.Errorf(
			"RabbitMQ publish session is required",
		)
	}

	poison, ok := s.session.(rabbitPoisonPublisher)
	if !ok {
		return fmt.Errorf(
			"RabbitMQ publish session cannot publish poison messages",
		)
	}

	err := poison.PublishPoisonConfirmed(
		ctx,
		queueName,
		headers,
		payload,
	)
	if err == nil {
		return nil
	}

	return s.recoverAfterFailedPublish(ctx, err)
}

// recoverAfterFailedPublish runs with s.mu held after a failed publish and
// always returns that failure.
func (s *rabbitRecoveringPublishSession) recoverAfterFailedPublish(
	ctx context.Context,
	err error,
) error {
	// Publisher-confirm failure can leave settlement indeterminate.
	// Never replay the failed event automatically. Reconnect prepares
	// the publisher for a subsequent event only.
	if !s.session.NeedsReconnect() {
		return err
	}

	if s.opener == nil {
		return errors.Join(
			err,
			fmt.Errorf(
				"RabbitMQ publisher reconnect opener is required",
			),
		)
	}

	replacement, reconnectErr := s.opener(ctx)
	if reconnectErr != nil {
		return errors.Join(
			err,
			fmt.Errorf(
				"reconnect RabbitMQ publisher: %w",
				reconnectErr,
			),
		)
	}
	if replacement == nil {
		return errors.Join(
			err,
			fmt.Errorf(
				"reconnect RabbitMQ publisher returned no session",
			),
		)
	}

	s.session = replacement

	return err
}

type rabbitPublisherOwnedSession struct {
	session rabbitReconnectablePublishSession
	close   func() error

	closeOnce sync.Once
	closeErr  error
}

func (s *rabbitPublisherOwnedSession) Close() error {
	if s == nil {
		return nil
	}

	s.closeOnce.Do(
		func() {
			if s.close != nil {
				s.closeErr = s.close()
			}
		},
	)

	return s.closeErr
}

type rabbitPublisherOwnedOpener func(
	context.Context,
) (*rabbitPublisherOwnedSession, error)

func rabbitPublisherReconnectPolicy() startupRetryPolicy {
	return startupRetryPolicy{
		MaxAttempts:    3,
		AttemptTimeout: 250 * time.Millisecond,
		Backoff:        100 * time.Millisecond,
	}
}

func rabbitPublisherRetryingOpener(
	policy startupRetryPolicy,
	opener rabbitPublisherOwnedOpener,
) rabbitPublisherOwnedOpener {
	return func(
		ctx context.Context,
	) (*rabbitPublisherOwnedSession, error) {
		if ctx == nil {
			return nil, fmt.Errorf(
				"RabbitMQ publisher reconnect context is required",
			)
		}
		if opener == nil {
			return nil, fmt.Errorf(
				"RabbitMQ publisher reconnect opener is required",
			)
		}

		var opened *rabbitPublisherOwnedSession

		err := retryStartupDependency(
			ctx,
			policy,
			func(
				attemptCtx context.Context,
			) error {
				candidate, openErr := opener(
					attemptCtx,
				)
				if openErr != nil {
					if candidate != nil {
						_ = candidate.Close()
					}
					return openErr
				}

				if candidate == nil ||
					candidate.session == nil {
					if candidate != nil {
						_ = candidate.Close()
					}

					return fmt.Errorf(
						"RabbitMQ publisher reconnect returned no session",
					)
				}

				opened = candidate
				return nil
			},
		)
		if err != nil {
			return nil, err
		}

		if opened == nil {
			return nil, fmt.Errorf(
				"RabbitMQ publisher reconnect completed without resources",
			)
		}

		return opened, nil
	}
}

type rabbitPublisherReconnectOwner struct {
	mu sync.Mutex

	opener  rabbitPublisherOwnedOpener
	current *rabbitPublisherOwnedSession

	cleanupErr error
	closed     bool
}

func newRabbitPublisherReconnectOwner(
	opener rabbitPublisherOwnedOpener,
) *rabbitPublisherReconnectOwner {
	return &rabbitPublisherReconnectOwner{
		opener: opener,
	}
}

func (o *rabbitPublisherReconnectOwner) Open(
	ctx context.Context,
) (rabbitReconnectablePublishSession, error) {
	if o == nil {
		return nil, fmt.Errorf(
			"RabbitMQ publisher reconnect owner is required",
		)
	}

	o.mu.Lock()
	defer o.mu.Unlock()

	if o.closed {
		return nil, fmt.Errorf(
			"RabbitMQ publisher reconnect owner is closed",
		)
	}
	if o.opener == nil {
		return nil, fmt.Errorf(
			"RabbitMQ publisher reconnect opener is required",
		)
	}

	opened, err := o.opener(ctx)
	if err != nil {
		if opened != nil {
			o.cleanupErr = errors.Join(
				o.cleanupErr,
				opened.Close(),
			)
		}
		return nil, err
	}

	if opened == nil ||
		opened.session == nil {
		if opened != nil {
			o.cleanupErr = errors.Join(
				o.cleanupErr,
				opened.Close(),
			)
		}

		return nil, fmt.Errorf(
			"RabbitMQ publisher reconnect returned no session",
		)
	}

	previous := o.current
	o.current = opened

	if previous != nil {
		o.cleanupErr = errors.Join(
			o.cleanupErr,
			previous.Close(),
		)
	}

	return opened.session, nil
}

func (o *rabbitPublisherReconnectOwner) Close() error {
	if o == nil {
		return nil
	}

	o.mu.Lock()
	defer o.mu.Unlock()

	if o.closed {
		return o.cleanupErr
	}

	o.closed = true

	if o.current != nil {
		o.cleanupErr = errors.Join(
			o.cleanupErr,
			o.current.Close(),
		)
		o.current = nil
	}

	return o.cleanupErr
}

func newRabbitPublisherReconnectOwnerForRuntime(
	getenv func(string) string,
) *rabbitPublisherReconnectOwner {
	rawOpener := func(
		ctx context.Context,
	) (*rabbitPublisherOwnedSession, error) {
		resources, err := openRabbitQueue(
			ctx,
			getenv,
		)
		if err != nil {
			if resources != nil {
				_ = resources.Close()
			}
			return nil, err
		}

		if resources == nil ||
			resources.publishSession == nil {
			if resources != nil {
				_ = resources.Close()
			}

			return nil, fmt.Errorf(
				"RabbitMQ publisher reconnect opened no publish session",
			)
		}

		return &rabbitPublisherOwnedSession{
			session: resources.publishSession,
			close:   resources.Close,
		}, nil
	}

	return newRabbitPublisherReconnectOwner(
		rabbitPublisherRetryingOpener(
			rabbitPublisherReconnectPolicy(),
			rawOpener,
		),
	)
}
