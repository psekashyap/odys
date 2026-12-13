package intervention

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestDownstreamObservationCountsTheWorkloadPassively: completed calls are
// counted per call slot in half-open windows, failures separately, and the
// hook never changes what a request does or creates an intervention.
func TestDownstreamObservationCountsTheWorkloadPassively(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
	clock := now
	reg := NewRegistry(func() time.Time { return clock })

	for i := 0; i < 10; i++ {
		reg.Downstream("c3", i%4 == 0) // failures at i=0,4,8
		reg.Downstream("r0", true)     // routing slot: never attributable, never recorded
		reg.Downstream("c3;x", true)   // malformed: ignored
		clock = clock.Add(time.Second)
	}

	o, err := reg.Observe("call/c3", now, now.Add(10*time.Second))
	if err != nil || o != (PathObservation{Exercised: 10, Failed: 3}) {
		t.Fatalf("observe: %+v %v", o, err)
	}
	// Half-open: a window ending at an operation's instant excludes it.
	if o, _ := reg.Observe("call/c3", now.Add(time.Second), now.Add(4*time.Second)); o != (PathObservation{Exercised: 3, Failed: 0}) {
		t.Fatalf("half-open window: %+v", o)
	}
	if o, _ := reg.Observe("call/c9", now, now.Add(time.Minute)); o != (PathObservation{}) {
		t.Fatalf("an unexercised slot reported %+v", o)
	}

	for name, args := range map[string][3]any{
		"routing path":   {"call/r0", now, now.Add(time.Minute)},
		"queue path":     {"cn/q0", now, now.Add(time.Minute)},
		"request path":   {"req", now, now.Add(time.Minute)},
		"traversal":      {"call/../c3", now, now.Add(time.Minute)},
		"empty window":   {"call/c3", now, now},
		"zero start":     {"call/c3", time.Time{}, now},
		"reverse window": {"call/c3", now, now.Add(-time.Second)},
	} {
		if _, err := reg.Observe(args[0].(string), args[1].(time.Time), args[2].(time.Time)); !errors.Is(err, ErrInvalidSpec) {
			t.Errorf("%s: observe accepted (%v)", name, err)
		}
	}

	// Passive: no intervention exists and ordinary requests are untouched.
	if d := reg.Request("trace"); d != (Decision{}) {
		t.Fatalf("observation changed a request: %+v", d)
	}
	if st := reg.Inspect("call/c3", time.Time{}, time.Time{}); st.Found {
		t.Fatal("observation created an intervention record")
	}
}

// TestObserveActionIsReadOnlyAndLoopbackOnly: the fourth control action only
// reads counters; it is loopback-only, strictly decoded, and cannot apply or
// remove anything.
func TestObserveActionIsReadOnlyAndLoopbackOnly(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
	reg := NewRegistry(func() time.Time { return now })
	reg.Downstream("c0", true)
	h := Handler(reg)

	post := func(remote, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/observe", strings.NewReader(body))
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		return rec
	}
	window := `"from":"2026-09-21T11:59:00Z","to":"2026-09-21T12:01:00Z"`

	rec := post("127.0.0.1:5000", `{"path":"call/c0",`+window+`}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"observation":{"exercised":1,"failed":1}`) {
		t.Fatalf("observe: %d %s", rec.Code, rec.Body.String())
	}
	for name, c := range map[string][2]string{
		"remote caller":  {"10.0.0.7:5000", `{"path":"call/c0",` + window + `}`},
		"unknown field":  {"127.0.0.1:5000", `{"path":"call/c0","key":"k",` + window + `}`},
		"apply smuggled": {"127.0.0.1:5000", `{"operation":"SERVICE_LATENCY","path":"call/c0",` + window + `}`},
		"bad path":       {"127.0.0.1:5000", `{"path":"req",` + window + `}`},
		"trailing":       {"127.0.0.1:5000", `{"path":"call/c0",` + window + `}{}`},
	} {
		if rec := post(c[0], c[1]); rec.Code == http.StatusOK {
			t.Errorf("%s: served %s", name, rec.Body.String())
		}
	}
	if st := reg.Inspect("call/c0", time.Time{}, time.Time{}); st.Found {
		t.Fatal("an observe request created an intervention")
	}
	if _, err := (Client{Addr: "127.0.0.1:1"}).Do(context.Background(), "exec", []byte(`{}`)); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("the client accepts an unknown action: %v", err)
	}
}

// TestUpdateObservationCountsWaitsWhileTheyLast (F4 tests 6, 7): an update
// is exercised when it starts; it counts as waited once it has waited
// LockWaitThreshold, whether still in flight or ended; a wait belongs to the
// window it started in; ending twice counts once; only local datastore slots
// are tracked.
func TestUpdateObservationCountsWaitsWhileTheyLast(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
	clock := now
	reg := NewRegistry(func() time.Time { return clock })

	fast := reg.BeginUpdate("d2")
	fast()
	slow := reg.BeginUpdate("d2")
	clock = clock.Add(LockWaitThreshold - time.Millisecond)
	if o, _ := reg.Observe("update/d2", now, now.Add(time.Minute)); o != (PathObservation{Exercised: 2, Failed: 0}) {
		t.Fatalf("before the threshold: %+v", o)
	}
	clock = clock.Add(time.Millisecond)
	if o, _ := reg.Observe("update/d2", now, now.Add(time.Minute)); o != (PathObservation{Exercised: 2, Failed: 1}) {
		t.Fatalf("in flight at the threshold: %+v", o)
	}
	clock = clock.Add(time.Minute)
	slow()
	slow()
	if o, _ := reg.Observe("update/d2", now, now.Add(time.Second)); o != (PathObservation{Exercised: 2, Failed: 1}) {
		t.Fatalf("ended slow update: %+v", o)
	}
	if o, _ := reg.Observe("update/d2", now.Add(time.Second), clock.Add(time.Minute)); o != (PathObservation{}) {
		t.Fatalf("a later window inherited the wait: %+v", o)
	}

	for _, slot := range []string{"c0", "q0", "d", "d1000", "../d1"} {
		reg.BeginUpdate(slot)()
	}
	if o, _ := reg.Observe("update/d1", now, clock.Add(time.Hour)); o != (PathObservation{}) {
		t.Fatalf("an invalid slot was recorded: %+v", o)
	}
	if _, err := reg.Observe("update/c0", now, clock); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("an update path on a call slot was accepted: %v", err)
	}
}
