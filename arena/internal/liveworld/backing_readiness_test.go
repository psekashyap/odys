package liveworld

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func TestBackingReadinessWindowCoversTheStartupProbe(t *testing.T) {
	for provider, want := range map[string]time.Duration{
		"rabbitmq":      120 * time.Second, // startup 30 x 2 s = 60 s + 60 s margin
		"kafka":         150 * time.Second, // startup 45 x 2 s = 90 s + 60 s margin
		"redis_streams": 120 * time.Second, // no startup probe: the 120 s floor
		"unknown":       120 * time.Second,
	} {
		if got := backingReadinessWindow(provider); got != want {
			t.Fatalf("backingReadinessWindow(%s) = %s, want %s", provider, got, want)
		}
	}

	// every provider with a rendered startup probe waits at least its
	// allowance plus the margin, and never less than the floor
	for provider, probe := range worldgen.BackingStartupProbes {
		w := backingReadinessWindow(provider)
		if w < probe.Allowance()+backingReadinessMargin || w < minBackingReadinessWindow {
			t.Fatalf("%s window %s does not cover its startup allowance %s + margin %s (floor %s)",
				provider, w, probe.Allowance(), backingReadinessMargin, minBackingReadinessWindow)
		}
	}

	// the deploy's per-queue budget is far shorter than the window: the lookup
	// must not run under it (verifyAsyncExpectation resolves under ctx)
	if defaultAsyncQualificationTimeout >= backingReadinessWindow("rabbitmq") {
		t.Fatalf("the per-queue timeout %s is no longer shorter than the window: revisit", defaultAsyncQualificationTimeout)
	}
}

func notUsable(n int) error {
	return fmt.Errorf("backing resource mq-rabbit-001 has %d usable RabbitMQ pods; want exactly 1: %w", n, errBackingPodNotUsable)
}

func TestBackingPodLookupWaitsForOneUsablePod(t *testing.T) {
	v := kubectlAsyncQualificationVerifier{backingWindow: 5 * time.Second, pollInterval: time.Millisecond}
	calls := 0
	pod, err := v.waitForUsableBackingPod(context.Background(), "rabbitmq", "mq-rabbit-001",
		func(context.Context) (string, error) {
			calls++
			if calls < 4 {
				return "", notUsable(0)
			}
			return "mq-rabbit-001-abc", nil
		})
	if err != nil || pod != "mq-rabbit-001-abc" || calls != 4 {
		t.Fatalf("pod=%q err=%v calls=%d, want the pod on the 4th lookup", pod, err, calls)
	}
}

func TestBackingPodLookupGivesUpAtTheWindow(t *testing.T) {
	v := kubectlAsyncQualificationVerifier{backingWindow: 30 * time.Millisecond, pollInterval: time.Millisecond}
	calls := 0
	start := time.Now()
	_, err := v.waitForUsableBackingPod(context.Background(), "rabbitmq", "mq-rabbit-001",
		func(context.Context) (string, error) {
			calls++
			return "", notUsable(0)
		})
	if err == nil || !errors.Is(err, errBackingPodNotUsable) ||
		!strings.Contains(err.Error(), "has 0 usable RabbitMQ pods; want exactly 1") ||
		!strings.Contains(err.Error(), "rabbitmq backing readiness window for mq-rabbit-001") {
		t.Fatalf("err=%v, want the last lookup's refusal and the window", err)
	}
	if calls < 2 || time.Since(start) < 30*time.Millisecond {
		t.Fatalf("gave up after %d lookups in %s, before the window closed", calls, time.Since(start))
	}
}

func TestBackingPodLookupFailsAtOnceOnAnotherError(t *testing.T) {
	v := kubectlAsyncQualificationVerifier{backingWindow: 5 * time.Second, pollInterval: time.Millisecond}
	calls := 0
	boom := errors.New("query Kubernetes pods: forbidden")
	_, err := v.waitForUsableBackingPod(context.Background(), "kafka", "mq-kafka-001",
		func(context.Context) (string, error) {
			calls++
			return "", boom
		})
	if !errors.Is(err, boom) || calls != 1 {
		t.Fatalf("err=%v calls=%d, want the kubectl error after one lookup", err, calls)
	}
}

func TestBackingPodLookupStopsWithTheCaller(t *testing.T) {
	v := kubectlAsyncQualificationVerifier{backingWindow: time.Minute, pollInterval: time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := v.waitForUsableBackingPod(ctx, "rabbitmq", "mq-rabbit-001",
		func(context.Context) (string, error) { return "", notUsable(0) })
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("err=%v after %s, want a refusal when the caller's context ends", err, time.Since(start))
	}
}

func rabbitPods(ready bool) string {
	return fmt.Sprintf(`{"items":[{"metadata":{"name":"mq-rabbit-001-5k6km"},"status":{"phase":"Running",`+
		`"containerStatuses":[{"name":"rabbitmq","ready":%t}]}}]}`, ready)
}

