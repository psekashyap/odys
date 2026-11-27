package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

func testTraceContext(t *testing.T) context.Context {
	t.Helper()

	traceID, err := trace.TraceIDFromHex(
		"00112233445566778899aabbccddeeff",
	)
	if err != nil {
		t.Fatal(err)
	}

	spanID, err := trace.SpanIDFromHex(
		"0102030405060708",
	)
	if err != nil {
		t.Fatal(err)
	}

	sc := trace.NewSpanContext(
		trace.SpanContextConfig{
			TraceID:    traceID,
			SpanID:     spanID,
			TraceFlags: trace.FlagsSampled,
		},
	)

	return trace.ContextWithSpanContext(
		context.Background(),
		sc,
	)
}

func decodeOneLog(
	t *testing.T,
	buffer *bytes.Buffer,
) map[string]any {
	t.Helper()

	line := strings.TrimSpace(buffer.String())
	if line == "" {
		t.Fatal("no JSON log emitted")
	}

	var got map[string]any
	if err := json.Unmarshal(
		[]byte(line),
		&got,
	); err != nil {
		t.Fatalf(
			"invalid JSON log: %v\n%s",
			err,
			line,
		)
	}

	return got
}

func TestJSONLoggerIncludesStandardCorrelationSchemaAndActiveTrace(
	t *testing.T,
) {
	var buffer bytes.Buffer

	logger, err := NewLogger(
		&buffer,
		"svc-014",
		"mid",
		"v1",
		"deadbeef",
	)
	if err != nil {
		t.Fatal(err)
	}

	logger.Request(
		testTraceContext(t),
		Correlation{
			RequestID:  "req-123",
			OrderID:    "order-456",
			EventID:    "evt-789",
			DecisionID: "decision-001",
		},
		"/orders",
		200,
		false,
	)

	got := decodeOneLog(t, &buffer)

	expected := map[string]string{
		"event":       "request_complete",
		"service":     "svc-014",
		"role":        "mid",
		"version":     "v1",
		"deploy_sha":  "deadbeef",
		"request_id":  "req-123",
		"trace_id":    "00112233445566778899aabbccddeeff",
		"span_id":     "0102030405060708",
		"order_id":    "order-456",
		"event_id":    "evt-789",
		"decision_id": "decision-001",
		"endpoint":    "/orders",
	}

	for key, want := range expected {
		value, ok := got[key].(string)
		if !ok || value != want {
			t.Fatalf(
				"%s=%v, want %q",
				key,
				got[key],
				want,
			)
		}
	}

	if got["status"] != float64(200) {
		t.Fatalf(
			"status=%v, want 200",
			got["status"],
		)
	}

	if got["degraded"] != false {
		t.Fatalf(
			"degraded=%v, want false",
			got["degraded"],
		)
	}
}

func TestLoggerKeepsCorrelationSchemaWhenIdentifiersAbsent(
	t *testing.T,
) {
	var buffer bytes.Buffer

	logger, err := NewLogger(
		&buffer,
		"svc-014",
		"mid",
		"v1",
		"deadbeef",
	)
	if err != nil {
		t.Fatal(err)
	}

	logger.QueuePublish(
		context.Background(),
		Correlation{},
		"q0",
		"ok",
	)

	got := decodeOneLog(t, &buffer)

	for _, field := range []string{
		"request_id",
		"trace_id",
		"span_id",
		"order_id",
		"event_id",
		"decision_id",
	} {
		value, ok := got[field].(string)
		if !ok {
			t.Fatalf(
				"standard correlation field %q missing",
				field,
			)
		}

		if value != "" {
			t.Fatalf(
				"%s=%q, want empty string",
				field,
				value,
			)
		}
	}
}

func TestLoggerExposesOnlyLocalResourceSlots(
	t *testing.T,
) {
	var buffer bytes.Buffer

	logger, err := NewLogger(
		&buffer,
		"svc-014",
		"mid",
		"v1",
		"deadbeef",
	)
	if err != nil {
		t.Fatal(err)
	}

	logger.Downstream(
		context.Background(),
		Correlation{RequestID: "req-1"},
		"c0",
		"timeout",
		true,
	)

	got := decodeOneLog(t, &buffer)

	if got["call_slot"] != "c0" {
		t.Fatalf(
			"call_slot=%v, want c0",
			got["call_slot"],
		)
	}

	for _, forbiddenKey := range []string{
		"target",
		"dependency",
		"callee",
		"url",
		"queue",
		"datastore",
		"server.address",
		"error",
		"error_message",
		"root_cause",
		"fault",
	} {
		if _, exists := got[forbiddenKey]; exists {
			t.Fatalf(
				"forbidden log key %q emitted",
				forbiddenKey,
			)
		}
	}
}

func TestLoggerNormalizesHostileOutcomeInsteadOfLoggingRawErrorText(
	t *testing.T,
) {
	var buffer bytes.Buffer

	logger, err := NewLogger(
		&buffer,
		"svc-014",
		"mid",
		"v1",
		"deadbeef",
	)
	if err != nil {
		t.Fatal(err)
	}

	const hostile = "dial tcp postgres.hidden.internal:5432 connection refused"

	logger.Datastore(
		context.Background(),
		Correlation{RequestID: "req-2"},
		"d0",
		"postgres",
		"query",
		hostile,
	)

	body := buffer.String()

	if strings.Contains(body, hostile) {
		t.Fatalf(
			"raw error text leaked into JSON log: %s",
			body,
		)
	}

	if strings.Contains(
		body,
		"postgres.hidden.internal:5432",
	) {
		t.Fatalf(
			"resource identity leaked into JSON log: %s",
			body,
		)
	}

	got := decodeOneLog(t, &buffer)

	if got["outcome"] != "error" {
		t.Fatalf(
			"outcome=%v, want normalized error",
			got["outcome"],
		)
	}
}

func TestQueueLogsUseOnlyQueueSlotAndSafeEventID(
	t *testing.T,
) {
	var buffer bytes.Buffer

	logger, err := NewLogger(
		&buffer,
		"svc-014",
		"worker",
		"v1",
		"deadbeef",
	)
	if err != nil {
		t.Fatal(err)
	}

	logger.QueueConsume(
		context.Background(),
		Correlation{
			EventID: "evt-safe-123",
		},
		"q3",
		"ok",
	)

	got := decodeOneLog(t, &buffer)

	if got["queue_slot"] != "q3" {
		t.Fatalf(
			"queue_slot=%v, want q3",
			got["queue_slot"],
		)
	}

	if got["event_id"] != "evt-safe-123" {
		t.Fatalf(
			"event_id=%v, want evt-safe-123",
			got["event_id"],
		)
	}

	if _, exists := got["queue"]; exists {
		t.Fatal("real queue identity field emitted")
	}
}

func TestNewLoggerRejectsMissingWriterOrService(
	t *testing.T,
) {
	if _, err := NewLogger(
		nil,
		"svc-014",
		"mid",
		"v1",
		"sha",
	); err == nil {
		t.Fatal("nil writer accepted")
	}

	var buffer bytes.Buffer

	if _, err := NewLogger(
		&buffer,
		"",
		"mid",
		"v1",
		"sha",
	); err == nil {
		t.Fatal("empty service accepted")
	}
}
