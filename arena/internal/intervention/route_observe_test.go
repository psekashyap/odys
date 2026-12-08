package intervention

import (
	"errors"
	"testing"
	"time"
)

// TestRouteObservationCountsRoutedCallsPerTarget: a routed call is counted
// under route/<routing slot>/<target index>, failures separately, so the
// requests a front door routes to one service are observable as that
// service's in-world calls; malformed slots and indexes are ignored, and the
// Observe grammar accepts exactly route/r<N>/<i> besides call/c<N> and
// update/d<N>.
func TestRouteObservationCountsRoutedCallsPerTarget(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 13, 25, 0, 0, time.UTC)
	clock := now
	reg := NewRegistry(func() time.Time { return clock })

	for i := 0; i < 10; i++ {
		target := i % 2
		reg.Route("r0", target, target == 1 && i >= 6) // svc at index 1 fails from i=6 (two calls: i=7, 9)
		reg.Route("c0", 0, true)                       // not a routing slot: ignored
		reg.Route("r0", -1, true)                      // no such index: ignored
		reg.Route("r0", 1000, true)                    // beyond the grammar: ignored
		clock = clock.Add(time.Second)
	}

	if o, err := reg.Observe("route/r0/1", now, now.Add(10*time.Second)); err != nil || o != (PathObservation{Exercised: 5, Failed: 2}) {
		t.Fatalf("route/r0/1: %+v %v", o, err)
	}
	if o, err := reg.Observe("route/r0/0", now, now.Add(10*time.Second)); err != nil || o != (PathObservation{Exercised: 5}) {
		t.Fatalf("route/r0/0: %+v %v", o, err)
	}
	if o, _ := reg.Observe("call/c0", now, now.Add(10*time.Second)); o != (PathObservation{}) {
		t.Fatalf("a Route on a call slot was recorded: %+v", o)
	}
	for _, p := range []string{"route/r0", "route/r0/", "route/c0/1", "route/r0/1/2", "route/r0/x", "route/r0/1000"} {
		if _, err := reg.Observe(p, now, now.Add(time.Minute)); !errors.Is(err, ErrInvalidSpec) {
			t.Errorf("%s: observe accepted (%v)", p, err)
		}
	}
	// Downstream on a routing slot still records nothing (the slot alone is not attributable).
	reg.Downstream("r0", true)
	if _, err := reg.Observe("call/r0", now, now.Add(time.Minute)); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("call/r0 accepted: %v", err)
	}
}
