package telemetry

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func exposition(t *testing.T, m *Metrics) string {
	t.Helper()
	m.ObserveHTTP("/work", "200", 7*time.Millisecond)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	raw, _ := io.ReadAll(rec.Result().Body)

	return string(raw)
}

// Absent latency buckets: the exposition is NewMetrics' (DefBuckets), byte
// for byte; present: the four latency histograms carry exactly them.
func TestLatencyBucketsDefaultAndExplicit(t *testing.T) {
	a, err := NewMetrics("svc-001")
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewMetricsWithLatencyBuckets("svc-001", nil)
	if err != nil {
		t.Fatal(err)
	}
	if ea, eb := exposition(t, a), exposition(t, b); ea != eb {
		t.Fatal("nil latency buckets changed the exposition")
	}
	// The default is literally prometheus.DefBuckets: these 11 bounds and +Inf, nothing else.
	e := exposition(t, a)
	n := strings.Count(e, `http_request_duration_seconds_bucket{endpoint="/work",service="svc-001",le=`)
	for _, le := range []string{"0.005", "0.01", "0.025", "0.05", "0.1", "0.25", "0.5", "1", "2.5", "5", "10", "+Inf"} {
		if !strings.Contains(e, `http_request_duration_seconds_bucket{endpoint="/work",service="svc-001",le="`+le+`"}`) {
			t.Fatalf("default bucket le=%s missing", le)
		}
	}
	if n != 12 {
		t.Fatalf("%d default buckets, want the 12 of DefBuckets", n)
	}
	c, err := NewMetricsWithLatencyBuckets("svc-001", []float64{0.005, 0.00575, 0.0066125, 0.00760437, 0.00874503})
	if err != nil {
		t.Fatal(err)
	}
	e = exposition(t, c)
	if !strings.Contains(e, `http_request_duration_seconds_bucket{endpoint="/work",service="svc-001",le="0.00760437"} 1`) ||
		strings.Contains(e, `http_request_duration_seconds_bucket{endpoint="/work",service="svc-001",le="10"}`) {
		t.Fatalf("explicit buckets not exposed:\n%s", e)
	}
	for _, bad := range [][]float64{{0.01, 0.01}, {-1, 1}, {0.2, 0.1}} {
		if _, err := NewMetricsWithLatencyBuckets("svc-001", bad); err == nil {
			t.Errorf("%v admitted", bad)
		}
	}
}

// C-F08: queue_redelivered_total is absent until the first redelivery (the
// default exposition is unchanged), then counted per queue slot.
func TestQueueRedeliveredCounter(t *testing.T) {
	m, err := NewMetrics("svc-001")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(exposition(t, m), QueueRedeliveredMetric) {
		t.Fatal("redelivery counter exposed before any redelivery")
	}
	m.IncQueueRedelivered("q0")
	m.IncQueueRedelivered("q0")
	if e := exposition(t, m); !strings.Contains(e, `queue_redelivered_total{queue_slot="q0",service="svc-001"} 2`) {
		t.Fatalf("redelivery counter:\n%s", e)
	}
}
