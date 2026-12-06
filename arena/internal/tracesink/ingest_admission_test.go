package tracesink

import (
	"context"
	"sync"
	"testing"
	"time"

	collectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// D6-RC-05 (D6_ROOTCAUSE_01 run 05): the deployed sink was OOM-killed
// twice under a span flood although CheckMemoryFit passed. Ingest was
// unbounded: any number of Export calls could decode and convert
// concurrently, and span storage grew by append-doubling outside the
// memory model.

func d6FloodRequest(spans int, start time.Time) *collectorpb.ExportTraceServiceRequest {
	out := make([]*tracepb.Span, 0, spans)
	for i := 0; i < spans; i++ {
		trace := make([]byte, 16)
		span := make([]byte, 8)
		trace[0], trace[15] = byte(i>>8)|1, byte(i)
		span[0], span[7] = byte(i>>8)|1, byte(i)
		at := start.Add(time.Duration(i) * time.Millisecond)
		out = append(out, &tracepb.Span{
			TraceId:           trace,
			SpanId:            span,
			Name:              "http GET /work",
			Kind:              tracepb.Span_SPAN_KIND_SERVER,
			StartTimeUnixNano: uint64(at.UnixNano()),
			EndTimeUnixNano:   uint64(at.Add(time.Millisecond).UnixNano()),
			Attributes: []*commonpb.KeyValue{{
				Key:   "http.route",
				Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "/work"}},
			}},
		})
	}

	return &collectorpb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{{
				Key:   "service.name",
				Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "svc-001"}},
			}}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: out}},
		}},
	}
}

// T7: saturated ingest answers with explicit, retryable backpressure
// instead of admitting unbounded concurrent decode/convert work.
func TestD6RC05SaturatedIngestReturnsResourceExhausted(t *testing.T) {
	store, err := NewBoundedStore(Retention{MaxSpans: 10_000, MaxBytes: 64 << 20}, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	receiver := &Receiver{Store: store}

	// Hold the store so admitted exports stay in flight.
	store.mu.Lock()

	const callers = 16
	results := make(chan error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := receiver.Export(context.Background(), d6FloodRequest(50, time.Now()))
			results <- err
		}()
	}

	exhausted := 0
	deadline := time.After(2 * time.Second)
collect:
	for exhausted < callers {
		select {
		case err := <-results:
			if status.Code(err) != codes.ResourceExhausted {
				t.Errorf("export returned %v while ingest was saturated, want ResourceExhausted", err)
				continue
			}
			exhausted++
		case <-deadline:
			break collect
		}
	}
	store.mu.Unlock()
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil && status.Code(err) != codes.ResourceExhausted {
			t.Errorf("admitted export failed: %v", err)
		}
	}

	if exhausted == 0 {
		t.Fatalf("%d concurrent exports against a saturated sink produced no ResourceExhausted backpressure", callers)
	}
	if exhausted > callers-1 {
		t.Fatalf("every export was refused; admission must still admit work")
	}
}

// T7: retained span storage is preallocated to its bound and never grows
// by append-doubling (an unmodelled transient of up to 2x the slot array).
func TestD6RC05SpanStorageNeverGrowsPastItsBound(t *testing.T) {
	const maxSpans = 1_000
	store, err := NewBoundedStore(Retention{MaxSpans: maxSpans, MaxBytes: 64 << 20}, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	initial := cap(store.spans)
	if initial < maxSpans {
		t.Fatalf("span storage capacity %d is not preallocated to MaxSpans %d", initial, maxSpans)
	}

	base := time.Now()
	for batch := 0; batch < 40; batch++ {
		spans := ConvertResourceSpans(d6FloodRequest(333, base.Add(time.Duration(batch)*time.Second)).GetResourceSpans())
		store.Add(spans...)
		if cap(store.spans) != initial || cap(store.ingested) < maxSpans || cap(store.ingested) != cap(store.spans) {
			t.Fatalf("batch %d: span storage grew: cap(spans)=%d cap(ingested)=%d initial=%d",
				batch, cap(store.spans), cap(store.ingested), initial)
		}
		if retained, _, _ := store.Stats(); retained > maxSpans {
			t.Fatalf("batch %d: retained %d > MaxSpans %d", batch, retained, maxSpans)
		}
	}

	// A single batch larger than the bound keeps only the newest MaxSpans
	// and accounts every other span as evicted.
	big := ConvertResourceSpans(d6FloodRequest(2*maxSpans+7, base.Add(time.Hour)).GetResourceSpans())
	_, receivedBefore, droppedBefore := store.Stats()
	store.Add(big...)
	retained, received, dropped := store.Stats()
	if cap(store.spans) != initial {
		t.Fatalf("oversized batch grew span storage: cap=%d initial=%d", cap(store.spans), initial)
	}
	if retained != maxSpans || received-receivedBefore != len(big) || retained+dropped != received {
		t.Fatalf("oversized batch accounting: retained=%d received=%d(+%d) dropped=%d(+%d)",
			retained, received, received-receivedBefore, dropped, dropped-droppedBefore)
	}
}

// T7: the memory model must reserve the in-flight ingest it admits. With
// at least two concurrent decodes of a maximum-size OTLP request, the
// requirement must exceed retained + query + runtime by that much.
func TestD6RC05MemoryModelReservesInflightIngest(t *testing.T) {
	r := Retention{MaxSpans: 400_000, MaxBytes: 320 << 20}
	base := r.MaxBytes + QueryHeadroomBytes + RuntimeBaseBytes
	floor := int64(2) * int64(MaxRecvMessageBytes)
	if got := r.RequiredMemoryBytes(); got < base+floor {
		t.Fatalf("RequiredMemoryBytes=%d reserves %d bytes for in-flight ingest, want >= %d",
			got, got-base, floor)
	}
}
