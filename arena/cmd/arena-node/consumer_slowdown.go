package main

import (
	"context"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/intervention"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
)

// consumerDelayer is the per-message consumer hook of the runtime
// intervention registry.
type consumerDelayer interface {
	Consumer(slot string) time.Duration
}

var _ consumerDelayer = (*intervention.Registry)(nil)

// slowdownConsumerRunner wraps the RabbitMQ queue consumer runner and delays
// each delivery inside the handler, before the business handler runs, while a
// CONSUMER_SLOWDOWN intervention is active on the queue's local slot. The
// delivery is acknowledged only after the handler returns, so the delay
// constrains consumer throughput. It is a consumer/handler-path slowdown, not a
// RabbitMQ broker slowdown: it never touches the AMQP channel, QoS, consumer
// tags, acknowledgements, reconnect logic or the queue, and the delay is
// context-aware so shutdown is never blocked.
//
// Kafka does NOT use this wrapper: its slowdown is the franz-go fetch pause.
//
// UNVERIFIED(F-RABBIT-CONSUMER-SLOWDOWN): provider plumbing implemented but never
// executed against a real broker. Registry-disabled until post-DAY4_FINAL qualification.
type slowdownConsumerRunner struct {
	inner queueConsumerRunner
	hook  consumerDelayer
	slots config.SlotAssignments
	sleep func(context.Context, time.Duration) error
}

func newSlowdownConsumerRunner(
	inner queueConsumerRunner,
	hook consumerDelayer,
	slots config.SlotAssignments,
) *slowdownConsumerRunner {
	return &slowdownConsumerRunner{inner: inner, hook: hook, slots: slots, sleep: sleepContext}
}

func (r *slowdownConsumerRunner) Run(
	ctx context.Context,
	cfg config.ConsumerConfig,
	handler arenaqueue.Handler,
) error {
	slot, ok := r.slots.QueueSlot(cfg.Queue)
	if !ok {
		return r.inner.Run(ctx, cfg, handler)
	}

	wrapped := func(hctx context.Context, msg arenaqueue.Message) error {
		if delay := r.hook.Consumer(slot); delay > 0 {
			if err := r.sleep(hctx, delay); err != nil {
				return err
			}
		}

		return handler(hctx, msg)
	}

	return r.inner.Run(ctx, cfg, wrapped)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
