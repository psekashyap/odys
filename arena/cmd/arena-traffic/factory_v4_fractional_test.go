package main

import (
	"context"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/traffic"
)

// Factory-v4 fractional traffic (D7-FV4-004): the driver follows the exact
// arrival schedule of a fractional configuration.

func fractionalSteady(milli int64) traffic.Config {
	return traffic.Config{
		Profile:                   "steady",
		BaselineUtilizationTarget: 0.35,
		EntryServices:             []string{"svc-000"},
		BurstMultiplier:           1,
		RequestsPerSecondMilli:    milli,
	}
}

func runFor(t *testing.T, cfg traffic.Config, d time.Duration) int {
	t.Helper()
	sender := &slowSender{delay: time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	if err := runTraffic(ctx, cfg, sender); err != nil {
		t.Fatalf("run: %v", err)
	}

	return sender.count()
}

// 0.5 rps: the first request is due at 2 s, the second at 4 s. An integer
// generator floors any positive rate to one request per second and would
// already have sent two by 2.6 s.
func TestFractionalDriverHonoursSubOneRPS(t *testing.T) {
	if got := runFor(t, fractionalSteady(500), 2600*time.Millisecond); got != 1 {
		t.Fatalf("0.5 rps for 2.6 s dispatched %d requests, want exactly 1", got)
	}
}

// 12.5 rps: arrivals every 80 ms, exactly; by 1 s the schedule has offered
// floor(12.5) = 12. The driver never runs ahead of the schedule.
func TestFractionalDriverDoesNotOverdrive(t *testing.T) {
	got := runFor(t, fractionalSteady(12_500), time.Second)
	if got > 12 {
		t.Fatalf("12.5 rps for 1 s dispatched %d requests: overdrive beyond the 12 offered", got)
	}
	if got < 11 {
		t.Fatalf("12.5 rps for 1 s dispatched only %d requests", got)
	}
}

// A sub-one-rps schedule waits on one timer per arrival and returns as soon
// as it is cancelled, even with its next arrival seconds away.
func TestFractionalDriverCancellation(t *testing.T) {
	sender := &slowSender{delay: time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- runTraffic(ctx, fractionalSteady(250), sender) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the fractional generator did not stop after cancellation")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("cancellation took %v", elapsed)
	}
	if sender.count() != 0 {
		t.Fatalf("0.25 rps dispatched %d requests in 100 ms", sender.count())
	}
}

// A configuration that carries its rate twice is refused: the integer
// field is never a rounded copy of the fractional one.
func TestFractionalDriverRefusesDoubleRepresentation(t *testing.T) {
	cfg := fractionalSteady(750)
	cfg.RequestsPerSecond = 1
	if err := runTraffic(context.Background(), cfg, &slowSender{}); err == nil {
		t.Fatal("a configuration with both an integer and a fractional rate was run")
	}
}
