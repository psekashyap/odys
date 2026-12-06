package tracesink

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// LD-001 / LD-002: bounded retention with an exact eviction watermark, and
// completeness decided for the requested window, not the sink's lifetime.

const settle = DefaultHorizonSettle

var capture = base.Add(-time.Hour)

// sinkNow is the frozen sink clock of these stores: every span is accepted
// at it and every window is read as of it, a delivery barrier far past any
// window here (F1-02).
var sinkNow = base.Add(24 * time.Hour)

func boundedStore(t *testing.T, maxSpans int) *Store {
	t.Helper()
	s, err := NewBoundedStore(Retention{MaxSpans: maxSpans, MaxBytes: 1 << 40}, capture)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	s.now = func() time.Time { return sinkNow }

	return s
}

// read answers [start, end] as of the store's own clock.
func read(s *Store, start, end time.Time) Document {
	doc, err := s.QueryBounded(start, end, 0, s.now())
	if err != nil {
		panic(err)
	}

	return doc
}

// spanAt is one span identified by its start offset from base.
func spanAt(offset time.Duration) Span {
	return Span{
		TraceID: fmt.Sprintf("%032x", int64(offset)),
		SpanID:  fmt.Sprintf("%016x", int64(offset)),
		Start:   base.Add(offset),
		End:     base.Add(offset + time.Millisecond),
	}
}

// fill adds one span per second over [from, to) offsets, in start order.
func fill(s *Store, from, to time.Duration) {
	for at := from; at < to; at += time.Second {
		s.Add(spanAt(at))
	}
}

func assess(s *Store, start, end time.Duration) Assessment {
	return Assess(read(s, base.Add(start), base.Add(end)), base.Add(start), base.Add(end), settle)
}

// 1. A fully retained window whose horizon passed is COMPLETE.
func TestLD002FullyRetainedWindowIsComplete(t *testing.T) {
	t.Parallel()

	s := boundedStore(t, 1000)
	fill(s, 0, 10*time.Minute)

	if a := assess(s, time.Minute, 5*time.Minute); !a.Complete {
		t.Fatalf("fully retained window: %+v want COMPLETE", a)
	}
	if doc := s.Query(time.Time{}, time.Time{}); doc.Dropped != 0 || !doc.EvictedThrough.IsZero() {
		t.Fatalf("dropped=%d evicted_through=%s want no eviction", doc.Dropped, doc.EvictedThrough)
	}
}

// 2. Evictions that all predate the window do not make it incomplete.
func TestLD002OverflowOnlyBeforeWindowIsComplete(t *testing.T) {
	t.Parallel()

	s := boundedStore(t, 300) // five minutes at one span per second
	fill(s, 0, 10*time.Minute)

	doc := read(s, base.Add(6*time.Minute), base.Add(9*time.Minute))
	if doc.Dropped != 300 {
		t.Fatalf("dropped=%d want 300", doc.Dropped)
	}
	if want := base.Add(5*time.Minute - time.Second); !doc.EvictedThrough.Equal(want) {
		t.Fatalf("evicted_through=%s want %s", doc.EvictedThrough, want)
	}
	if a := Assess(doc, doc.Start, doc.End, settle); !a.Complete {
		t.Fatalf("window after every eviction: %+v want COMPLETE", a)
	}
	if got := len(doc.Spans); got != 181 {
		t.Fatalf("spans=%d want 181 (inclusive window)", got)
	}
}

// 3. An eviction inside the window makes it INCOMPLETE, covering only what
// follows the watermark.
func TestLD002OverflowInsideWindowIsIncomplete(t *testing.T) {
	t.Parallel()

	s := boundedStore(t, 300)
	fill(s, 0, 10*time.Minute)

	a := assess(s, 2*time.Minute, 8*time.Minute)
	if a.Complete || a.Reason != ReasonEvictionInWindow {
		t.Fatalf("window overlapping eviction: %+v want INCOMPLETE/%s", a, ReasonEvictionInWindow)
	}
	if want := base.Add(5*time.Minute - time.Second + time.Nanosecond); !a.CoveredFrom.Equal(want) ||
		!a.CoveredTo.Equal(base.Add(8*time.Minute)) {
		t.Fatalf("covered=[%s,%s] want [%s,%s]", a.CoveredFrom, a.CoveredTo, want, base.Add(8*time.Minute))
	}

	// An eviction exactly at window start removed a span that belongs to
	// the window (the window is inclusive).
	if a := assess(s, 5*time.Minute-time.Second, 8*time.Minute); a.Complete {
		t.Fatal("a window starting at the eviction watermark was COMPLETE")
	}
}

