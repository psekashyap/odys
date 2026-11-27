package tracesink

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	collectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// d6RealisticMaxRequest builds an arena-shaped export (server spans with the
// runtime's attribute set, three resource attributes) as close to
// MaxRecvMessageBytes as possible.
func d6RealisticMaxRequest() (*collectorpb.ExportTraceServiceRequest, []byte) {
	str := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	base := time.Now()
	req := &collectorpb.ExportTraceServiceRequest{}
	for {
		spans := make([]*tracepb.Span, 0, 512)
		for i := 0; i < 512; i++ {
			n := len(req.ResourceSpans)*512 + i
			tid := make([]byte, 16)
			sid := make([]byte, 8)
			tid[0], tid[1], tid[2] = byte(n), byte(n>>8), byte(n>>16)|1
			sid[0], sid[1], sid[2] = byte(n), byte(n>>8), byte(n>>16)|1
			at := base.Add(time.Duration(n) * time.Microsecond)
			spans = append(spans, &tracepb.Span{
				TraceId: tid, SpanId: sid, ParentSpanId: sid,
				Name:              "http GET /work",
				Kind:              tracepb.Span_SPAN_KIND_SERVER,
				StartTimeUnixNano: uint64(at.UnixNano()),
				EndTimeUnixNano:   uint64(at.Add(3 * time.Millisecond).UnixNano()),
				Attributes: []*commonpb.KeyValue{
					str("http.request.method", "GET"), str("http.route", "/work"),
					{Key: "http.response.status_code", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 200}}},
					str("arena.slot", fmt.Sprintf("c%d", i%7)),
				},
				Status: &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK},
			})
		}
		req.ResourceSpans = append(req.ResourceSpans, &tracepb.ResourceSpans{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
				str("service.name", fmt.Sprintf("svc-%03d", len(req.ResourceSpans))),
				str("service.version", "v1"), str("deployment.environment", "arena"),
			}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
		})
		raw, _ := proto.Marshal(req)
		if len(raw) > MaxRecvMessageBytes {
			req.ResourceSpans = req.ResourceSpans[:len(req.ResourceSpans)-1]
			raw, _ = proto.Marshal(req)
			return req, raw
		}
	}
}

func d6Allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)

	return after.TotalAlloc - before.TotalAlloc
}

// T7 (memory model provenance): the decode and convert expansion factors
// the memory model charges per in-flight export upper-bound the measured
// allocation of a maximum-size arena-shaped export.
func TestD6RC05ExpansionFactorsBoundMeasuredAllocation(t *testing.T) {
	_, raw := d6RealisticMaxRequest()
	if len(raw) < MaxRecvMessageBytes/2 {
		t.Fatalf("fixture too small: %d bytes", len(raw))
	}

	var decoded collectorpb.ExportTraceServiceRequest
	decode := d6Allocated(func() {
		if err := proto.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
	})
	var spans []Span
	convert := d6Allocated(func() { spans = ConvertResourceSpans(decoded.GetResourceSpans()) })

	t.Logf("wire=%d bytes spans=%d decode=%d (%.2fx) convert=%d (%.2fx)",
		len(raw), len(spans), decode, float64(decode)/float64(len(raw)), convert, float64(convert)/float64(len(raw)))
	if decode > uint64(DecodeExpansionFactor)*uint64(len(raw)) {
		t.Fatalf("decode allocated %.2fx wire, model charges %dx", float64(decode)/float64(len(raw)), DecodeExpansionFactor)
	}
	if convert > uint64(ConvertExpansionFactor)*uint64(len(raw)) {
		t.Fatalf("convert allocated %.2fx wire, model charges %dx", float64(convert)/float64(len(raw)), ConvertExpansionFactor)
	}
}

// T7: the memory model includes in-flight ingest and preallocated span
// storage, and the requirement is exactly the sum of its documented terms.
func TestD6RC05MemoryModelTerms(t *testing.T) {
	r := Retention{MaxSpans: 400_000, MaxBytes: 320 << 20, RequiredSpans: 400_000, RequiredBytes: 320 << 20}
	ingest := int64(MaxIngestConnections*MaxConcurrentStreamsPerConnection)*int64(MaxRecvMessageBytes)*int64(DecodeExpansionFactor) +
		int64(MaxConcurrentExports)*int64(MaxRecvMessageBytes)*int64(ConvertExpansionFactor)
	if IngestHeadroomBytes != ingest {
		t.Fatalf("IngestHeadroomBytes=%d want %d", IngestHeadroomBytes, ingest)
	}
	if r.SpanSlotBytes() <= 0 {
		t.Fatal("span slot storage is not modelled")
	}
	want := r.MaxBytes + r.SpanSlotBytes() + QueryHeadroomBytes + IngestHeadroomBytes + RuntimeBaseBytes
	if got := r.RequiredMemoryBytes(); got != want {
		t.Fatalf("RequiredMemoryBytes=%d want %d", got, want)
	}
	// The pre-repair deployed contract (640 MiB / GOMEMLIMIT 576 MiB) that was
	// OOM-killed live must now be refused at startup.
	if err := CheckMemoryFit(r, 640<<20, 576<<20); err == nil {
		t.Fatal("the OOM-killed 640/576 MiB contract still passes CheckMemoryFit")
	}
	if err := CheckMemoryFit(r, 1024<<20, 960<<20); err != nil {
		t.Fatalf("the D6-RC-05 1024/960 MiB contract no longer fits: %v", err)
	}
}
