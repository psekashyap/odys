package tracesink

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	collectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

var base = time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)

func kv(key string, v *commonpb.AnyValue) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: key, Value: v}
}

func str(s string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}}
}

func i64(v int64) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}
}

func f64(v float64) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: v}}
}

func boolean(v bool) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: v}}
}

func otlpSpan(traceID, spanID, parent []byte, offset time.Duration) *tracepb.Span {
	return &tracepb.Span{
		TraceId:           traceID,
		SpanId:            spanID,
		ParentSpanId:      parent,
		Name:              "http GET /orders",
		Kind:              tracepb.Span_SPAN_KIND_SERVER,
		StartTimeUnixNano: uint64(base.Add(offset).UnixNano()),
		EndTimeUnixNano:   uint64(base.Add(offset + 20*time.Millisecond).UnixNano()),
		Status:            &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK, Message: "fine"},
		Attributes: []*commonpb.KeyValue{
			kv("http.request.method", str("GET")),
			kv("http.response.status_code", i64(200)),
			kv("arena.cache.hit", boolean(true)),
			kv("arena.sample.ratio", f64(0.25)),
			kv("arena.call.slot", str("c0")),
			kv("arena.unsupported.list", &commonpb.AnyValue{
				Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{}},
			}),
		},
		Events: []*tracepb.Span_Event{{
			Name:       "retry",
			Attributes: []*commonpb.KeyValue{kv("detail", str("secret-ish free text"))},
		}},
	}
}

func request(spans ...*tracepb.Span) *collectorpb.ExportTraceServiceRequest {
	return &collectorpb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
				kv("service.name", str("svc-orders")),
				kv("service.instance.replicas", i64(3)),
			}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
		}},
	}
}

// TestReceiverPreservesTheFieldsTheTracePlaneProjectsFrom is the conversion
// contract: every field brainview's span projector reads must survive OTLP
// -> wire with its type intact, and nothing else may be invented.
func TestReceiverPreservesTheFieldsTheTracePlaneProjectsFrom(t *testing.T) {
	t.Parallel()

	store := NewStore(0)
	r := &Receiver{Store: store}

	traceID := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanID := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	parent := []byte{8, 7, 6, 5, 4, 3, 2, 1}

	if _, err := r.Export(nil, request(otlpSpan(traceID, spanID, parent, 0))); err != nil {
		t.Fatalf("export: %v", err)
	}

	doc := store.Query(base.Add(-time.Minute), base.Add(time.Minute))
	if len(doc.Spans) != 1 {
		t.Fatalf("spans=%d want 1", len(doc.Spans))
	}
	s := doc.Spans[0]

	if s.TraceID != "0102030405060708090a0b0c0d0e0f10" {
		t.Errorf("trace id=%q", s.TraceID)
	}
	if s.SpanID != "0102030405060708" || s.ParentSpanID != "0807060504030201" {
		t.Errorf("span ids=%q/%q", s.SpanID, s.ParentSpanID)
	}
	if s.Kind != "SPAN_KIND_SERVER" {
		t.Errorf("kind=%q; brainview trims the SPAN_KIND_ prefix", s.Kind)
	}
	if s.StatusCode != "STATUS_CODE_OK" {
		t.Errorf("status=%q; brainview trims the STATUS_CODE_ prefix", s.StatusCode)
	}
	if !s.Start.Equal(base) || !s.End.Equal(base.Add(20*time.Millisecond)) {
		t.Errorf("window=%s..%s", s.Start, s.End)
	}
	if s.Resource["service.name"] != "svc-orders" {
		t.Errorf("resource service.name=%q", s.Resource["service.name"])
	}
	if s.Resource["service.instance.replicas"] != "3" {
		t.Errorf("non-string resource attribute lost: %q", s.Resource["service.instance.replicas"])
	}

	if got := s.Attributes["http.request.method"].Any(); got != "GET" {
		t.Errorf("method=%#v want string GET", got)
	}
	if got := s.Attributes["http.response.status_code"].Any(); got != int64(200) {
		t.Errorf("status code=%#v want int64 200; brainview only reads int/int64", got)
	}
	if got := s.Attributes["arena.cache.hit"].Any(); got != true {
		t.Errorf("cache hit=%#v want bool true", got)
	}
	if got := s.Attributes["arena.sample.ratio"].Any(); got != 0.25 {
		t.Errorf("ratio=%#v want float64", got)
	}
	if _, ok := s.Attributes["arena.unsupported.list"]; ok {
		t.Error("a non-scalar OTLP attribute was coerced instead of dropped")
	}

	if !reflect.DeepEqual(s.Events, []string{"retry"}) {
		t.Errorf("events=%#v want names only", s.Events)
	}
}

// TestInvalidSpanIdentitiesAreDropped: a span with no usable trace or span
// id cannot be placed in the topology plane.
func TestInvalidSpanIdentitiesAreDropped(t *testing.T) {
	t.Parallel()

	store := NewStore(0)
	r := &Receiver{Store: store}
	zeros := make([]byte, 16)

	if _, err := r.Export(nil, request(
		otlpSpan(zeros, []byte{1, 2, 3, 4, 5, 6, 7, 8}, nil, 0),
		otlpSpan([]byte{9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9}, nil, nil, time.Second),
	)); err != nil {
		t.Fatalf("export: %v", err)
	}

	if _, _, _ = store.Stats(); len(store.Query(time.Time{}, time.Time{}).Spans) != 0 {
		t.Fatal("a span with an invalid identity was stored")
	}
}