// 4. Ingestion order is not start order. The oldest retained start must not
// be taken as the eviction boundary: here a late-starting span is evicted
// while older-starting spans are still retained, and the window containing
// it must be INCOMPLETE. Reports that cannot bound eviction are INCOMPLETE.
func TestLD002OutOfOrderAndAmbiguousEvictionIsIncomplete(t *testing.T) {
	t.Parallel()

	s := boundedStore(t, 3)
	s.Add(spanAt(5 * time.Minute)) // ingested first, starts late
	s.Add(spanAt(time.Minute), spanAt(2*time.Minute), spanAt(3*time.Minute))
	fill(s, 20*time.Minute, 20*time.Minute+time.Second) // advance the horizon; evicts one more

	doc := read(s, base.Add(4*time.Minute), base.Add(6*time.Minute))
	if doc.Oldest.After(base.Add(4 * time.Minute)) {
		t.Fatalf("oldest=%s; the test needs an older span still retained", doc.Oldest)
	}
	if a := Assess(doc, doc.Start, doc.End, settle); a.Complete {
		t.Fatalf("a window whose span was evicted out of order was COMPLETE: %+v", a)
	}

	// Legacy / ambiguous reports.
	complete := Document{Received: 10, CaptureStart: capture, NewestStart: base.Add(time.Hour),
		AsOf: base.Add(time.Hour), ReportedAt: base.Add(time.Hour)}
	cases := map[string]func(*Document){
		"no delivery barrier (v2)":  func(d *Document) { d.AsOf = time.Time{} },
		"barrier after the report":  func(d *Document) { d.AsOf = d.ReportedAt.Add(time.Second) },
		"late in-window delivery":   func(d *Document) { d.LateInWindow = 1 },
		"barrier before the settle": func(d *Document) { d.AsOf = base.Add(time.Minute + settle - time.Second) },
		"dropped without watermark": func(d *Document) { d.Dropped = 3 },
		"watermark without drop":    func(d *Document) { d.EvictedThrough = base },
		"dropped over received":     func(d *Document) { d.Dropped, d.EvictedThrough = 11, base.Add(-time.Hour) },
		"no capture start (v1)":     func(d *Document) { d.CaptureStart = time.Time{} },
		"sink restarted mid-window": func(d *Document) { d.CaptureStart = base.Add(time.Minute) },
	}
	if a := Assess(complete, base, base.Add(time.Minute), settle); !a.Complete {
		t.Fatalf("control report: %+v want COMPLETE", a)
	}
	for name, mutate := range cases {
		doc := complete
		mutate(&doc)
		if a := Assess(doc, base, base.Add(2*time.Minute), settle); a.Complete {
			t.Errorf("%s: COMPLETE, want INCOMPLETE", name)
		}
	}
}

// 5. A window whose end the capture horizon has not passed by the settle
// margin is INCOMPLETE: spans are exported when they end, so in-window spans
// may still be in flight.
func TestLD002CaptureHorizonNotObservedIsIncomplete(t *testing.T) {
	t.Parallel()

	s := boundedStore(t, 1000)
	fill(s, 0, 5*time.Minute+settle) // newest start = 5m+settle-1s

	a := assess(s, time.Minute, 5*time.Minute)
	if a.Complete || a.Reason != ReasonHorizonNotObserved {
		t.Fatalf("horizon short of end+settle: %+v want INCOMPLETE/%s", a, ReasonHorizonNotObserved)
	}
	if !a.CoveredFrom.Equal(base.Add(time.Minute)) || !a.CoveredTo.Equal(base.Add(5*time.Minute-time.Second)) {
		t.Fatalf("covered=[%s,%s]", a.CoveredFrom, a.CoveredTo)
	}

	s.Add(spanAt(5*time.Minute + settle))
	if a := assess(s, time.Minute, 5*time.Minute); !a.Complete {
		t.Fatalf("horizon exactly at end+settle: %+v want COMPLETE", a)
	}

	empty := boundedStore(t, 10)
	if a := Assess(read(empty, base, base.Add(time.Minute)), base, base.Add(time.Minute), settle); a.Complete {
		t.Fatal("a sink that received nothing reported a COMPLETE window")
	}
}

// 6. An ancient overflow never poisons later windows: the same sink, with
// continuous ingestion and a lifetime drop count that only grows, answers
// INCOMPLETE for the window it overflowed and COMPLETE for a later one.
func TestLD002OldOverflowDoesNotPoisonLaterWindow(t *testing.T) {
	t.Parallel()

	s := boundedStore(t, 120)
	fill(s, 0, 4*time.Minute) // 240 received, 120 dropped

	early := assess(s, 0, 3*time.Minute)
	if early.Complete {
		t.Fatal("the overflowed early window was COMPLETE")
	}

	fill(s, 4*time.Minute, 20*time.Minute)
	later := read(s, base.Add(18*time.Minute+30*time.Second), base.Add(19*time.Minute+20*time.Second))
	if later.Dropped <= 120 {
		t.Fatalf("dropped=%d; the lifetime drop count must keep growing", later.Dropped)
	}
	if a := Assess(later, later.Start, later.End, settle); !a.Complete {
		t.Fatalf("later fully retained window: %+v want COMPLETE (LD-002)", a)
	}
}

