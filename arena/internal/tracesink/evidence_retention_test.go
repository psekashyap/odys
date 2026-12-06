package tracesink

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unsafe"
)

// D6-TR-01: the sink's retention must cover the whole observation window
// until its readback ends. D6_POSTREPAIR_QUICK_VALIDATION_01 run 2 held
// ~10.9 minutes (400k spans / 320 MiB at ~460 spans/s) against a 12-minute
// window read after a 30 s settle, so the window's start was evicted before
// readback and the trace plane was INCOMPLETE.

// d6TRRequirement is the harness's evidence timing at a given span rate.
func d6TRRequirement(rate float64) EvidenceRequirement {
	return EvidenceRequirement{
		Window:         12 * time.Minute,
		Settle:         DefaultHorizonSettle,
		HorizonWait:    60 * time.Second,
		ReadbackBudget: 180 * time.Second,
		SpansPerSecond: rate,
	}
}

// d6TRRetention is the retention a requirement asks for, at exactly its
// required bounds.
func d6TRRetention(req EvidenceRequirement) Retention {
	return Retention{
		MaxSpans:      req.RequiredSpans(),
		MaxBytes:      req.RequiredBytes(),
		RequiredSpans: req.RequiredSpans(),
		RequiredBytes: req.RequiredBytes(),
	}
}

// d6TRRuntimeSpan is a span of the arena-node runtime's largest shape (a
// datastore client span: five attributes, three resource attributes).
func d6TRRuntimeSpan(i int, start time.Time) Span {
	return Span{
		TraceID:      fmt.Sprintf("%032x", i),
		SpanID:       fmt.Sprintf("%016x", i),
		ParentSpanID: fmt.Sprintf("%016x", i+1),
		Name:         "datastore get",
		Kind:         "SPAN_KIND_CLIENT",
		StatusCode:   "STATUS_CODE_UNSET",
		Start:        start,
		End:          start.Add(2 * time.Millisecond),
		Resource: map[string]string{
			"service.name":       "svc-104",
			"service.version":    "v1",
			"service.deploy.sha": strings.Repeat("f", 40),
		},
		Attributes: map[string]AttrValue{
			"db.operation.name":    stringAttr("get"),
			"arena.datastore.slot": stringAttr("d0"),
			"arena.endpoint.index": intAttr(0),
			"db.operation.rows":    intAttr(1),
			"arena.cache.hit":      {},
		},
	}
}

// d6TRSimulate ingests spans at actualRate from capture start until the
// latest instant the harness may finish reading the observation window
// (window end + settle + horizon wait + readback budget), then reads the
// window as of that barrier and assesses it exactly as liveenv does.
func d6TRSimulate(t *testing.T, r Retention, req EvidenceRequirement, actualRate float64) (Assessment, Document) {
	t.Helper()

	capture := time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)
	// Traffic runs long before the window (readiness, qualification,
	// warm-up, baseline), so retention is already evicting when it opens.
	windowStart := capture.Add(20 * time.Minute)
	windowEnd := windowStart.Add(req.Window)
	readbackEnd := windowEnd.Add(req.Settle + req.HorizonWait + req.ReadbackBudget)

	store, err := NewBoundedStore(r, capture)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	clock := capture
	store.now = func() time.Time { return clock }

	step := time.Duration(float64(time.Second) / actualRate)
	// A span is exported shortly after it ends.
	const exportDelay = 500 * time.Millisecond
	i := 0
	for at := capture; !at.After(readbackEnd.Add(-exportDelay)); at = at.Add(step) {
		clock = at.Add(exportDelay)
		store.Add(d6TRRuntimeSpan(i, at))
		i++
	}
	clock = readbackEnd

	doc, err := store.QueryBounded(windowStart, windowEnd, 0, readbackEnd)
	if err != nil {
		t.Fatalf("query: %v", err)
	}

	return Assess(doc, windowStart, windowEnd, req.Settle), doc
}

