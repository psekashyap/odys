package liveenv

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/tracesink"
)

// A recorded diagnostic run's trace plane was INCOMPLETE because the sink evicted
// spans that started inside the observation window (a retry storm overran
// its retention), but the run only said "captured INCOMPLETE". The plane
// still fails closed, and the evaluator-side record now carries the sink's
// own reason and counts.
func TestDBLV002TraceOverflowKeepsItsReasonAndFailsClosed(t *testing.T) {
	w0 := time.Date(2026, 10, 12, 11, 28, 42, 0, time.UTC)
	window := brainview.Window{Start: w0, End: w0.Add(12 * time.Minute)}
	settle := tracesink.DefaultHorizonSettle
	doc := tracesink.Document{
		Received: 912345, Dropped: 512345, EvictedThrough: w0.Add(7 * time.Minute),
		CaptureStart: w0.Add(-5 * time.Minute), NewestStart: window.End.Add(time.Minute),
		ReportedAt: window.End.Add(2 * time.Minute), AsOf: window.End.Add(time.Minute),
	}
	e := &Environment{opts: Options{TraceSettle: settle}}
	plane := tracePlane(doc, window, settle, nil)
	e.recordTraceCapture(liveworld.EpisodeCaptureFinal, doc, window, nil)

	if plane.Capture.Status == brainview.CaptureComplete {
		t.Fatal("an evicted in-window trace plane was COMPLETE")
	}
	got := e.TraceCaptures()
	if len(got) != 1 {
		t.Fatalf("records %+v", got)
	}
	r := got[0]
	if r.Complete || r.Reason != tracesink.ReasonEvictionInWindow || r.Received != 912345 || r.Dropped != 512345 || !r.EvictedThrough.Equal(doc.EvictedThrough) {
		t.Fatalf("record %+v", r)
	}
	if s := r.String(); !strings.Contains(s, "reason="+tracesink.ReasonEvictionInWindow) || !strings.Contains(s, "dropped=512345") {
		t.Fatalf("operator line %q", s)
	}

	// A readback that failed is recorded as such, never as complete.
	e.recordTraceCapture(liveworld.EpisodeCaptureFinal, tracesink.Document{}, window, errors.New("sink unreachable"))
	if r := e.TraceCaptures()[1]; r.Complete || r.Reason != "collect_failed" || r.CollectError == "" {
		t.Fatalf("failed readback %+v", r)
	}
}
