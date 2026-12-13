package telemetry

import (
	"io"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

func scrapeMetrics(t *testing.T, metrics *Metrics) string {
	t.Helper()

	req := httptest.NewRequest("GET", "/metrics", nil)
	rec := httptest.NewRecorder()

	metrics.Handler().ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf(
			"metrics status=%d body=%q",
			rec.Code,
			rec.Body.String(),
		)
	}

	body, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		t.Fatal(err)
	}

	return string(body)
}

func TestCanonicalMetricNamesExist(t *testing.T) {
	metrics, err := NewMetrics("svc-014")
	if err != nil {
		t.Fatal(err)
	}

	metrics.ObserveHTTP(
		"/orders",
		"200",
		10*time.Millisecond,
	)
	metrics.ObserveDownstream(
		"c0",
		"ok",
		5*time.Millisecond,
	)
	metrics.SetQueueDepth("q0", 4)
	metrics.ObserveQueueConsume(
		"q0",
		20*time.Millisecond,
	)
	metrics.ObserveDatastore(
		"d0",
		"postgres",
		"query",
		"ok",
		8*time.Millisecond,
	)
	metrics.SetInflight(2)
	metrics.IncShed("/orders")

	body := scrapeMetrics(t, metrics)

	required := []string{
		"http_requests_total",
		"http_request_duration_seconds",
		"downstream_calls_total",
		"downstream_duration_seconds",
		"queue_depth",
		"queue_consume_duration_seconds",
		"datastore_ops_total",
		"datastore_duration_seconds",
		"inflight_requests",
		"shed_requests_total",
	}

	for _, metric := range required {
		if !strings.Contains(body, metric) {
			t.Fatalf("canonical metric %q not found", metric)
		}
	}
}

func TestMetricsUseOnlyFrozenCanonicalLabelSets(t *testing.T) {
	metrics, err := NewMetrics("svc-014")
	if err != nil {
		t.Fatal(err)
	}

	metrics.ObserveHTTP("/orders", "200", time.Millisecond)
	metrics.ObserveDownstream("c0", "ok", time.Millisecond)
	metrics.SetQueueDepth("q0", 1)
	metrics.ObserveQueueConsume("q0", time.Millisecond)
	metrics.ObserveDatastore(
		"d0",
		"redis",
		"get",
		"ok",
		time.Millisecond,
	)
	metrics.SetInflight(1)
	metrics.IncShed("/orders")

	body := scrapeMetrics(t, metrics)

	forbiddenLabelNames := []string{
		`target=`,
		`dependency=`,
		`queue=`,
		`datastore=`,
		`trace_id=`,
		`span_id=`,
		`request_id=`,
		`event_id=`,
		`error=`,
		`url=`,
	}

	for _, forbidden := range forbiddenLabelNames {
		if strings.Contains(body, forbidden) {
			t.Fatalf(
				"forbidden metric label %q found in exposition",
				forbidden,
			)
		}
	}
}

func TestMetricsDoNotLeakDependencyResourceIdentity(t *testing.T) {
	metrics, err := NewMetrics("svc-014")
	if err != nil {
		t.Fatal(err)
	}

	// Hostile identities intentionally resemble real runtime configuration.
	const (
		targetIdentity    = "svc-021"
		queueIdentity     = "orders_events"
		datastoreIdentity = "pg_main"
		hostIdentity      = "postgres.internal:5432"
	)

	// The telemetry API accepts only service-local slots, never those
	// evaluator-hidden identities.
	metrics.ObserveDownstream(
		"c0",
		"error",
		10*time.Millisecond,
	)
	metrics.SetQueueDepth(
		"q0",
		17,
	)
	metrics.ObserveQueueConsume(
		"q0",
		30*time.Millisecond,
	)
	metrics.ObserveDatastore(
		"d0",
		"postgres",
		"query",
		"error",
		12*time.Millisecond,
	)

	body := scrapeMetrics(t, metrics)

	for _, secret := range []string{
		targetIdentity,
		queueIdentity,
		datastoreIdentity,
		hostIdentity,
	} {
		if strings.Contains(body, secret) {
			t.Fatalf(
				"metrics leaked dependency/resource identity %q",
				secret,
			)
		}
	}

	for _, slot := range []string{"c0", "q0", "d0"} {
		if !strings.Contains(body, slot) {
			t.Fatalf(
				"expected local slot %q missing from metrics",
				slot,
			)
		}
	}
}

func TestMetricSlotsMatchOnlyLocalSlotSyntax(t *testing.T) {
	metrics, err := NewMetrics("svc-014")
	if err != nil {
		t.Fatal(err)
	}

	metrics.ObserveDownstream("c12", "ok", time.Millisecond)
	metrics.SetQueueDepth("q7", 1)
	metrics.ObserveDatastore(
		"d3",
		"redis",
		"get",
		"ok",
		time.Millisecond,
	)

	body := scrapeMetrics(t, metrics)

	patterns := map[string]*regexp.Regexp{
		"call_slot":      regexp.MustCompile(`call_slot="(c[0-9]+)"`),
		"queue_slot":     regexp.MustCompile(`queue_slot="(q[0-9]+)"`),
		"datastore_slot": regexp.MustCompile(`datastore_slot="(d[0-9]+)"`),
	}

	for label, pattern := range patterns {
		match := pattern.FindStringSubmatch(body)

		if len(match) != 2 {
			t.Fatalf(
				"metric exposition missing valid %s slot",
				label,
			)
		}
	}
}

func TestNewMetricsRejectsEmptyService(t *testing.T) {
	if _, err := NewMetrics(""); err == nil {
		t.Fatal("empty service name accepted")
	}
}
