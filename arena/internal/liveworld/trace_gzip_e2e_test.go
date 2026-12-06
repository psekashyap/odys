package liveworld

import (
	"context"
	"net/http"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/psekashyap/odys/arena/internal/tracesink"
)

// TestV7TraceGzipExportReachesTheGateBReadback is DB5-001 / T1 end to end:
// a real OTLP/gRPC exporter compressing with gzip (the collector `otlp`
// exporter's default) exports into the real sink server, and the spans come
// back out through the same readback client Gate B's CollectTraces uses,
// with trace identity and parentage intact.
func TestV7TraceGzipExportReachesTheGateBReadback(t *testing.T) {
	server, err := tracesink.Listen(tracesink.Options{
		OTLPAddress: "127.0.0.1:0", QueryAddress: "127.0.0.1:0",
		// The deployed form: an explicit retention contract (LD-001).
		Retention: tracesink.Retention{MaxSpans: 1000, MaxBytes: 1 << 20},
	})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	serveCtx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- server.Serve(serveCtx) }()
	defer func() {
		stop()
		<-served
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	exporter, err := otlptracegrpc.New(ctx,
		otlptracegrpc.WithEndpoint(server.OTLPAddr().String()),
		otlptracegrpc.WithInsecure(),
		otlptracegrpc.WithCompressor("gzip"),
	)
	if err != nil {
		t.Fatalf("exporter: %v", err)
	}
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithSyncer(exporter),
		sdktrace.WithResource(resource.NewSchemaless(attribute.String("service.name", "svc-001"))),
	)
	tracer := provider.Tracer("arena-v7-test")

	windowStart := time.Now().UTC().Add(-time.Minute)
	var parent, child trace.SpanContext
	for batch := 0; batch < 3; batch++ {
		pctx, p := tracer.Start(ctx, "http GET /orders", trace.WithSpanKind(trace.SpanKindServer))
		_, c := tracer.Start(pctx, "call c0", trace.WithSpanKind(trace.SpanKindClient))
		c.End()
		p.End()
		parent, child = p.SpanContext(), c.SpanContext()
	}
	if err := provider.Shutdown(ctx); err != nil {
		t.Fatalf("export/shutdown (V6 failed here: gzip decompressor not installed): %v", err)
	}

	forward := &day5RecordingForward{baseURL: "http://" + server.QueryAddr().String()}
	// Every span was exported by Shutdown, so a barrier taken now covers
	// them all; every slice is answered at it (F1-02).
	barrier := time.Now().UTC()
	document, err := (traceReadbackClient{starter: forward, client: &http.Client{Timeout: 10 * time.Second}}).
		Collect(ctx, "arena-ep-v7", windowStart, time.Now().UTC().Add(time.Minute), barrier)
	if err != nil {
		t.Fatalf("readback: %v", err)
	}
	if !document.AsOf.Equal(barrier) || document.LateInWindow != 0 || document.ReportedAt.Before(barrier) {
		t.Fatalf("barrier as_of=%s late=%d reported=%s, want %s/0/>= barrier", document.AsOf, document.LateInWindow, document.ReportedAt, barrier)
	}
	if document.Received != 6 || len(document.Spans) != 6 || document.Dropped != 0 {
		t.Fatalf("received=%d spans=%d dropped=%d, want 6/6/0", document.Received, len(document.Spans), document.Dropped)
	}
	var sawChild bool
	for _, s := range document.Spans {
		if s.SpanID == child.SpanID().String() {
			sawChild = true
			if s.TraceID != child.TraceID().String() || s.ParentSpanID != parent.SpanID().String() {
				t.Fatalf("trace context not preserved: %+v", s)
			}
		}
		if s.Resource["service.name"] != "svc-001" {
			t.Fatalf("resource not preserved: %+v", s.Resource)
		}
	}
	if !sawChild {
		t.Fatal("last child span missing from readback")
	}

	// The v3 retention report survives the gzip export and the sliced
	// readback: the sink began capturing before any span, its horizon is
	// the newest span start, and it evicted nothing (LD-001/LD-002).
	newest := document.Spans[len(document.Spans)-1].Start
	if document.CaptureStart.IsZero() || document.CaptureStart.After(document.Spans[0].Start) {
		t.Fatalf("capture start=%s first span=%s", document.CaptureStart, document.Spans[0].Start)
	}
	if !document.NewestStart.Equal(newest) || !document.EvictedThrough.IsZero() {
		t.Fatalf("newest start=%s want %s; evicted through=%s", document.NewestStart, newest, document.EvictedThrough)
	}
}
