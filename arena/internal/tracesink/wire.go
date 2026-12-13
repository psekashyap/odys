// Package tracesink is the episode-scoped trace plane: a production-real
// OTLP/gRPC trace receiver with bounded in-episode storage and an HTTP
// readback endpoint for one observation window.
//
// It is deliberately not an observability platform. It receives exactly the
// spans the DAY4_FINAL OTel collector already exports (the collector gains a
// second `otlp` exporter beside its `debug` one; arena-node's tracer and
// endpoint are untouched), holds them for the length of one Arena episode,
// and answers one range query. It runs inside the episode namespace, is
// reachable only as a ClusterIP Service, and is destroyed with the namespace.
//
// The wire form below is the only trace representation that leaves the
// cluster. It is a faithful carrier of the OTLP span fields the BrainView
// trace plane projects from, with attribute types preserved across JSON so the
// conversion into brainview.RawSpan is deterministic. The sink itself
// applies no allowlist: the four-plane boundary is enforced where it always
// was, by brainview.Build.
package tracesink

import (
	"encoding/json"
	"strconv"
	"time"
)

// SchemaVersion identifies the readback document.
//
// v2 adds the retention report a reader needs to assess completeness of one
// requested window (CaptureStart, NewestStart, EvictedThrough). v3 adds the
// delivery barrier (ReportedAt, AsOf, LateInWindow). An older
// document cannot prove window completeness and is refused by the readback.
const SchemaVersion = "arena.tracesink.spans.v4"

// AttrValue is one span attribute with its OTLP type preserved. Exactly one
// field is set; an attribute whose OTLP value is of any other type (array,
// kvlist, bytes) is dropped rather than coerced.
type AttrValue struct {
	Str   *string  `json:"s,omitempty"`
	Int   *int64   `json:"i,omitempty"`
	Float *float64 `json:"f,omitempty"`
	Bool  *bool    `json:"b,omitempty"`
}

// Any returns the Go value, typed as the BrainView span projector expects
// (string, int64, float64, bool). A zero AttrValue returns nil.
func (a AttrValue) Any() any {
	switch {
	case a.Str != nil:
		return *a.Str
	case a.Int != nil:
		return *a.Int
	case a.Float != nil:
		return *a.Float
	case a.Bool != nil:
		return *a.Bool
	default:
		return nil
	}
}

// String renders the value in its canonical textual form. It is used for
// resource attributes, which the trace plane reads as strings.
func (a AttrValue) String() string {
	switch {
	case a.Str != nil:
		return *a.Str
	case a.Int != nil:
		return strconv.FormatInt(*a.Int, 10)
	case a.Float != nil:
		return strconv.FormatFloat(*a.Float, 'g', -1, 64)
	case a.Bool != nil:
		return strconv.FormatBool(*a.Bool)
	default:
		return ""
	}
}

func stringAttr(v string) AttrValue { return AttrValue{Str: &v} }
func intAttr(v int64) AttrValue     { return AttrValue{Int: &v} }
func floatAttr(v float64) AttrValue { return AttrValue{Float: &v} }
func boolAttr(v bool) AttrValue     { return AttrValue{Bool: &v} }

// Span is one received span in wire form. TraceID, SpanID and ParentSpanID
// are lowercase hex, exactly as the BrainView trace plane validates them. Kind and
// StatusCode carry the OTLP enum names (SPAN_KIND_*, STATUS_CODE_*).
type Span struct {
	TraceID       string    `json:"trace_id"`
	SpanID        string    `json:"span_id"`
	ParentSpanID  string    `json:"parent_span_id,omitempty"`
	Name          string    `json:"name"`
	Kind          string    `json:"kind"`
	Start         time.Time `json:"start"`
	End           time.Time `json:"end"`
	StatusCode    string    `json:"status_code"`
	StatusMessage string    `json:"status_message,omitempty"`
	// Events carries event names only. Event attributes and log bodies are
	// free text and are never received into the sink.
	Events     []string             `json:"events,omitempty"`
	Resource   map[string]string    `json:"resource,omitempty"`
	Attributes map[string]AttrValue `json:"attributes,omitempty"`
}

// Document is the readback payload for one window.
type Document struct {
	SchemaVersion string    `json:"schema_version"`
	Start         time.Time `json:"start"`
	End           time.Time `json:"end"`
	// Received is every span the sink accepted since it started; Dropped is
	// how many it discarded because a retention bound was reached. Dropped
	// alone says nothing about THIS window: EvictedThrough does (see Assess).
	Received int `json:"received"`
	Dropped  int `json:"dropped"`
	// Rejected is every span ingest admission refused (explicit
	// ResourceExhausted backpressure); RejectedThrough is the
	// latest start instant among them. A refused span may or may not have
	// been re-delivered by the exporter's retry, so a window it could have
	// started in is never provably complete (see Assess).
	Rejected        int       `json:"rejected"`
	RejectedThrough time.Time `json:"rejected_through,omitempty"`
	// Oldest is the start instant of the oldest span still retained, zero
	// when nothing is retained. It is informational: because spans arrive
	// out of start order it does not bound what was evicted.
	Oldest time.Time `json:"oldest,omitempty"`
	// CaptureStart is the instant the sink began accepting spans (its own
	// clock). A span exported before it cannot be in the sink.
	CaptureStart time.Time `json:"capture_start,omitempty"`
	// NewestStart is the latest span start the sink has ever received: the
	// capture horizon. It is zero until a span arrives.
	NewestStart time.Time `json:"newest_start,omitempty"`
	// EvictedThrough is the latest start instant among ALL spans the sink
	// ever evicted, zero when it evicted none. Every evicted span started at
	// or before it, whatever order the spans arrived in.
	EvictedThrough time.Time `json:"evicted_through,omitempty"`
	// ReportedAt is the sink's own clock when it answered.
	ReportedAt time.Time `json:"reported_at"`
	// AsOf is the delivery barrier the answer was taken at, zero when none
	// was asked for. With a barrier, Spans and NewestStart describe only
	// what the sink had accepted by AsOf.
	AsOf time.Time `json:"as_of,omitempty"`
	// LateInWindow counts retained spans starting inside [Start, End] that
	// the sink accepted after AsOf: delivered past the barrier, they are
	// not part of the answered window and prove it was not complete.
	LateInWindow int    `json:"late_in_window"`
	Spans        []Span `json:"spans"`
}

// Marshal encodes a document deterministically.
func Marshal(d Document) ([]byte, error) {
	if d.Spans == nil {
		d.Spans = []Span{}
	}
	d.SchemaVersion = SchemaVersion

	return json.Marshal(d)
}