// Live 2026-12-10 ep-56ceaff3b4a5fab3e82c: the RabbitMQ pod was Running but not
// Ready (its exec readiness probe timed out) at the one lookup, and the deploy
// failed. Now the lookup waits for it.
func TestRabbitMQPodResolutionWaitsForReadiness(t *testing.T) {
	runner := &day4AScriptedKubectlRunner{responses: []day4AScriptedKubectlResponse{
		{stdout: rabbitPods(false)}, {stdout: rabbitPods(false)}, {stdout: rabbitPods(true)},
	}}
	v := kubectlAsyncQualificationVerifier{runner: runner, backingWindow: 5 * time.Second, pollInterval: time.Millisecond}
	pod, err := v.resolveRabbitMQPod(context.Background(), "arena-ep-x", "mq-rabbit-001")
	if err != nil || pod != "mq-rabbit-001-5k6km" || len(runner.calls) != 3 {
		t.Fatalf("pod=%q err=%v lookups=%d, want the pod once it is Ready (3 lookups)", pod, err, len(runner.calls))
	}
}

func TestConsumerSettleWindowCoversABackoffRestart(t *testing.T) {
	v := kubectlAsyncQualificationVerifier{}
	for provider, want := range map[string]time.Duration{
		"rabbitmq":      120 * time.Second,
		"redis_streams": 120 * time.Second,
	} {
		if got := v.consumerSettleWindow(provider, defaultAsyncQualificationTimeout); got != want {
			t.Fatalf("consumerSettleWindow(%s, %s) = %s, want %s", provider, defaultAsyncQualificationTimeout, got, want)
		}
	}
	// the largest CrashLoopBackOff step a consumer restart can wait inside the
	// backing readiness window (10, 20, 40, 80 s) plus a container start fits
	if w := v.consumerSettleWindow("rabbitmq", defaultAsyncQualificationTimeout); w < 80*time.Second+30*time.Second {
		t.Fatalf("settle window %s does not cover an 80 s backoff restart plus start", w)
	}
	if got := v.consumerSettleWindow("rabbitmq", 200*time.Second); got != 200*time.Second {
		t.Fatalf("a longer configured timeout must win: got %s", got)
	}
	if got := (kubectlAsyncQualificationVerifier{backingWindow: 30 * time.Millisecond}).consumerSettleWindow("rabbitmq", time.Millisecond); got != 30*time.Millisecond {
		t.Fatalf("test override: got %s", got)
	}
}

// lateConsumerBroker: the RabbitMQ pod is usable, queue-001 has no consumer for
// the first noConsumer list_queues reads (each taking delay), then one. With
// blockConsumers, list_consumers blocks until its context closes.
type lateConsumerBroker struct {
	noConsumer     int
	delay          time.Duration
	blockConsumers bool
	queueReads     int
}

func (b *lateConsumerBroker) Run(ctx context.Context, args ...string) (kubectlResult, error) {
	joined := strings.Join(args, " ")
	switch {
	case len(args) > 0 && args[0] == "get":
		return kubectlResult{Stdout: []byte(rabbitPods(true))}, nil
	case strings.Contains(joined, "rabbitmq-diagnostics"):
		return kubectlResult{}, nil
	case strings.Contains(joined, "list_queues"):
		b.queueReads++
		time.Sleep(b.delay)
		if b.queueReads <= b.noConsumer {
			return kubectlResult{Stdout: []byte("queue-001\t0\t0\t0\n")}, nil
		}
		return kubectlResult{Stdout: []byte("queue-001\t1\t0\t0\n")}, nil
	case strings.Contains(joined, "list_consumers"):
		if b.blockConsumers {
			<-ctx.Done()
			return kubectlResult{}, fmt.Errorf("kubectl command canceled: %w", ctx.Err())
		}
		return kubectlResult{Stdout: []byte("queue-001\t<rabbit@node.1.1>\tsvc-017\ttrue\t1\t[]\n")}, nil
	}
	return kubectlResult{}, fmt.Errorf("unexpected kubectl call: %v", args)
}

var lateExpectation = asyncExpectation{Provider: "rabbitmq", Queue: "queue-001", Consumer: "svc-017", BackingResource: "mq-rabbit-001"}

// Live 2026-12-10 F04 ep-1592c51639249234f770: the consumer registered only
// after the per-queue budget (10 s); it now has the settle window.
func TestRabbitMQConsumerRegisteringAfterThePerQueueBudgetSettles(t *testing.T) {
	b := &lateConsumerBroker{noConsumer: 6, delay: 10 * time.Millisecond}
	v := kubectlAsyncQualificationVerifier{runner: b, backingWindow: 5 * time.Second, pollInterval: time.Millisecond}
	if err := v.verifyAsyncExpectation(context.Background(), "arena-ep-x", "rabbitmq", lateExpectation, 20*time.Millisecond); err != nil {
		t.Fatalf("a consumer registering after the 20 ms budget but inside the settle window must settle: %v", err)
	}
}

// The window closing during rabbitmqctl list_consumers reports what was last
// observed, not the canceled command.
func TestRabbitMQSettleDeadlineDuringAnExecReportsTheLastReason(t *testing.T) {
	b := &lateConsumerBroker{noConsumer: 1, blockConsumers: true}
	v := kubectlAsyncQualificationVerifier{runner: b, backingWindow: 50 * time.Millisecond, pollInterval: time.Millisecond}
	err := v.verifyAsyncExpectation(context.Background(), "arena-ep-x", "rabbitmq", lateExpectation, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "did not settle") || !strings.Contains(err.Error(), "queue has no consumers") ||
		strings.Contains(err.Error(), "inspect RabbitMQ consumers") || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a did-not-settle error naming the last reason", err)
	}
}
