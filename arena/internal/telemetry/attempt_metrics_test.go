package telemetry

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// DBLV-004: first attempts, retries and suppressed retries are separate
// series, so ingress, requests, attempts and retries can be told apart.
func TestDBLV004AttemptAndRetryMetrics(t *testing.T) {
	m, err := NewMetrics("svc-003")
	if err != nil {
		t.Fatal(err)
	}
	m.Attempt("c1", false)
	m.Attempt("c1", true)
	m.Attempt("c1", true)
	m.RetrySuppressed("c1")
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{
		`downstream_attempts_total{attempt="first",call_slot="c1",service="svc-003"} 1`,
		`downstream_attempts_total{attempt="retry",call_slot="c1",service="svc-003"} 2`,
		`downstream_retry_suppressed_total{call_slot="c1",service="svc-003"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
}