// The derived retention covers the complete window, the settle and the
// readback, at the predicted rate and at any rate within the margin.
func TestD6TR01RetentionCoversCompleteEvidenceWindow(t *testing.T) {
	t.Parallel()

	const predicted = 20.0
	req := d6TRRequirement(predicted)
	r := d6TRRetention(req)

	for _, actual := range []float64{predicted, predicted * 1.2} {
		a, doc := d6TRSimulate(t, r, req, actual)
		if !a.Complete {
			t.Fatalf("rate %.1f/s (predicted %.1f/s): %+v want COMPLETE", actual, predicted, a)
		}
		if doc.Dropped == 0 {
			t.Fatalf("rate %.1f/s: nothing was evicted, the simulation does not exercise retention", actual)
		}
		if want := int(req.Window.Seconds() * actual); len(doc.Spans) < want {
			t.Fatalf("rate %.1f/s: %d window spans want >= %d", actual, len(doc.Spans), want)
		}
	}
}

// The settle, horizon wait and readback are covered: retention sized for
// the window alone, or for the window and settle alone, loses the window's
// start before a readback that ends within the budget.
func TestD6TR01SettleAndReadbackDelayAreCovered(t *testing.T) {
	t.Parallel()

	const rate = 20.0
	req := d6TRRequirement(rate)
	if got, want := req.Horizon(), 12*time.Minute+30*time.Second+60*time.Second+180*time.Second; got != want {
		t.Fatalf("horizon=%s want %s", got, want)
	}

	for name, uncovered := range map[string]EvidenceRequirement{
		"window only":        {Window: req.Window, SpansPerSecond: rate},
		"window plus settle": {Window: req.Window, Settle: req.Settle, SpansPerSecond: rate},
	} {
		a, _ := d6TRSimulate(t, d6TRRetention(uncovered), req, rate*RetentionRateSafetyFactor)
		if a.Complete || a.Reason != ReasonEvictionInWindow {
			t.Errorf("%s: %+v want INCOMPLETE/%s", name, a, ReasonEvictionInWindow)
		}
	}
}

