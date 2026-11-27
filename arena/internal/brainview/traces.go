package brainview

import (
	"regexp"
	"strings"
	"time"
)

// TraceInput is raw collector output: exported spans with their resource and
// attribute maps.
type TraceInput struct {
	Capture Capture
	Spans   []RawSpan
}

type RawSpan struct {
	TraceID      string
	SpanID       string
	ParentSpanID string
	Name         string
	Kind         string
	Start        time.Time
	End          time.Time
	StatusCode   string
	// StatusMessage and Events are free text; they are never projected.
	StatusMessage string
	Events        []string
	Resource      map[string]string
	Attributes    map[string]any
}

// Span is a Brain-visible span. Traces are the topology plane: Service is
// the real emitting service (resource service.name) and TraceID / SpanID /
// ParentSpanID carry the real call structure, so a caller's client span and
// its callee's server span reveal the real dependency edge here, and only
// here. Slot attributes are the same opaque local slots the log and metric
// planes use.
//
// Global resource attributes (server.address, db.system,
// messaging.destination.name, peer.service, URLs) are not emitted by the
// arena-node tracer (Day-4 D4-FOUND-004 source pin) and have no field here.
type Span struct {
	TraceID      string    `json:"trace_id"`
	SpanID       string    `json:"span_id"`
	ParentSpanID string    `json:"parent_span_id,omitempty"`
	Service      string    `json:"service"`
	Name         string    `json:"name"`
	Kind         string    `json:"kind"`
	Start        time.Time `json:"start"`
	End          time.Time `json:"end"`
	Status       string    `json:"status"`

	HTTPMethod      string `json:"http_method,omitempty"`
	HTTPRoute       string `json:"http_route,omitempty"`
	HTTPStatusCode  *int   `json:"http_status_code,omitempty"`
	DBOperation     string `json:"db_operation,omitempty"`
	CallSlot        string `json:"call_slot,omitempty"`
	QueueSlot       string `json:"queue_slot,omitempty"`
	DatastoreSlot   string `json:"datastore_slot,omitempty"`
	EndpointIndex   *int   `json:"endpoint_index,omitempty"`
	ConsumerAttempt *int   `json:"consumer_attempt,omitempty"`
	MessageID       string `json:"message_id,omitempty"`
	CacheHit        *bool  `json:"cache_hit,omitempty"`
}

var spanKinds = set("SERVER", "CLIENT", "PRODUCER", "CONSUMER", "INTERNAL")

var spanStatuses = set("UNSET", "OK", "ERROR")

// Span names the arena-node emits. The server span embeds only the
// service's own inbound route.
var spanNamePatterns = []*regexp.Regexp{
	regexp.MustCompile(`^http (GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS) /[A-Za-z0-9._~/-]{0,127}$`),
	regexp.MustCompile(`^http client$`),
	regexp.MustCompile(`^datastore (query|insert|get|set)$`),
	regexp.MustCompile(`^queue (publish|consume)$`),
}

func projectSpanName(name string) string {
	for _, p := range spanNamePatterns {
		if p.MatchString(name) {
			return name
		}
	}

	return otherValue
}

func projectSpans(spans []RawSpan, w Window) []Span {
	return projectSpansWith(callSlotPattern, spans, w)
}

// projectSpansWith is projectSpans under a profile's call-slot grammar.
func projectSpansWith(callSlot *regexp.Regexp, spans []RawSpan, w Window) []Span {
	out := make([]Span, 0, len(spans))
	for _, rs := range spans {
		if s, ok := projectSpan(callSlot, rs, w); ok {
			out = append(out, s)
		}
	}
	sortSpans(out)

	return out
}

func projectSpan(callSlot *regexp.Regexp, rs RawSpan, w Window) (Span, bool) {
	start, end := rs.Start.UTC(), rs.End.UTC()
	if !w.contains(start) || end.Before(start) {
		return Span{}, false
	}
	s := Span{
		TraceID:      validTraceID(rs.TraceID),
		SpanID:       validSpanID(rs.SpanID),
		ParentSpanID: validSpanID(rs.ParentSpanID),
		Service:      matched(rs.Resource["service.name"], serviceNamePattern),
		Name:         projectSpanName(rs.Name),
		Kind:         closed(strings.ToUpper(strings.TrimPrefix(rs.Kind, "SPAN_KIND_")), spanKinds),
		Start:        start,
		End:          end,
		Status:       closed(strings.ToUpper(strings.TrimPrefix(rs.StatusCode, "STATUS_CODE_")), spanStatuses),
	}
	if s.TraceID == "" || s.SpanID == "" || s.Service == "" {
		return Span{}, false
	}
	if s.Kind == "" {
		s.Kind = otherValue
	}
	if s.Status == "" {
		s.Status = "UNSET"
	}

	a := rs.Attributes
	s.HTTPMethod = closed(attrString(a, "http.request.method"), httpMethods)
	s.HTTPRoute = matched(attrString(a, "http.route"), endpointPattern)
	if v, ok := attrInt(a, "http.response.status_code"); ok && v >= 100 && v <= 599 {
		s.HTTPStatusCode = intPtr(v)
	}
	s.DBOperation = closed(attrString(a, "db.operation.name"), datastoreOps)
	s.CallSlot = matched(attrString(a, "arena.call.slot"), callSlot)
	s.QueueSlot = matched(attrString(a, "arena.queue.slot"), queueSlotPattern)
	s.DatastoreSlot = matched(attrString(a, "arena.datastore.slot"), datastoreSlotPattern)
	if v, ok := attrInt(a, "arena.endpoint.index"); ok && v >= 0 && v <= 10_000 {
		s.EndpointIndex = intPtr(v)
	}
	if v, ok := attrInt(a, "arena.consumer.attempt"); ok && v >= 0 && v <= 1_000_000 {
		s.ConsumerAttempt = intPtr(v)
	}
	s.MessageID = matched(attrString(a, "messaging.message.id"), eventIDPattern)
	if v, ok := a["arena.cache.hit"].(bool); ok {
		s.CacheHit = boolPtr(v)
	}

	return s, true
}

func attrString(a map[string]any, key string) string {
	s, _ := a[key].(string)

	return s
}

func attrInt(a map[string]any, key string) (int, bool) {
	switch v := a[key].(type) {
	case int:
		return v, true
	case int64:
		if v >= -1<<31 && v < 1<<31 {
			return int(v), true
		}
	}

	return 0, false
}

func sortSpans(xs []Span) {
	sortedByKey(xs, func(a, b Span) int {
		if c := cmpString(a.TraceID, b.TraceID); c != 0 {
			return c
		}
		if c := cmpTime(a.Start, b.Start); c != 0 {
			return c
		}

		return cmpString(a.SpanID, b.SpanID)
	})
}