// The byte bound evicts independently of the count bound, and the retained
// estimate never exceeds it.
func TestLD001ByteBoundEvictsOldest(t *testing.T) {
	t.Parallel()

	one := EstimatedSpanBytes(spanAt(0))
	s, err := NewBoundedStore(Retention{MaxSpans: 1_000_000, MaxBytes: 10 * one}, capture)
	if err != nil {
		t.Fatal(err)
	}
	fill(s, 0, 100*time.Second)

	retained, received, dropped := s.Stats()
	if retained != 10 || received != 100 || dropped != 90 {
		t.Fatalf("retained=%d received=%d dropped=%d want 10/100/90", retained, received, dropped)
	}
	if got := s.RetainedBytes(); got > 10*one {
		t.Fatalf("retained bytes=%d over the bound %d", got, 10*one)
	}
	if doc := s.Query(time.Time{}, time.Time{}); !doc.Spans[0].Start.Equal(base.Add(90 * time.Second)) {
		t.Fatalf("oldest retained=%s want the newest ten kept", doc.Spans[0].Start)
	}
}

// The FIFO's amortised compaction keeps exactly the newest spans across
// many bound crossings.
func TestLD001EvictionCompactionKeepsTheNewest(t *testing.T) {
	t.Parallel()

	s := boundedStore(t, 37)
	for i := 0; i < 5000; i += 7 {
		batch := make([]Span, 0, 7)
		for j := i; j < i+7; j++ {
			batch = append(batch, spanAt(time.Duration(j)*time.Second))
		}
		s.Add(batch...)
	}
	doc := s.Query(time.Time{}, time.Time{})
	if len(doc.Spans) != 37 || doc.Received != 5005 || doc.Dropped != 5005-37 {
		t.Fatalf("spans=%d received=%d dropped=%d", len(doc.Spans), doc.Received, doc.Dropped)
	}
	for k, sp := range doc.Spans {
		if want := base.Add(time.Duration(5005-37+k) * time.Second); !sp.Start.Equal(want) {
			t.Fatalf("span %d start=%s want %s", k, sp.Start, want)
		}
	}
	if len(s.spans) > 2*37+7 {
		t.Fatalf("backing FIFO holds %d entries for 37 retained; compaction is not bounding it", len(s.spans))
	}
}

// A single response is bounded: an oversized window is refused with 413,
// never answered with an unbounded or truncated body.
func TestLD001ReadbackResponseIsBounded(t *testing.T) {
	t.Parallel()

	s := boundedStore(t, MaxQuerySpans+10)
	batch := make([]Span, 0, MaxQuerySpans+1)
	for i := 0; i <= MaxQuerySpans; i++ {
		batch = append(batch, spanAt(time.Duration(i)*time.Millisecond))
	}
	s.Add(batch...)

	if _, err := s.QueryBounded(base, base.Add(time.Hour), MaxQuerySpans, time.Time{}); !errors.Is(err, ErrWindowTooLarge) {
		t.Fatalf("err=%v want ErrWindowTooLarge", err)
	}
	if doc, err := s.QueryBounded(base, base.Add(time.Second), MaxQuerySpans, time.Time{}); err != nil || len(doc.Spans) != 1001 {
		t.Fatalf("narrow window: spans=%d err=%v", len(doc.Spans), err)
	}

	server := httptest.NewServer(Handler(s))
	defer server.Close()
	res, err := http.Get(server.URL + QueryPath + "?start=" + base.Format(time.RFC3339Nano) +
		"&end=" + base.Add(time.Hour).Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized window status=%d want 413", res.StatusCode)
	}
}

