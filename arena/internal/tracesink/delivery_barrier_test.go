package tracesink

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"
)

// sinkClock is a settable sink clock.
type sinkClock struct{ at time.Time }

func (c *sinkClock) now() time.Time { return c.at }

// F1-02, the reviewer's counterexample: a window was assessed COMPLETE with
// one in-window span because a later-starting span had arrived; a delayed
// in-window span then arrived and a later read of the same window showed
// two. With the delivery barrier the window is read AS OF a sink-clock
// instant settled past its end: the already-complete logical window cannot
// change, and a late in-window delivery is detected, never absorbed.
func TestF102LateInWindowSpanCannotChangeACompleteWindow(t *testing.T) {
	t.Parallel()

	clock := &sinkClock{at: base}
	s := boundedStore(t, 1000)
	s.now = clock.now
	start, end := base, base.Add(time.Minute)

	clock.at = end.Add(5 * time.Second)
	s.Add(spanAt(10 * time.Second)) // in window, delivered promptly
	clock.at = end.Add(settle + 2*time.Second)
	s.Add(spanAt(time.Minute + settle + time.Second)) // the horizon span

	// The pre-repair evidence alone (no barrier) is no longer COMPLETE.
	if a := Assess(s.Query(start, end), start, end, settle); a.Complete || a.Reason != ReasonBarrierMissing {
		t.Fatalf("FALSE_TRACE_COMPLETE_LATE_IN_WINDOW_SPAN: horizon-only evidence %+v", a)
	}

	barrier := end.Add(settle + 3*time.Second)
	clock.at = barrier
	first, err := s.QueryBounded(start, end, MaxQuerySpans, barrier)
	if err != nil {
		t.Fatal(err)
	}
	if a := Assess(first, start, end, settle); !a.Complete || len(first.Spans) != 1 {
		t.Fatalf("barrier read: %+v spans=%d, want COMPLETE with the one delivered span", a, len(first.Spans))
	}

	// A delayed span that STARTED inside the window arrives afterwards.
	clock.at = barrier.Add(10 * time.Second)
	s.Add(spanAt(20 * time.Second))

	again, err := s.QueryBounded(start, end, MaxQuerySpans, barrier)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.Spans, first.Spans) || !again.NewestStart.Equal(first.NewestStart) {
		t.Fatalf("FALSE_TRACE_COMPLETE_LATE_IN_WINDOW_SPAN: the assessed logical window changed: %d span(s) -> %d",
			len(first.Spans), len(again.Spans))
	}
	if again.LateInWindow != 1 {
		t.Fatalf("late in-window delivery not reported: late=%d", again.LateInWindow)
	}
	if a := Assess(again, start, end, settle); a.Complete || a.Reason != ReasonLateDelivery {
		t.Fatalf("a read that saw the late delivery: %+v want INCOMPLETE/%s", a, ReasonLateDelivery)
	}
	// Without a barrier the late span is visible, and the answer is never
	// COMPLETE.
	if now := s.Query(start, end); len(now.Spans) != 2 || Assess(now, start, end, settle).Complete {
		t.Fatalf("barrier-less read: spans=%d", len(now.Spans))
	}
}

// F1-02: a barrier the sink's clock has not reached, a barrier inside the
// settle margin, and a horizon reached only after the barrier are all
// refused or INCOMPLETE; spans evicted after the barrier never lend it
// their horizon.
func TestF102BarrierMustBeReachedAndSettled(t *testing.T) {
	t.Parallel()

	clock := &sinkClock{at: base.Add(time.Hour)}
	s := boundedStore(t, 1000)
	s.now = clock.now
	start, end := base, base.Add(time.Minute)
	s.Add(spanAt(10 * time.Second))

	if _, err := s.QueryBounded(start, end, 0, clock.at.Add(time.Second)); !errors.Is(err, ErrBarrierInFuture) {
		t.Fatalf("future barrier: %v", err)
	}
	// Horizon span delivered only AFTER the barrier: as of the barrier the
	// horizon is short.
	barrier := clock.at
	clock.at = barrier.Add(time.Second)
	s.Add(spanAt(time.Minute + settle + time.Second))
	doc, err := s.QueryBounded(start, end, 0, barrier)
	if err != nil {
		t.Fatal(err)
	}
	if a := Assess(doc, start, end, settle); a.Complete || a.Reason != ReasonHorizonNotObserved {
		t.Fatalf("horizon after the barrier: %+v", a)
	}
	// A barrier inside the settle margin is too early to prove delivery.
	early := Document{Received: 2, CaptureStart: capture, NewestStart: end.Add(time.Hour),
		AsOf: end.Add(settle - time.Second), ReportedAt: end.Add(time.Hour)}
	if a := Assess(early, start, end, settle); a.Complete || a.Reason != ReasonBarrierBeforeSettle {
		t.Fatalf("barrier inside the settle: %+v", a)
	}
}

// F1-02 over HTTP: the readback endpoint applies as_of, echoes it, refuses
// a barrier the sink has not reached, and a window whose slices were not
// all answered at one barrier has none (INCOMPLETE).
func TestF102HandlerAppliesTheBarrier(t *testing.T) {
	t.Parallel()

	clock := &sinkClock{at: base.Add(time.Hour)}
	s := boundedStore(t, 1000)
	s.now = clock.now
	s.Add(spanAt(10*time.Second), spanAt(time.Minute+settle+time.Second))
	barrier := clock.at
	clock.at = barrier.Add(time.Minute)
	s.Add(spanAt(20 * time.Second)) // late

	srv := httptest.NewServer(Handler(s))
	defer srv.Close()
	get := func(asOf time.Time) (int, Document) {
		q := url.Values{}
		q.Set("start", base.Format(time.RFC3339Nano))
		q.Set("end", base.Add(time.Minute).Format(time.RFC3339Nano))
		if !asOf.IsZero() {
			q.Set("as_of", asOf.Format(time.RFC3339Nano))
		}
		resp, err := http.Get(srv.URL + QueryPath + "?" + q.Encode())
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var doc Document
		if resp.StatusCode == http.StatusOK {
			if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
				t.Fatal(err)
			}
		}

		return resp.StatusCode, doc
	}
	code, doc := get(barrier)
	if code != http.StatusOK || !doc.AsOf.Equal(barrier) || len(doc.Spans) != 1 || doc.LateInWindow != 1 ||
		doc.SchemaVersion != SchemaVersion {
		t.Fatalf("as_of read: status %d as_of %s spans %d late %d", code, doc.AsOf, len(doc.Spans), doc.LateInWindow)
	}
	if code, _ := get(clock.at.Add(time.Hour)); code != http.StatusBadRequest {
		t.Fatalf("future barrier: status %d", code)
	}
}