// A higher predicted span rate, or a longer window, settle, horizon wait
// or readback, requires more retention.
func TestD6TR01HigherSpanRateRequiresMoreRetention(t *testing.T) {
	t.Parallel()

	prev := 0
	for _, rate := range []float64{1, 50, 460, 461, 1000, 2500} {
		req := d6TRRequirement(rate)
		got := req.RequiredSpans()
		if got <= prev {
			t.Fatalf("rate %.0f/s requires %d spans, not more than %d at a lower rate", rate, got, prev)
		}
		if want := int(rate * RetentionRateSafetyFactor * req.Horizon().Seconds()); got < want {
			t.Fatalf("rate %.0f/s requires %d spans, below rate x margin x horizon = %d", rate, got, want)
		}
		if req.RequiredBytes() != int64(got)*SpanBytesBound {
			t.Fatalf("required bytes %d are not %d spans x %d", req.RequiredBytes(), got, SpanBytesBound)
		}
		prev = got
	}

	base := d6TRRequirement(460)
	longer := []func(*EvidenceRequirement){
		func(e *EvidenceRequirement) { e.Window += time.Minute },
		func(e *EvidenceRequirement) { e.Settle += time.Second },
		func(e *EvidenceRequirement) { e.HorizonWait += time.Second },
		func(e *EvidenceRequirement) { e.ReadbackBudget += time.Second },
	}
	for i, grow := range longer {
		e := base
		grow(&e)
		if e.RequiredSpans() <= base.RequiredSpans() {
			t.Errorf("term %d: a longer duration did not require more retention", i)
		}
	}

	// The observed live blocker: 400k spans held less than the requirement
	// at the measured 460 spans/s.
	if got := d6TRRequirement(460).RequiredSpans(); got <= 400_000 {
		t.Fatalf("460 spans/s requires %d spans; the D6-RC-05 bound of 400k was observed to be too small", got)
	}

	for name, bad := range map[string]EvidenceRequirement{
		"no window":         {SpansPerSecond: 1},
		"no rate":           {Window: time.Minute},
		"negative settle":   {Window: time.Minute, Settle: -time.Second, SpansPerSecond: 1},
		"negative readback": {Window: time.Minute, ReadbackBudget: -time.Second, SpansPerSecond: 1},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// CheckMemoryFit fails closed when the retention bounds do not cover the
// required evidence, when no evidence is declared, and when a retention
// that covers it does not fit its memory contract.
func TestD6TR01InsufficientRetentionOrMemoryFailsClosed(t *testing.T) {
	t.Parallel()

	req := d6TRRequirement(460)
	covering := d6TRRetention(req)
	need := covering.RequiredMemoryBytes()
	goMem := need + SoftLimitHeadroomBytes
	limit := goMem + ContainerHeadroomBytes
	if err := CheckMemoryFit(covering, limit, goMem); err != nil {
		t.Fatalf("a covering retention inside its memory contract was refused: %v", err)
	}

	shortSpans := covering
	shortSpans.MaxSpans--
	shortBytes := covering
	shortBytes.MaxBytes--
	undeclared := covering
	undeclared.RequiredSpans, undeclared.RequiredBytes = 0, 0
	for name, r := range map[string]Retention{
		"span bound below required":  shortSpans,
		"byte bound below required":  shortBytes,
		"no required evidence":       undeclared,
		"D6-RC-05 bound at 460 sp/s": {MaxSpans: 400_000, MaxBytes: 320 << 20, RequiredSpans: covering.RequiredSpans, RequiredBytes: covering.RequiredBytes},
	} {
		if err := CheckMemoryFit(r, 1<<40, 1<<40-ContainerHeadroomBytes); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	for name, v := range map[string][2]int64{
		"GOMEMLIMIT below the model":        {limit, need},
		"soft headroom one byte short":      {limit, goMem - 1},
		"container headroom one byte short": {goMem + ContainerHeadroomBytes - 1, goMem},
		"the D6-RC-05 1024/960 MiB sink":    {1024 << 20, 960 << 20},
	} {
		if err := CheckMemoryFit(covering, v[0], v[1]); err == nil {
			t.Errorf("%s: a covering retention was accepted in insufficient memory", name)
		}
	}
}

// A world whose real span rate exceeds its margined prediction is not
// silently trainable: the window's start is evicted before readback and the
// trace plane is assessed INCOMPLETE (TRACE_INCOMPLETE semantics unchanged).
func TestD6TR01RateBeyondContractIsStillIncomplete(t *testing.T) {
	t.Parallel()

	const predicted = 20.0
	req := d6TRRequirement(predicted)
	a, _ := d6TRSimulate(t, d6TRRetention(req), req, predicted*2)
	if a.Complete || a.Reason != ReasonEvictionInWindow {
		t.Fatalf("rate 2x prediction: %+v want INCOMPLETE/%s", a, ReasonEvictionInWindow)
	}
	if a.CoveredFrom.IsZero() {
		t.Fatal("an INCOMPLETE window reports no covered part")
	}
}

// SpanBytesBound upper-bounds the estimated retained cost of every span
// shape the arena-node runtime emits, healthy or failed. The attribute keys
// are the runtime's (server, downstream, datastore and queue spans); the
// resource is the generated service identity (service.version "v1", a
// 40-hex deploy SHA). A failed span carries the recorded "exception" event
// and a status message.
func TestD6TRSpanBytesBoundCoversRuntimeSpanShapes(t *testing.T) {
	t.Parallel()

	res := map[string]string{
		"service.name":       "svc-104",
		"service.version":    "v1",
		"service.deploy.sha": strings.Repeat("f", 40),
	}
	shapes := map[string]struct {
		name  string
		kind  string
		attrs map[string]AttrValue
	}{
		"server": {"http POST /work", "SPAN_KIND_SERVER", map[string]AttrValue{
			"http.request.method": stringAttr("POST"), "http.route": stringAttr("/work"),
			"http.response.status_code": intAttr(503),
		}},
		"downstream": {"http client", "SPAN_KIND_CLIENT", map[string]AttrValue{
			"arena.call.slot": stringAttr("c12"), "http.request.method": stringAttr("POST"),
			"http.response.status_code": intAttr(503),
		}},
		"datastore": {"datastore get", "SPAN_KIND_CLIENT", map[string]AttrValue{
			"db.operation.name": stringAttr("get"), "arena.datastore.slot": stringAttr("d0"),
			"arena.endpoint.index": intAttr(0), "db.operation.rows": intAttr(1), "arena.cache.hit": {},
		}},
		"publish": {"queue publish", "SPAN_KIND_PRODUCER", map[string]AttrValue{
			"arena.queue.slot": stringAttr("q12"),
		}},
		"consume": {"queue consume", "SPAN_KIND_CONSUMER", map[string]AttrValue{
			"messaging.message.id":   stringAttr(strings.Repeat("e", 36)),
			"arena.consumer.attempt": intAttr(2), "arena.queue.slot": stringAttr("q12"),
		}},
	}
	largest := int64(0)
	for shape, s := range shapes {
		for _, failed := range []bool{false, true} {
			sp := Span{
				TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("b", 16), ParentSpanID: strings.Repeat("c", 16),
				Name: s.name, Kind: s.kind, StatusCode: "STATUS_CODE_UNSET", Resource: res, Attributes: s.attrs,
			}
			if failed {
				sp.StatusCode = "STATUS_CODE_ERROR"
				sp.StatusMessage = strings.Repeat("m", 160)
				sp.Events = []string{"exception"}
			}
			got := EstimatedSpanBytes(sp)
			if got > SpanBytesBound {
				t.Errorf("%s (failed=%v): estimated %d bytes over SpanBytesBound %d", shape, failed, got, SpanBytesBound)
			}
			if !failed && got > largest {
				largest = got
			}
		}
	}
	t.Logf("largest healthy runtime span estimate: %d bytes (bound %d)", largest, SpanBytesBound)
	if largest > 1400 {
		t.Errorf("largest healthy span estimate %d bytes; the documented ~1.3 KiB no longer holds", largest)
	}
}

// Once the span bound binds, every export evicts as many spans as it adds.
// Compaction (a copy of every retained slot) must stay amortized: at most
// once per slack's worth of ingested spans, not once per export, or a
// retention sized for a whole observation window turns each export into a
// copy of the entire retained set under the store lock. Storage stays at
// its preallocated slot capacity throughout (D6-RC-05).
func TestD6TR01CompactionIsAmortizedAtTheSpanBound(t *testing.T) {
	t.Parallel()

	r := Retention{MaxSpans: 8_000, MaxBytes: 1 << 40}
	store, err := NewBoundedStore(r, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	slots := cap(store.spans)
	if slots != r.SlotCapacity() || cap(store.ingested) != slots {
		t.Fatalf("slots=%d/%d want SlotCapacity %d", slots, cap(store.ingested), r.SlotCapacity())
	}
	if want := int64(r.SlotCapacity()) * int64(unsafe.Sizeof(Span{})+unsafe.Sizeof(time.Time{})); r.SpanSlotBytes() != want {
		t.Fatalf("SpanSlotBytes=%d does not model the %d preallocated slots", r.SpanSlotBytes(), r.SlotCapacity())
	}

	base := time.Now()
	const exports = 20_000
	const batch = 4
	for i := 0; i < exports; i++ {
		spans := make([]Span, batch)
		for j := range spans {
			spans[j] = d6TRRuntimeSpan(i*batch+j, base.Add(time.Duration(i)*time.Millisecond))
		}
		store.Add(spans...)
		if retained, _, _ := store.Stats(); retained > r.MaxSpans {
			t.Fatalf("export %d: retained %d > MaxSpans %d", i, retained, r.MaxSpans)
		}
		if cap(store.spans) != slots {
			t.Fatalf("export %d: span storage grew to %d slots", i, cap(store.spans))
		}
	}
	slack := r.SlotCapacity() - r.MaxSpans
	if limit := exports*batch/slack + 2; store.compactions > limit {
		t.Fatalf("%d compactions for %d exports of %d spans; amortized compaction allows %d",
			store.compactions, exports, batch, limit)
	}
	if retained, received, dropped := store.Stats(); retained != r.MaxSpans || retained+dropped != received {
		t.Fatalf("accounting: retained=%d received=%d dropped=%d", retained, received, dropped)
	}
}