// The deployed sink has no default retention and refuses a contract it
// cannot hold inside its memory limit.
func TestLD001RetentionContractIsExplicitAndMemoryChecked(t *testing.T) {
	t.Parallel()

	env := map[string]string{
		EnvMaxSpans:         "400000",
		EnvMaxBytes:         fmt.Sprint(320 << 20),
		EnvRequiredSpans:    "300000",
		EnvRequiredBytes:    fmt.Sprint(300 << 20),
		EnvMemoryLimitBytes: fmt.Sprint(640 << 20),
	}
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	r, limit, err := RetentionFromEnv(get(env))
	if err != nil || r.MaxSpans != 400000 || r.MaxBytes != 320<<20 ||
		r.RequiredSpans != 300000 || r.RequiredBytes != 300<<20 || limit != 640<<20 {
		t.Fatalf("retention=%+v limit=%d err=%v", r, limit, err)
	}
	for key := range env {
		missing := map[string]string{}
		for k, v := range env {
			if k != key {
				missing[k] = v
			}
		}
		if _, _, err := RetentionFromEnv(get(missing)); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("missing %s: err=%v want a clear refusal", key, err)
		}
	}
	bad := map[string]string{EnvMaxSpans: "-1", EnvMaxBytes: "1", EnvRequiredSpans: "1", EnvRequiredBytes: "1", EnvMemoryLimitBytes: "1"}
	if _, _, err := RetentionFromEnv(get(bad)); err == nil {
		t.Error("a non-positive bound was accepted")
	}
	badRequired := map[string]string{EnvMaxSpans: "1", EnvMaxBytes: "1", EnvRequiredSpans: "0", EnvRequiredBytes: "1", EnvMemoryLimitBytes: "1"}
	if _, _, err := RetentionFromEnv(get(badRequired)); err == nil {
		t.Error("a non-positive required evidence was accepted")
	}

	// Regression for D6-TRACE-MEMORY-001: this was the old rendered
	// contract. It passed the former arithmetic but two real sink processes
	// were OOM-killed under it, so it must now be rejected as false-safe.
	if err := CheckMemoryFit(r, 512<<20, 460<<20); err == nil {
		t.Fatal("the proven false-safe 512MiB/460MiB contract was accepted")
	}

	// Regression for D6-RC-05 (D6_ROOTCAUSE_01 run 05): the
	// 640MiB/576MiB contract passed the D6-TRACE-MEMORY-001 arithmetic but
	// the sink was OOM-killed twice under a span flood, because in-flight
	// ingest and span-slot growth were outside the model. It is false-safe.
	if err := CheckMemoryFit(r, 640<<20, 576<<20); err == nil {
		t.Fatal("the proven false-safe 640MiB/576MiB contract was accepted")
	}

	if err := CheckMemoryFit(r, 1024<<20, 960<<20); err != nil {
		t.Fatalf("the repaired 1024MiB/960MiB contract does not fit: %v", err)
	}
	refusals := map[string][2]int64{
		"no GOMEMLIMIT":             {512 << 20, math.MaxInt64},
		"GOMEMLIMIT over limit":     {256 << 20, 460 << 20},
		"retention over GOMEMLIMIT": {1 << 30, 300 << 20},
		"no container limit":        {0, 460 << 20},
	}
	for name, v := range refusals {
		if err := CheckMemoryFit(r, v[0], v[1]); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := NewBoundedStore(Retention{MaxSpans: 1}, capture); err == nil {
		t.Error("a store without a byte bound was built")
	}
	if _, err := NewBoundedStore(Retention{MaxSpans: 1, MaxBytes: 1}, time.Time{}); err == nil {
		t.Error("a store without a capture start was built")
	}
}

// The estimate is conservative: a typical arena span is charged at least
// what it was measured to cost on the heap (~0.85 KiB).
func TestLD001SpanEstimateIsConservative(t *testing.T) {
	t.Parallel()

	res := map[string]string{"service.name": "svc-012", "service.version": "v1", "service.deploy.sha": strings.Repeat("e", 40)}
	sp := Span{
		TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("b", 16), ParentSpanID: strings.Repeat("c", 16),
		Name: "http GET /api/v1/items", Kind: "SPAN_KIND_SERVER", StatusCode: "STATUS_CODE_UNSET", Resource: res,
		Attributes: map[string]AttrValue{
			"http.request.method": stringAttr("GET"), "http.route": stringAttr("/api/v1/items"),
			"http.response.status_code": intAttr(200), "arena.call.slot": stringAttr("c0"),
		},
	}
	if got := EstimatedSpanBytes(sp); got < 850 {
		t.Fatalf("estimate=%d below the measured ~850 B heap cost", got)
	}
}

// Concurrent ingest and readback (run under -race).
func TestLD001ConcurrentAddAndQuery(t *testing.T) {
	t.Parallel()

	s := boundedStore(t, 500)
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				s.Add(spanAt(time.Duration(w*1000+i) * time.Millisecond))
			}
		}(w)
	}
	for r := 0; r < 2; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				doc := s.Query(base, base.Add(time.Hour))
				_ = Assess(doc, base, base.Add(time.Second), settle)
				_, _, _ = s.Stats()
			}
		}()
	}
	wg.Wait()

	retained, received, dropped := s.Stats()
	if received != 2000 || retained != 500 || dropped != 1500 {
		t.Fatalf("retained=%d received=%d dropped=%d", retained, received, dropped)
	}
}
