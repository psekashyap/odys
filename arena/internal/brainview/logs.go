package brainview

import (
	"encoding/json"
	"math"
	"regexp"
	"time"
)

// LogInput is raw collector output: one JSON object per line as emitted by
// the arena-node structured logger.
type LogInput struct {
	Capture Capture
	Lines   [][]byte
}

// LogRecord is a Brain-visible log line: symptom and correlation fields
// only. Slots are service-local and opaque; there is no field that can hold
// a callee, queue or datastore identity, a URL, or experiment state.
// Optional fields are pointers or omitted strings so that "not logged" is
// never rendered as zero, false or "".
type LogRecord struct {
	At      time.Time `json:"at"`
	Event   string    `json:"event"`
	Service string    `json:"service"`
	Role    string    `json:"role,omitempty"`

	RequestID  string `json:"request_id,omitempty"`
	TraceID    string `json:"trace_id,omitempty"`
	SpanID     string `json:"span_id,omitempty"`
	OrderID    string `json:"order_id,omitempty"`
	EventID    string `json:"event_id,omitempty"`
	DecisionID string `json:"decision_id,omitempty"`

	Endpoint  string   `json:"endpoint,omitempty"`
	Status    *int     `json:"status,omitempty"`
	Degraded  *bool    `json:"degraded,omitempty"`
	Outcome   string   `json:"outcome,omitempty"`
	Required  *bool    `json:"required,omitempty"`
	Attempt   *int     `json:"attempt,omitempty"`
	LatencyMS *float64 `json:"latency_ms,omitempty"`

	CallSlot      string `json:"call_slot,omitempty"`
	QueueSlot     string `json:"queue_slot,omitempty"`
	DatastoreSlot string `json:"datastore_slot,omitempty"`
	DatastoreKind string `json:"kind,omitempty"`
	Op            string `json:"op,omitempty"`
}

// projectLogs keeps a line only when it parses, carries a known event, a
// valid emitting service and a timestamp inside the window. It then reads
// exactly the named keys below; every other key in the line is ignored.
func projectLogs(lines [][]byte, w Window) []LogRecord {
	return projectLogsWith(callSlotPattern, lines, w)
}

// projectLogsWith is projectLogs under a profile's call-slot grammar.
func projectLogsWith(callSlot *regexp.Regexp, lines [][]byte, w Window) []LogRecord {
	out := make([]LogRecord, 0, len(lines))
	for _, line := range lines {
		if r, ok := projectLogLine(callSlot, line, w); ok {
			out = append(out, r)
		}
	}
	sortLogs(out)

	return out
}

func projectLogLine(callSlot *regexp.Regexp, line []byte, w Window) (LogRecord, bool) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(line, &raw); err != nil {
		return LogRecord{}, false
	}
	f := rawFields(raw)

	at, ok := f.time("time")
	if !ok || !w.contains(at) {
		return LogRecord{}, false
	}
	event := f.str("event")
	if !logEvents[event] {
		return LogRecord{}, false
	}
	service := matched(f.str("service"), serviceNamePattern)
	if service == "" {
		return LogRecord{}, false
	}

	r := LogRecord{
		At:      at,
		Event:   event,
		Service: service,
		Role:    closed(f.str("role"), serviceRoles),

		RequestID:  matched(f.str("request_id"), requestIDPattern),
		TraceID:    validTraceID(f.str("trace_id")),
		SpanID:     validSpanID(f.str("span_id")),
		OrderID:    matched(f.str("order_id"), opaqueIDPattern),
		EventID:    matched(f.str("event_id"), eventIDPattern),
		DecisionID: matched(f.str("decision_id"), opaqueIDPattern),

		Endpoint: matched(f.str("endpoint"), endpointPattern),
		Outcome:  closed(f.str("outcome"), outcomes),

		CallSlot:      matched(f.str("call_slot"), callSlot),
		QueueSlot:     matched(f.str("queue_slot"), queueSlotPattern),
		DatastoreSlot: matched(f.str("datastore_slot"), datastoreSlotPattern),
		DatastoreKind: closed(f.str("kind"), datastoreKinds),
		Op:            closed(f.str("op"), datastoreOps),
	}
	if s, ok := f.int("status"); ok && s >= 100 && s <= 599 {
		r.Status = intPtr(s)
	}
	if b, ok := f.bool("degraded"); ok {
		r.Degraded = boolPtr(b)
	}
	if b, ok := f.bool("required"); ok {
		r.Required = boolPtr(b)
	}
	if a, ok := f.int("attempt"); ok && a >= 0 && a <= 1_000_000 {
		r.Attempt = intPtr(a)
	}
	if l, ok := f.float("latency_ms"); ok && l >= 0 {
		r.LatencyMS = &l
	}

	return r, true
}

func sortLogs(xs []LogRecord) {
	sortedByKey(xs, func(a, b LogRecord) int {
		if c := cmpTime(a.At, b.At); c != 0 {
			return c
		}
		if c := cmpString(a.Service, b.Service); c != 0 {
			return c
		}
		if c := cmpString(a.TraceID, b.TraceID); c != 0 {
			return c
		}
		if c := cmpString(a.SpanID, b.SpanID); c != 0 {
			return c
		}

		return cmpString(a.Event, b.Event)
	})
}

// rawFields reads individual named keys with strict per-key typing. A key
// with the wrong JSON type is treated as absent, never coerced.
type rawFields map[string]json.RawMessage

func (f rawFields) str(key string) string {
	var s string
	if v, ok := f[key]; ok && json.Unmarshal(v, &s) == nil {
		return s
	}

	return ""
}

func (f rawFields) bool(key string) (bool, bool) {
	var b bool
	if v, ok := f[key]; ok && json.Unmarshal(v, &b) == nil {
		return b, true
	}

	return false, false
}

// number accepts only a bare JSON number; a quoted "123" is not a number.
func (f rawFields) number(key string) (json.Number, bool) {
	var n json.Number
	v, ok := f[key]
	if !ok || len(v) == 0 || v[0] == '"' || json.Unmarshal(v, &n) != nil || n == "" {
		return "", false
	}

	return n, true
}

func (f rawFields) int(key string) (int, bool) {
	n, ok := f.number(key)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	if err != nil || i < math.MinInt32 || i > math.MaxInt32 {
		return 0, false
	}

	return int(i), true
}

func (f rawFields) float(key string) (float64, bool) {
	n, ok := f.number(key)
	if !ok {
		return 0, false
	}
	x, err := n.Float64()
	if err != nil || math.IsNaN(x) || math.IsInf(x, 0) {
		return 0, false
	}

	return x, true
}

func (f rawFields) time(key string) (time.Time, bool) {
	s := f.str(key)
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}

	return t.UTC(), true
}