// TestRetentionDropsTheOldestAndReportsIt: dropping the newest would
// silently lose the fault interval, and reporting nothing would let an
// incomplete window be archived as COMPLETE.
func TestRetentionDropsTheOldestAndReportsIt(t *testing.T) {
	t.Parallel()

	store := NewStore(2)
	for i := 0; i < 5; i++ {
		store.Add(Span{
			TraceID: "t", SpanID: "s" + string(rune('0'+i)),
			Start: base.Add(time.Duration(i) * time.Second),
		})
	}

	doc := store.Query(base, base.Add(time.Minute))
	if doc.Received != 5 || doc.Dropped != 3 {
		t.Fatalf("received=%d dropped=%d want 5/3", doc.Received, doc.Dropped)
	}
	if len(doc.Spans) != 2 {
		t.Fatalf("retained=%d want 2", len(doc.Spans))
	}
	if !doc.Spans[0].Start.Equal(base.Add(3 * time.Second)) {
		t.Errorf("oldest retained=%s; the newest spans must survive", doc.Spans[0].Start)
	}
	if !doc.Oldest.Equal(base.Add(3 * time.Second)) {
		t.Errorf("oldest=%s want the first retained start", doc.Oldest)
	}
}

// TestQueryIsWindowedAndDeterministic.
func TestQueryIsWindowedAndDeterministic(t *testing.T) {
	t.Parallel()

	store := NewStore(0)
	// The report carries the sink's own clock; freeze it so two answers of
	// an unchanged store are byte-identical.
	sinkNow := base.Add(2 * time.Hour)
	store.now = func() time.Time { return sinkNow }
	store.Add(
		Span{TraceID: "b", SpanID: "2", Start: base.Add(time.Second)},
		Span{TraceID: "a", SpanID: "1", Start: base.Add(time.Second)},
		Span{TraceID: "c", SpanID: "3", Start: base.Add(time.Hour)},
	)

	doc := store.Query(base, base.Add(time.Minute))
	if len(doc.Spans) != 2 {
		t.Fatalf("spans=%d want 2 (the out-of-window span must be excluded)", len(doc.Spans))
	}
	if doc.Spans[0].TraceID != "a" || doc.Spans[1].TraceID != "b" {
		t.Fatalf("order=%q,%q want deterministic (start, trace, span)", doc.Spans[0].TraceID, doc.Spans[1].TraceID)
	}

	first, err := Marshal(store.Query(base, base.Add(time.Minute)))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	second, err := Marshal(store.Query(base, base.Add(time.Minute)))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(first) != string(second) {
		t.Fatal("readback is not deterministic for an unchanged store")
	}
}

// TestHandlerServesOnlyABoundedRangeReadback: the sink has no ingest,
// delete or configuration route, and refuses an unbounded query.
func TestHandlerServesOnlyABoundedRangeReadback(t *testing.T) {
	t.Parallel()

	store := NewStore(0)
	store.Add(Span{TraceID: "a", SpanID: "1", Start: base})
	server := httptest.NewServer(Handler(store))
	defer server.Close()

	get := func(path string) int {
		res, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatalf("get %s: %v", path, err)
		}
		defer res.Body.Close()

		return res.StatusCode
	}

	if code := get(HealthPath); code != http.StatusOK {
		t.Errorf("healthz=%d", code)
	}
	if code := get(QueryPath); code != http.StatusBadRequest {
		t.Errorf("unbounded query=%d want 400", code)
	}
	if code := get(QueryPath + "?start=nonsense&end=nonsense"); code != http.StatusBadRequest {
		t.Errorf("bad range=%d want 400", code)
	}

	res, err := http.Post(server.URL+QueryPath, "application/json", nil)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST to the readback=%d want 405", res.StatusCode)
	}

	ok, err := http.Get(server.URL + QueryPath +
		"?start=" + base.Add(-time.Minute).Format(time.RFC3339Nano) +
		"&end=" + base.Add(time.Minute).Format(time.RFC3339Nano))
	if err != nil {
		t.Fatalf("range get: %v", err)
	}
	defer ok.Body.Close()

	var doc Document
	if err := json.NewDecoder(ok.Body).Decode(&doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.SchemaVersion != SchemaVersion || len(doc.Spans) != 1 {
		t.Fatalf("document=%+v", doc)
	}
}

// TestAttributeTypesSurviveTheJSONReadback pins the round trip the live
// environment depends on: a JSON decode must not turn an int64 attribute
// into a float64, which the BrainView trace projector would then ignore.
func TestAttributeTypesSurviveTheJSONReadback(t *testing.T) {
	t.Parallel()

	store := NewStore(0)
	store.Add(Span{
		TraceID: "a", SpanID: "1", Start: base,
		Attributes: map[string]AttrValue{
			"arena.endpoint.index": intAttr(7),
			"arena.cache.hit":      boolAttr(false),
			"http.request.method":  stringAttr("POST"),
			"arena.sample.ratio":   floatAttr(0.5),
		},
	})

	body, err := Marshal(store.Query(base, base))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var doc Document
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	a := doc.Spans[0].Attributes
	if got := a["arena.endpoint.index"].Any(); got != int64(7) {
		t.Errorf("endpoint index=%#v want int64 7", got)
	}
	if got := a["arena.cache.hit"].Any(); got != false {
		t.Errorf("cache hit=%#v want bool false (a genuine false, not absent)", got)
	}
	if got := a["http.request.method"].Any(); got != "POST" {
		t.Errorf("method=%#v", got)
	}
	if got := a["arena.sample.ratio"].Any(); got != 0.5 {
		t.Errorf("ratio=%#v", got)
	}
}
