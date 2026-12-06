package main

import (
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/liveenv"
)

// DBLV-004 / DBLV-002: DIAG-02 asked for 10 rps, the world served 1, and the
// trace plane overflowed; both were only visible in the run log. They are
// now explicit manifest diagnostics.
func TestDBLVOperatorNotesRecordThrottlingAndTraceOverflow(t *testing.T) {
	res := episodeharness.Result{Traffic: episodeharness.TrafficRealization{PlannedRPS: 10, EffectiveRPS: 1, LimitingQueue: "queue-003",
		Reason: "episode traffic bounded by serialized async consumer continuation capacity"}}
	traces := []liveenv.TraceCaptureReport{
		{Phase: "baseline", Complete: true, Reason: "complete"},
		{Phase: "final", Reason: "eviction_overlaps_window", Received: 900000, Dropped: 500000, EvictedThrough: time.Date(2026, 10, 12, 11, 35, 0, 0, time.UTC)},
	}
	notes := operatorNotes(res, traces)
	if len(notes) != 2 {
		t.Fatalf("notes %q", notes)
	}
	if !strings.HasPrefix(notes[0], "traffic_throttled\tplanned_rps=10\teffective_rps=1\tlimited_by=queue-003") {
		t.Fatalf("throttle note %q", notes[0])
	}
	if !strings.Contains(notes[1], "reason=eviction_overlaps_window") || !strings.Contains(notes[1], "complete=false") {
		t.Fatalf("trace note %q", notes[1])
	}
	if n := operatorNotes(episodeharness.Result{Traffic: episodeharness.TrafficRealization{PlannedRPS: 10, EffectiveRPS: 10}}, traces[:1]); len(n) != 0 {
		t.Fatalf("an unthrottled, complete run has notes %q", n)
	}
	if n := operatorNotes(episodeharness.Result{Traffic: episodeharness.TrafficRealization{PlannedMilliRPS: 877, EffectiveMilliRPS: 600}}, nil); len(n) != 1 || !strings.Contains(n[0], "planned_milli_rps=877") {
		t.Fatalf("fractional throttle %q", n)
	}
	if drainCheck("", "d8lv-x", nil, nil) != nil {
		t.Fatal("a drain check was installed with no Prometheus")
	}
}
