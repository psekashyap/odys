package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/traffic"
)

// Open-loop arrivals. The generator must offer the configured arrival rate whatever the
// world does with it. V6's loop slept an interval and then sent one request
// synchronously, so a slow world reduced the offered load instead of showing
// up as slow: the audit's world planned 10 rps, ran a ramp at ~3.8 rps, and
// dropped a further ~45% under lock contention.

type slowSender struct {
	delay time.Duration

	mu   sync.Mutex
	sent int
}

func (s *slowSender) Send(ctx context.Context, _ string) error {
	timer := time.NewTimer(s.delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
	s.mu.Lock()
	s.sent++
	s.mu.Unlock()

	return nil
}

func (s *slowSender) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.sent
}

func steadyConfig(rps int) traffic.Config {
	return traffic.Config{
		Profile:                   "steady",
		BaselineUtilizationTarget: 0.35,
		EntryServices:             []string{"svc-004"},
		RequestsPerSecond:         rps,
		BurstMultiplier:           1,
	}
}

// TestOfferedRateSurvivesASlowWorld is the coordinated-omission regression.
// Each request takes far longer than one arrival interval; the number of
// requests DISPATCHED across the run must still follow the schedule, which
// only an open-loop generator does.
func TestOfferedRateSurvivesASlowWorld(t *testing.T) {
	const (
		rps   = 50
		run   = 400 * time.Millisecond
		delay = 200 * time.Millisecond // 10 arrival intervals
	)
	sender := &slowSender{delay: delay}

	ctx, cancel := context.WithTimeout(context.Background(), run)
	defer cancel()
	start := time.Now()
	if err := runTraffic(ctx, steadyConfig(rps), sender); err != nil {
		t.Fatalf("run: %v", err)
	}
	elapsed := time.Since(start)

	// Every dispatched request completes (runTraffic waits for them), so the
	// completed count is the dispatched count.
	want := float64(rps) * elapsed.Seconds()
	got := float64(sender.count())
	// V6's closed-loop generator would deliver about elapsed/delay = 2
	// requests here instead of about 20.
	if got < 0.7*want {
		t.Fatalf("dispatched %.0f requests in %s at %d rps, want at least %.0f: the generator's offered load collapsed with the world's latency",
			got, elapsed, rps, 0.7*want)
	}
}

// TestGeneratorBoundsItsOwnConcurrency: open-loop must not mean unbounded.
func TestGeneratorBoundsItsOwnConcurrency(t *testing.T) {
	sender := &countingConcurrency{}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	if err := runTraffic(ctx, steadyConfig(traffic.MaxRequestsPerSecond), sender); err != nil {
		t.Fatalf("run: %v", err)
	}
	if peak := sender.peak(); peak > maxInFlight {
		t.Fatalf("peak in-flight %d exceeds the bound %d", peak, maxInFlight)
	}
}

type countingConcurrency struct {
	mu      sync.Mutex
	current int
	highest int
}

func (c *countingConcurrency) Send(ctx context.Context, _ string) error {
	c.mu.Lock()
	c.current++
	if c.current > c.highest {
		c.highest = c.current
	}
	c.mu.Unlock()

	timer := time.NewTimer(50 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}

	c.mu.Lock()
	c.current--
	c.mu.Unlock()

	return nil
}

func (c *countingConcurrency) peak() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.highest
}

// TestGeneratorStopsPromptlyOnCancellation keeps the episode's own teardown
// bounded: the generator returns once its context is done and leaves no
// request goroutine running behind it.
func TestGeneratorStopsPromptlyOnCancellation(t *testing.T) {
	sender := &slowSender{delay: 50 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() { done <- runTraffic(ctx, steadyConfig(20), sender) }()
	time.Sleep(100 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the generator did not stop after cancellation")
	}
}
