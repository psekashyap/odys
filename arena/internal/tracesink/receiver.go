package tracesink

import (
	"context"
	"encoding/hex"
	"sync/atomic"
	"time"

	collectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
)

// Receiver is the OTLP/gRPC TraceService the OTel collector exports to. It
// is the collector's ordinary downstream: the same protocol, the same
// service, no arena-specific handshake.
type Receiver struct {
	collectorpb.UnimplementedTraceServiceServer

	Store *Store

	// inflight counts exports admitted into conversion and storage. At most
	// MaxConcurrentExports are admitted at once; a saturated sink
	// refuses with explicit, retryable backpressure instead of converting
	// unboundedly many requests concurrently.
	inflight atomic.Int64
}

// ingestRetryDelay is the backoff the sink asks a refused exporter to wait.
const ingestRetryDelay = time.Second

func (r *Receiver) tryAdmit() bool {
	for {
		current := r.inflight.Load()
		if current >= MaxConcurrentExports {
			return false
		}
		if r.inflight.CompareAndSwap(current, current+1) {
			return true
		}
	}
}

// admitted reports how many exports are currently admitted.
func (r *Receiver) admitted() int {
	return int(r.inflight.Load())
}

var _ collectorpb.TraceServiceServer = (*Receiver)(nil)

// Export converts and stores the request's spans. It never logs span
// contents. When every span was accepted it returns an empty success
// response, as an OTLP endpoint that accepted everything must; spans it
// dropped for an invalid identity are reported as an OTLP partial success
// rather than silently acknowledged.
//
// When MaxConcurrentExports exports are already being converted and
// stored, the request is refused with ResourceExhausted carrying RetryInfo
// (the OTLP exporter retries it after the delay). A refusal is never
// silent: the refused span count and the latest start among them are
// recorded, and a window they could belong to is assessed INCOMPLETE.
func (r *Receiver) Export(_ context.Context, req *collectorpb.ExportTraceServiceRequest) (*collectorpb.ExportTraceServiceResponse, error) {
	if !r.tryAdmit() {
		r.Store.NoteRejected(countSpans(req.GetResourceSpans()), latestStart(req.GetResourceSpans()))

		st := status.New(codes.ResourceExhausted, "trace sink ingest is saturated; retry later")
		if detailed, err := st.WithDetails(&errdetails.RetryInfo{
			RetryDelay: durationpb.New(ingestRetryDelay),
		}); err == nil {
			st = detailed
		}

		return nil, st.Err()
	}
	defer r.inflight.Add(-1)

	spans := ConvertResourceSpans(req.GetResourceSpans())
	r.Store.Add(spans...)

	resp := &collectorpb.ExportTraceServiceResponse{}
	if rejected := countSpans(req.GetResourceSpans()) - len(spans); rejected > 0 {
		resp.PartialSuccess = &collectorpb.ExportTracePartialSuccess{
			RejectedSpans: int64(rejected),
			ErrorMessage:  "spans without a valid trace or span id were dropped",
		}
	}

	return resp, nil
}

// latestStart is the latest start instant among the request's spans, zero
// when it has none. It reads only the decoded timestamps; nothing is
// converted for a refused request.
func latestStart(in []*tracepb.ResourceSpans) time.Time {
	var latest uint64
	for _, rs := range in {
		for _, ss := range rs.GetScopeSpans() {
			for _, sp := range ss.GetSpans() {
				if sp.GetStartTimeUnixNano() > latest {
					latest = sp.GetStartTimeUnixNano()
				}
			}
		}
	}
	if latest == 0 {
		return time.Time{}
	}

	return unixNano(latest)
}

func countSpans(in []*tracepb.ResourceSpans) int {
	n := 0
	for _, rs := range in {
		for _, ss := range rs.GetScopeSpans() {
			n += len(ss.GetSpans())
		}
	}

	return n
}

// ConvertResourceSpans flattens an OTLP payload into wire spans. A span with
// no valid trace or span id is dropped: it cannot be placed in the topology
// plane and the BrainView trace projector would reject it anyway.
func ConvertResourceSpans(in []*tracepb.ResourceSpans) []Span {
	var out []Span
	for _, rs := range in {
		resource := resourceStrings(rs.GetResource().GetAttributes())
		for _, ss := range rs.GetScopeSpans() {
			for _, sp := range ss.GetSpans() {
				s, ok := convertSpan(sp, resource)
				if !ok {
					continue
				}
				out = append(out, s)
			}
		}
	}

	return out
}

func convertSpan(sp *tracepb.Span, resource map[string]string) (Span, bool) {
	traceID := hexID(sp.GetTraceId())
	spanID := hexID(sp.GetSpanId())
	if traceID == "" || spanID == "" {
		return Span{}, false
	}
	s := Span{
		TraceID:      traceID,
		SpanID:       spanID,
		ParentSpanID: hexID(sp.GetParentSpanId()),
		Name:         sp.GetName(),
		Kind:         sp.GetKind().String(),
		Start:        unixNano(sp.GetStartTimeUnixNano()),
		End:          unixNano(sp.GetEndTimeUnixNano()),
		StatusCode:   sp.GetStatus().GetCode().String(),
		Resource:     resource,
		Attributes:   attrMap(sp.GetAttributes()),
	}
	if msg := sp.GetStatus().GetMessage(); msg != "" {
		s.StatusMessage = msg
	}
	for _, ev := range sp.GetEvents() {
		// Names only: event attributes and bodies are free text.
		s.Events = append(s.Events, ev.GetName())
	}

	return s, true
}

// hexID returns the lowercase hex id, or "" when the id is absent or
// all-zero (OTLP treats an all-zero id as invalid).
func hexID(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	zero := true
	for _, c := range b {
		if c != 0 {
			zero = false
			break
		}
	}
	if zero {
		return ""
	}

	return hex.EncodeToString(b)
}

func unixNano(n uint64) time.Time {
	if n == 0 {
		return time.Time{}
	}

	return time.Unix(0, int64(n)).UTC()
}

func attrMap(kvs []*commonpb.KeyValue) map[string]AttrValue {
	if len(kvs) == 0 {
		return nil
	}
	out := make(map[string]AttrValue, len(kvs))
	for _, kv := range kvs {
		v, ok := attrValue(kv.GetValue())
		if !ok || kv.GetKey() == "" {
			continue
		}
		out[kv.GetKey()] = v
	}
	if len(out) == 0 {
		return nil
	}

	return out
}

// attrValue keeps the four scalar OTLP types. Arrays, kvlists and bytes have
// no scalar meaning in the BrainView trace plane and are dropped rather than
// stringified into something the projector might then accept.
func attrValue(v *commonpb.AnyValue) (AttrValue, bool) {
	switch value := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return stringAttr(value.StringValue), true
	case *commonpb.AnyValue_IntValue:
		return intAttr(value.IntValue), true
	case *commonpb.AnyValue_DoubleValue:
		return floatAttr(value.DoubleValue), true
	case *commonpb.AnyValue_BoolValue:
		return boolAttr(value.BoolValue), true
	default:
		return AttrValue{}, false
	}
}

func resourceStrings(kvs []*commonpb.KeyValue) map[string]string {
	if len(kvs) == 0 {
		return nil
	}
	out := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		v, ok := attrValue(kv.GetValue())
		if !ok || kv.GetKey() == "" {
			continue
		}
		out[kv.GetKey()] = v.String()
	}
	if len(out) == 0 {
		return nil
	}

	return out
}
