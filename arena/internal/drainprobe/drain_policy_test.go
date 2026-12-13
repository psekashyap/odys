package drainprobe

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestPolicyBounds(t *testing.T) {
	if err := DefaultPolicy.Validate(); err != nil {
		t.Fatalf("the default policy is out of bounds: %v", err)
	}
	for name, p := range map[string]Policy{
		"floor":     {QueueDepthFloor: 101, QueueDepthFactor: 2, RateFactor: 1.5, RateSlackRPS: 2, Lookback: 30 * time.Second},
		"factor 5+": {QueueDepthFloor: 5, QueueDepthFactor: 5.5, RateFactor: 1.5, RateSlackRPS: 2, Lookback: 30 * time.Second},
		"factor":    {QueueDepthFloor: 5, QueueDepthFactor: 0.5, RateFactor: 1.5, RateSlackRPS: 2, Lookback: 30 * time.Second},
		"rate":      {QueueDepthFloor: 5, QueueDepthFactor: 2, RateFactor: 11, RateSlackRPS: 2, Lookback: 30 * time.Second},
		"slack":     {QueueDepthFloor: 5, QueueDepthFactor: 2, RateFactor: 1.5, RateSlackRPS: 60.5, Lookback: 30 * time.Second},
		"lookback":  {QueueDepthFloor: 5, QueueDepthFactor: 2, RateFactor: 1.5, RateSlackRPS: 2, Lookback: 5 * time.Second},
		"fraction":  {QueueDepthFloor: 5, QueueDepthFactor: 2, RateFactor: 1.5, RateSlackRPS: 2, Lookback: 30500 * time.Millisecond},
		"long look": {QueueDepthFloor: 5, QueueDepthFactor: 2, RateFactor: 1.5, RateSlackRPS: 2, Lookback: 301 * time.Second},
	} {
		if err := p.Validate(); err == nil {
			t.Errorf("%s admitted", name)
		}
	}
}

type oneQuery struct{ got string }

func (q *oneQuery) Scalar(_ context.Context, query string, _ time.Time) (float64, bool, error) {
	q.got = query

	return 42, true, nil
}

// B is the median of the guard's own internal_http_rps over the baseline.
func TestBaselineMedianInternalRPSQuery(t *testing.T) {
	q := &oneQuery{}
	t0 := time.Unix(1_800_000_000, 0)
	b, ok, err := BaselineMedianInternalRPS(context.Background(), q, "arena-ep-x", t0, t0.Add(4*time.Minute))
	if err != nil || !ok || b != 42 {
		t.Fatal(err)
	}
	if q.got != `quantile_over_time(0.5, (sum(rate(http_requests_total{namespace="arena-ep-x"}[30s])))[240s:5s])` {
		t.Fatalf("query %s", q.got)
	}
	if _, _, err := BaselineMedianInternalRPS(context.Background(), q, "arena-ep-x", t0, t0); err == nil || !strings.Contains(err.Error(), "baseline window") {
		t.Fatalf("empty window: %v", err)
	}
}

// The caps are strictly inside the guard ceilings (500 queue, 300 rps).
func TestPolicyCapsInsideTheGuard(t *testing.T) {
	if MaxQueueDepthFloor != 0.2*500 || MaxRateSlackRPS != 0.2*300 || MaxPolicyFactor != 5 || MaxLookback != 300*time.Second {
		t.Fatal("drain caps are not 0.2 x the guard ceilings / 5 / 300 s")
	}
	if l := (Policy{QueueDepthFloor: 5, QueueDepthFactor: 2, RateFactor: 1.5, RateSlackRPS: 2, Lookback: 30 * time.Second}).LooserThan(DefaultPolicy); len(l) != 0 {
		t.Fatalf("the default is looser than itself: %v", l)
	}
	if l := (Policy{QueueDepthFloor: 6, QueueDepthFactor: 1, RateFactor: 1.6, RateSlackRPS: 1, Lookback: 20 * time.Second}).LooserThan(DefaultPolicy); len(l) != 3 {
		t.Fatalf("looser fields %v", l)
	}
}
