package readiness

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// D6-PCR-03: the first semantic probe waits until workloads and Service
// routes have been continuously ready for RouteSettle.

type d6pcRouteSequenceChecker struct {
	mu sync.Mutex

	// routable[i] is whether every route is ready at check i; the last
	// value repeats.
	routable []bool
	checks   int
	readyAt  []time.Time
}

func (c *d6pcRouteSequenceChecker) Check(context.Context, string) (KubernetesStatus, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	index := c.checks
	if index >= len(c.routable) {
		index = len(c.routable) - 1
	}
	c.checks++

	status := KubernetesStatus{
		ExpectedWorkloads: 2,
		ReadyWorkloads:    2,
		RoutesVerified:    true,
		ExpectedRoutes:    2,
		RoutableRoutes:    1,
	}

	if c.routable[index] {
		status.RoutableRoutes = 2
		c.readyAt = append(c.readyAt, time.Now())
	} else {
		c.readyAt = nil
	}

	return status, nil
}

type d6pcTimedProber struct {
	mu     sync.Mutex
	probes []time.Time
}

func (p *d6pcTimedProber) Probe(context.Context, string, string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.probes = append(p.probes, time.Now())

	return nil
}

func TestD6PCR03ProbeWaitsForContinuousRouteSettle(t *testing.T) {
	const settle = 80 * time.Millisecond

	// Routes become ready, flap back, then stay ready: the settle must
	// restart at the flap.
	checker := &d6pcRouteSequenceChecker{routable: []bool{false, true, true, false, true}}
	prober := &d6pcTimedProber{}

	_, err := Wait(context.Background(), checker, prober, "arena-d6pcr03", "svc-001", Options{
		Timeout: 5 * time.Second, PollInterval: 5 * time.Millisecond, ProbeTimeout: time.Second, RouteSettle: settle,
	})
	if err != nil {
		t.Fatalf("readiness failed: %v", err)
	}

	if len(prober.probes) != 1 || len(checker.readyAt) == 0 {
		t.Fatalf("probes=%d readyChecks=%d", len(prober.probes), len(checker.readyAt))
	}

	if waited := prober.probes[0].Sub(checker.readyAt[0]); waited < settle {
		t.Fatalf("first probe %s after the routes last became ready; want at least %s", waited, settle)
	}
}

func TestD6PCR03RouteSettleAndStatusValidation(t *testing.T) {
	for name, options := range map[string]Options{
		"negative":         {Timeout: time.Second, PollInterval: time.Millisecond, ProbeTimeout: time.Millisecond, RouteSettle: -1},
		"at_least_timeout": {Timeout: time.Second, PollInterval: time.Millisecond, ProbeTimeout: time.Millisecond, RouteSettle: time.Second},
	} {
		if err := options.validate(); err == nil || !strings.Contains(err.Error(), "route settle") {
			t.Fatalf("%s RouteSettle accepted: %v", name, err)
		}
	}

	for name, status := range map[string]KubernetesStatus{
		"routable_exceeds_expected": {ExpectedWorkloads: 1, RoutesVerified: true, ExpectedRoutes: 1, RoutableRoutes: 2},
		"unverified_counts":         {ExpectedWorkloads: 1, ExpectedRoutes: 1},
	} {
		if err := status.validate(); err == nil {
			t.Fatalf("%s status accepted", name)
		}
	}

	notRoutable := KubernetesStatus{ExpectedWorkloads: 1, ReadyWorkloads: 1, RoutesVerified: true, ExpectedRoutes: 2, RoutableRoutes: 1}
	if notRoutable.fullyReady() {
		t.Fatal("a world with an unroutable Service is fully ready")
	}
}
