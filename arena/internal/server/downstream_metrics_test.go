package server

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
	"github.com/psekashyap/odys/arena/internal/telemetry"
)

func TestDownstreamSuccessMovesCanonicalSlotMetrics(t *testing.T) {
	cfg := serverTestConfig()

	const hostileTarget = "svc-987"
	cfg.Endpoints[0].Calls[0].Target = hostileTarget

	metrics, err := telemetry.NewMetrics(cfg.Service.Name)
	if err != nil {
		t.Fatal(err)
	}

	srv, err := New(
		cfg,
		config.NewSampler(410),
		Dependencies{
			Work: noWork,
			Downstream: downstreamFunc(func(
				_ context.Context,
				planned []downstream.PlannedCall,
			) downstream.BatchResult {
				if len(planned) != 1 {
					t.Fatalf("planned calls=%d, want 1", len(planned))
				}

				return downstream.BatchResult{
					Results: []downstream.Result{
						{
							Slot:     planned[0].Slot,
							Required: planned[0].Config.Required,
							Outcome:  downstream.OutcomeOK,
							Attempts: 1,
							Duration: 17 * time.Millisecond,
						},
					},
				}
			}),
			Metrics:        metrics,
			MetricsHandler: metrics.Handler(),
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	rec := performRequest(t, srv)

	if rec.Code != http.StatusOK {
		t.Fatalf("request status=%d, want 200", rec.Code)
	}

	body := scrapeServerMetrics(t, srv)

	if !regexp.MustCompile(
		`downstream_calls_total\{[^}]*call_slot="c0"[^}]*outcome="ok"[^}]*service="svc-014"[^}]*\} 1`,
	).MatchString(body) {
		t.Fatalf(
			"successful downstream counter missing:\n%s",
			body,
		)
	}

	if !regexp.MustCompile(
		`downstream_duration_seconds_count\{[^}]*call_slot="c0"[^}]*service="svc-014"[^}]*\} 1`,
	).MatchString(body) {
		t.Fatalf(
			"downstream duration histogram count missing:\n%s",
			body,
		)
	}

	if strings.Contains(body, hostileTarget) {
		t.Fatalf(
			"metrics leaked configured downstream target %q",
			hostileTarget,
		)
	}
}

func TestDownstreamTimeoutMovesOneLogicalCallMetric(t *testing.T) {
	cfg := serverTestConfig()

	const hostileTarget = "svc-654"
	cfg.Endpoints[0].Calls[0].Target = hostileTarget
	cfg.Endpoints[0].Calls[0].Required = false

	metrics, err := telemetry.NewMetrics(cfg.Service.Name)
	if err != nil {
		t.Fatal(err)
	}

	srv, err := New(
		cfg,
		config.NewSampler(411),
		Dependencies{
			Work: noWork,
			Downstream: downstreamFunc(func(
				_ context.Context,
				planned []downstream.PlannedCall,
			) downstream.BatchResult {
				return downstream.BatchResult{
					Results: []downstream.Result{
						{
							Slot:     planned[0].Slot,
							Required: false,
							Outcome:  downstream.OutcomeTimeout,
							Attempts: 3,
							Duration: 31 * time.Millisecond,
						},
					},
				}
			}),
			Metrics:        metrics,
			MetricsHandler: metrics.Handler(),
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	rec := performRequest(t, srv)

	if rec.Code != http.StatusOK {
		t.Fatalf(
			"optional timeout request status=%d, want 200",
			rec.Code,
		)
	}

	if rec.Header().Get("X-Arena-Degraded") != "true" {
		t.Fatal("optional timeout did not produce degraded response")
	}

	body := scrapeServerMetrics(t, srv)

	if !regexp.MustCompile(
		`downstream_calls_total\{[^}]*call_slot="c0"[^}]*outcome="timeout"[^}]*service="svc-014"[^}]*\} 1`,
	).MatchString(body) {
		t.Fatalf(
			"timeout downstream counter missing:\n%s",
			body,
		)
	}

	// Attempts=3 represents internal retries, but the frozen metric describes
	// one logical downstream call result, not three attempt-level calls.
	if strings.Contains(
		body,
		`downstream_calls_total{call_slot="c0",outcome="timeout",service="svc-014"} 3`,
	) {
		t.Fatal("retry attempts incorrectly inflated logical call counter")
	}

	if !regexp.MustCompile(
		`downstream_duration_seconds_count\{[^}]*call_slot="c0"[^}]*service="svc-014"[^}]*\} 1`,
	).MatchString(body) {
		t.Fatalf(
			"timeout duration histogram count missing:\n%s",
			body,
		)
	}

	if strings.Contains(body, hostileTarget) {
		t.Fatalf(
			"metrics leaked configured downstream target %q",
			hostileTarget,
		)
	}
}
