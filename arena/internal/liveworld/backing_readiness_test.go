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
