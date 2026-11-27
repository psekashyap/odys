package drainprobe

import (
	"context"
	"testing"
)

// DRAIN-NOQ-1: a world that declares queues but exports no queue_depth series
// at all is an unobserved queue plane, never drained; a world that declares
// none still drains on its request rate alone.
func TestDrainNOQ1MissingQueuePlaneIsNeverDrained(t *testing.T) {
	q := fake{vals: map[string]float64{"rate(": 50, "increase(": 50}}
	for _, c := range []struct {
		name    string
		has     func() bool
		drained bool
		reason  string
	}{
		{"declares_queues", func() bool { return true }, false, "queue_depth_unobserved"},
		{"declares_none", func() bool { return false }, true, "drained"},
		{"unknown_world_legacy", nil, true, "drained"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ev, err := Probe{Namespace: "ns", Query: q, WorldHasQueues: c.has}.Drained(context.Background(), b0, b1, now)
			if err != nil {
				t.Fatal(err)
			}
			if ev.Drained != c.drained || ev.Reason != c.reason || (c.reason == "queue_depth_unobserved" && ev.DepthKnown) {
				t.Fatalf("drained=%t reason=%s known=%t, want %t %s", ev.Drained, ev.Reason, ev.DepthKnown, c.drained, c.reason)
			}
		})
	}
}
