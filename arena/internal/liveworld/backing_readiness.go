package liveworld

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// A backing pod (RabbitMQ, Redis, Kafka) that is not exactly-one-usable is
// waited for, never judged on one snapshot. Live 2026-12-10 (F03 twice, F04
// ep-56ceaff3b4a5fab3e82c): RabbitMQ's exec readiness probe
// (rabbitmq-diagnostics ping, 2 s timeout) timed out while the world started,
// the pod was not Ready for one lookup inside the 10 s per-queue budget, and
// the deploy failed with "0 usable RabbitMQ pods" well inside the 60 s its
// own startup probe allows.
//
// The window is the rendered startup probe's allowance
// (worldgen.BackingStartupProbes) plus backingReadinessMargin, and never less
// than minBackingReadinessWindow: rabbitmq 120 s, kafka 150 s, redis_streams
// 120 s (it renders no probe).
const (
	backingReadinessMargin       = 60 * time.Second
	minBackingReadinessWindow    = 120 * time.Second
	backingReadinessPollInterval = time.Second
)

// errBackingPodNotUsable marks a lookup that found zero or several usable
// pods: the one lookup error that is waited out.
var errBackingPodNotUsable = errors.New("the backing pod is not usable yet")

// backingReadinessWindow is how long a qualification waits for the backing
// resource of provider to have exactly one usable pod.
func backingReadinessWindow(provider string) time.Duration {
	w := worldgen.BackingStartupAllowance(provider) + backingReadinessMargin
	if w < minBackingReadinessWindow {
		w = minBackingReadinessWindow
	}

	return w
}

// waitForUsableBackingPod repeats lookup until it names exactly one usable
// pod, for at most the provider's backing readiness window (v.backingWindow
// overrides it in tests) and never past ctx. Any other lookup error is
// returned at once.
func (v kubectlAsyncQualificationVerifier) waitForUsableBackingPod(
	ctx context.Context,
	provider string,
	backingResource string,
	lookup func(context.Context) (string, error),
) (string, error) {
	window := v.backingWindow
	if window <= 0 {
		window = backingReadinessWindow(provider)
	}

	poll := backingReadinessPollInterval
	if v.pollInterval > 0 && v.pollInterval < poll {
		poll = v.pollInterval
	}

	waitCtx, cancel := context.WithTimeout(ctx, window)
	defer cancel()

	start := time.Now()

	var last error

	for {
		pod, err := lookup(waitCtx)
		if err == nil {
			return pod, nil
		}

		if !errors.Is(err, errBackingPodNotUsable) {
			if last != nil && waitCtx.Err() != nil {
				break // the window closed during a lookup
			}

			return "", err
		}

		last = err

		timer := time.NewTimer(poll)
		select {
		case <-waitCtx.Done():
			timer.Stop()
		case <-timer.C:
			continue
		}

		break
	}

	return "", fmt.Errorf(
		"%w (waited %s of the %s %s backing readiness window for %s)",
		last,
		time.Since(start).Round(time.Second),
		window,
		provider,
		backingResource,
	)
}

// resolveRabbitMQPod waits for the backing resource's one usable RabbitMQ pod.
func (v kubectlAsyncQualificationVerifier) resolveRabbitMQPod(
	ctx context.Context,
	namespace string,
	backingResource string,
) (string, error) {
	return v.waitForUsableBackingPod(
		ctx,
		"rabbitmq",
		backingResource,
		func(waitCtx context.Context) (string, error) {
			return v.resolveRabbitMQPodOnce(waitCtx, namespace, backingResource)
		},
	)
}

// resolveRedisPod waits for the backing resource's one usable Redis pod.
func (v kubectlAsyncQualificationVerifier) resolveRedisPod(
	ctx context.Context,
	namespace string,
	backingResource string,
) (string, error) {
	return v.waitForUsableBackingPod(
		ctx,
		"redis_streams",
		backingResource,
		func(waitCtx context.Context) (string, error) {
			return v.resolveRedisPodOnce(waitCtx, namespace, backingResource)
		},
	)
}

// consumerSettleWindow is how long a RabbitMQ or Redis Streams expectation
// may take to settle (its consumer registered, no DLQ) once the backing pod is
// usable: never less than the backing readiness window. A queue consumer has
// no in-process reconnect (queue_transport.go: it exits for restart), so a
// consumer that started before its broker was ready comes back only on the
// kubelet's CrashLoopBackOff restart (10, 20, 40, 80 s). Live 2026-12-10 (F04
// ep-1592c51639249234f770): the RabbitMQ pod was usable, queue-001 had no
// consumer yet, and the fixed 10 s budget closed during rabbitmqctl
// list_consumers. v.backingWindow overrides it in tests.
func (v kubectlAsyncQualificationVerifier) consumerSettleWindow(provider string, timeout time.Duration) time.Duration {
	window := v.backingWindow
	if window <= 0 {
		window = backingReadinessWindow(provider)
	}

	if timeout > window {
		return timeout
	}

	return window
}
