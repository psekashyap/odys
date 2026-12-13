package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
	"github.com/psekashyap/odys/arena/internal/telemetry"
)

func TestDownstreamLogSharesRequestAndTraceCorrelation(
	t *testing.T,
) {
	cfg := serverTestConfig()
	cfg.Service.DeploySHA = "sha-downstream-log"

	const hostileTarget = "svc-hidden-987"
	cfg.Endpoints[0].Calls[0].Target = hostileTarget

	var buffer bytes.Buffer

	logger, err := telemetry.NewLogger(
		&buffer,
		cfg.Service.Name,
		cfg.Service.Role,
		cfg.Service.Version,
		cfg.Service.DeploySHA,
	)
	if err != nil {
		t.Fatal(err)
	}

	srv, err := New(
		cfg,
		config.NewSampler(440),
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
							Required: planned[0].Config.Required,
							Outcome:  downstream.OutcomeOK,
							Attempts: 1,
							Duration: 12 * time.Millisecond,
						},
					},
				}
			}),
			Logger: logger,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(
		http.MethodGet,
		"/work",
		nil,
	).WithContext(
		serverLogTraceContext(t),
	)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf(
			"request status=%d, want 200",
			rec.Code,
		)
	}

	requestID := rec.Header().Get("X-Request-ID")
	if requestID == "" {
		t.Fatal("request ID missing")
	}

	downstreamLog := findServerLogByEvent(
		t,
		&buffer,
		"downstream_call",
	)

	requestLog := findServerLogByEvent(
		t,
		&buffer,
		"request_complete",
	)

	if downstreamLog["request_id"] != requestID {
		t.Fatalf(
			"downstream request_id=%v, want %q",
			downstreamLog["request_id"],
			requestID,
		)
	}

	if requestLog["request_id"] != requestID {
		t.Fatalf(
			"request_complete request_id=%v, want %q",
			requestLog["request_id"],
			requestID,
		)
	}

	for _, entry := range []map[string]any{
		downstreamLog,
		requestLog,
	} {
		if entry["trace_id"] != "11112222333344445555666677778888" {
			t.Fatalf(
				"trace_id=%v, want active request trace",
				entry["trace_id"],
			)
		}

		if entry["span_id"] != "1111222233334444" {
			t.Fatalf(
				"span_id=%v, want active request span",
				entry["span_id"],
			)
		}
	}

	if downstreamLog["call_slot"] != "c0" {
		t.Fatalf(
			"call_slot=%v, want c0",
			downstreamLog["call_slot"],
		)
	}

	if downstreamLog["outcome"] != "ok" {
		t.Fatalf(
			"outcome=%v, want ok",
			downstreamLog["outcome"],
		)
	}

	if downstreamLog["required"] != true {
		t.Fatalf(
			"required=%v, want true",
			downstreamLog["required"],
		)
	}

	if strings.Contains(buffer.String(), hostileTarget) {
		t.Fatalf(
			"downstream logs leaked target %q",
			hostileTarget,
		)
	}
}

func TestDownstreamRetriesEmitOneLogicalNormalizedLog(
	t *testing.T,
) {
	cfg := serverTestConfig()
	cfg.Service.DeploySHA = "sha-downstream-retry"

	const (
		hostileTarget = "svc-private-654"
		hostileReason = "dial tcp svc-private-654:8443 connection refused"
	)

	cfg.Endpoints[0].Calls[0].Target = hostileTarget
	cfg.Endpoints[0].Calls[0].Required = false

	var buffer bytes.Buffer

	logger, err := telemetry.NewLogger(
		&buffer,
		cfg.Service.Name,
		cfg.Service.Role,
		cfg.Service.Version,
		cfg.Service.DeploySHA,
	)
	if err != nil {
		t.Fatal(err)
	}

	srv, err := New(
		cfg,
		config.NewSampler(441),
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
							Reason:   hostileReason,
							Attempts: 3,
							Duration: 40 * time.Millisecond,
						},
					},
				}
			}),
			Logger: logger,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(
		http.MethodGet,
		"/work",
		nil,
	)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf(
			"optional timeout status=%d, want 200",
			rec.Code,
		)
	}

	if rec.Header().Get("X-Arena-Degraded") != "true" {
		t.Fatal("optional timeout did not mark response degraded")
	}

	logs := decodeServerLogs(t, &buffer)

	downstreamCount := 0
	var downstreamLog map[string]any

	for _, entry := range logs {
		if entry["event"] == "downstream_call" {
			downstreamCount++
			downstreamLog = entry
		}
	}

	if downstreamCount != 1 {
		t.Fatalf(
			"downstream_call logs=%d, want exactly 1 despite Attempts=3:\n%s",
			downstreamCount,
			buffer.String(),
		)
	}

	if downstreamLog["call_slot"] != "c0" {
		t.Fatalf(
			"call_slot=%v, want c0",
			downstreamLog["call_slot"],
		)
	}

	if downstreamLog["outcome"] != "timeout" {
		t.Fatalf(
			"outcome=%v, want timeout",
			downstreamLog["outcome"],
		)
	}

	body := buffer.String()

	for _, forbidden := range []string{
		hostileTarget,
		hostileReason,
		"dial tcp",
		"connection refused",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf(
				"downstream logs leaked forbidden value %q:\n%s",
				forbidden,
				body,
			)
		}
	}

	for _, entry := range logs {
		for _, forbiddenKey := range []string{
			"target",
			"dependency",
			"callee",
			"url",
			"error",
			"error_message",
			"root_cause",
			"fault",
		} {
			if _, exists := entry[forbiddenKey]; exists {
				t.Fatalf(
					"downstream log emitted forbidden key %q:\n%s",
					forbiddenKey,
					body,
				)
			}
		}
	}
}
