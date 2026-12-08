package live

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// F01 ep-8f2a8ab6a329a4bcdfb5 (E2, F-POD-CRASH on svc-001): the front door
// svc-000 routes round-robin to [svc-016, svc-001]; svc-001's only call-slot
// caller (svc-021 c0, ~0.2 calls/s) made no call during the ~2 s outage, so
// every effect read over [applied, now) counted no failed call (37 reads,
// NOT_OBSERVED) although the front door's routed call to svc-001 failed (its
// r0 error counter rose by one). Routed calls are now in-world calls of the
// routed-to service, observed per target index.

const routeGate, routeMid = "svc-gate", "svc-mid"

// routedRig is the episode rig plus a front door that routes r0 to
// [svc-cart, svc-mid], and svc-mid, which nothing calls on a call slot.
func routedRig(t *testing.T, routes bool) (*epRig, BoundWorld) {
	t.Helper()
	cfg := episodeTargets()
	cfg.Targets["ep/mid-pods"] = Target{Kind: provider.KindKubernetes, Scope: ScopeEpisode, Deployment: routeMid, Container: epContainer, ReplacementTimeoutSec: 30}
	g := newEpRig(t, cfg)
	g.c.mu.Lock()
	for _, s := range []string{routeGate, routeMid} {
		g.c.services[s] = &epService{images: map[string]string{epContainer: goodImage}, annotations: map[string]string{}}
		g.c.addPodLocked(s, true)
		g.c.calls[s] = map[string]string{}
	}
	g.c.mu.Unlock()
	w := g.c.world()
	if routes {
		w.Routes = map[string]map[string][]string{routeGate: {"r0": {"svc-cart", routeMid}}}
	}

	return g, w
}

// routeTicks drives n seconds of the world: the ordinary call-slot workload
// and one routed front-door request per second, round-robin over r0's
// targets; a routed call fails when its target has no Ready pod.
func routeTicks(g *epRig, n int, cursor *int) {
	targets := []string{"svc-cart", routeMid}
	for i := 0; i < n; i++ {
		g.c.tick()
		g.c.mu.Lock()
		idx := *cursor % len(targets)
		*cursor++
		gate := g.c.readyPodsLocked(routeGate)[0]
		g.c.regs[gate.name].Route("r0", idx, len(g.c.readyPodsLocked(targets[idx])) == 0)
		g.c.mu.Unlock()
		g.c.clk.advance(time.Second)
	}
}

func TestPodCrashOfARoutedToServiceIsObservedFromTheRoutedCalls(t *testing.T) {
	t.Parallel()
	g, w := routedRig(t, true)
	if err := g.r.BindEpisode(w); err != nil {
		t.Fatal(err)
	}
	cursor := 0
	routeTicks(g, 30, &cursor) // BASELINE
	act := g.actuator(t, actuator.ActuatorPodCrash)
	h := g.prepare(t, act, actuator.ActuatorPodCrash, "ep/mid-pods", map[string]int64{"pod_count": 1})
	applied := g.clk.now()
	if st, err := act.Inject(context.Background(), h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", st, err)
	}
	routeTicks(g, 4, &cursor) // the replacement is not Ready: the routed calls to svc-mid fail
	g.c.makeReady(routeMid)
	routeTicks(g, 56, &cursor)

	// The adaptive EFFECT read over [applied, now), as runner.go takes it.
	es, ev, err := act.ObserveEffect(context.Background(), h, fault.ObservationWindow{Start: applied, End: g.clk.now()})
	if err != nil || es != episode.EffectObserved {
		t.Fatalf("effect: %s %v %+v", es, err, ev)
	}
	if obs(ev, "exercised_ops") != 30 || obs(ev, "crashed_path_ops") != 2 {
		t.Fatalf("effect evidence %+v, want 30 routed calls to svc-mid, 2 failed", ev.Observations)
	}

	if err := act.Recover(context.Background(), h); err != nil {
		t.Fatalf("recover: %v", err)
	}
	removed := g.clk.now()
	routeTicks(g, 30, &cursor)
	rs, rev, err := act.VerifyRecovery(context.Background(), h, fault.ObservationWindow{Start: removed, End: g.clk.now()})
	if err != nil || rs != episode.RecoveryRecovered || obs(rev, "exercised_ops") != 15 || obs(rev, "crashed_path_ops") != 0 {
		t.Fatalf("recovery: %s %v %+v", rs, err, rev.Observations)
	}
	g.ledgerEmpty(t)
}

// TestWithoutRoutesARoutedToServiceHasNoEffectEvidence is the defect the
// route binding removes: bound with call slots only, the same crash of a
// service reached only through a front-door route has no observable caller.
func TestWithoutRoutesARoutedToServiceHasNoEffectEvidence(t *testing.T) {
	t.Parallel()
	g, w := routedRig(t, false)
	if err := g.r.BindEpisode(w); err != nil {
		t.Fatal(err)
	}
	cursor := 0
	routeTicks(g, 10, &cursor)
	act := g.actuator(t, actuator.ActuatorPodCrash)
	h := g.prepare(t, act, actuator.ActuatorPodCrash, "ep/mid-pods", map[string]int64{"pod_count": 1})
	applied := g.clk.now()
	if st, err := act.Inject(context.Background(), h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", st, err)
	}
	routeTicks(g, 4, &cursor)
	es, _, err := act.ObserveEffect(context.Background(), h, fault.ObservationWindow{Start: applied, End: g.clk.now()})
	if err != nil || es == episode.EffectObserved {
		t.Fatalf("effect %s %v: a call-slot-only binding cannot see routed calls", es, err)
	}
}

func TestEpisodeRouteBindingIsValidatedAndPartOfTheWorldIdentity(t *testing.T) {
	t.Parallel()
	g, w := routedRig(t, true)
	for name, routes := range map[string]map[string]map[string][]string{
		"call slot":      {routeGate: {"c0": {"svc-cart"}}},
		"no target":      {routeGate: {"r0": {}}},
		"queue target":   {routeGate: {"r0": {"queue:events"}}},
		"router service": {"../gate": {"r0": {"svc-cart"}}},
	} {
		bad := w
		bad.Routes = routes
		if err := g.r.BindEpisode(bad); !errors.Is(err, ErrEpisodeBinding) {
			t.Errorf("%s: bind accepted (%v)", name, err)
		}
	}
	if err := g.r.BindEpisode(w); err != nil {
		t.Fatal(err)
	}
	if err := g.r.BindEpisode(w); err != nil {
		t.Fatalf("re-binding the identical world: %v", err)
	}
	other := w
	other.Routes = map[string]map[string][]string{routeGate: {"r0": {routeMid, "svc-cart"}}}
	if err := g.r.BindEpisode(other); !errors.Is(err, ErrEpisodeBinding) {
		t.Fatalf("rebinding to other routes: %v", err)
	}
	// The DC-1 per-slot reads stay call slots only: a routing slot is not one.
	if _, err := g.r.ObserveCallSlots(context.Background(), "ep/front-pods", []provider.CallSlotRef{{Service: routeGate, Slot: "r0"}},
		g.clk.now().Add(-time.Minute), g.clk.now()); err == nil {
		t.Fatal("a routing slot was read as a call slot")
	}
}
