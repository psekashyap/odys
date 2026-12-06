package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/deployvariant"
	"github.com/psekashyap/odys/arena/internal/downstream"
)

// DEF-010: the bad-v1 build is readiness-passing but erroring. Probes,
// readiness and metrics always answer, so the controller completes the
// rollout; ordinary business requests fail at the variant's fixed rate with
// the ordinary generic failure.
func TestDEF010BadVariantIsReadinessPassingButErroring(t *testing.T) {
	cfg := serverTestConfig()
	cfg.Endpoints[0].Calls = nil
	srv, err := New(cfg, config.NewSampler(1), Dependencies{
		Intervention: deployvariant.NewHook(deployvariant.BadV1, nil),
		Work:         noWork,
		Downstream: downstreamFunc(func(context.Context, []downstream.PlannedCall) downstream.BatchResult {
			return downstream.BatchResult{}
		}),
		MetricsHandler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("m")) }),
	})
	if err != nil {
		t.Fatal(err)
	}

	failed := 0
	const n = 2000
	for i := 0; i < n; i++ {
		req := httptest.NewRequest(http.MethodGet, "/work", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		switch rec.Code {
		case http.StatusOK:
		case http.StatusInternalServerError:
			if strings.TrimSpace(rec.Body.String()) != "internal work error" {
				t.Fatalf("variant failure is not the generic failure: %q", rec.Body.String())
			}
			failed++
		default:
			t.Fatalf("unexpected status %d", rec.Code)
		}
	}
	if failed < 400 || failed > 600 {
		t.Fatalf("bad-v1 failed %d of %d business requests, want ~25%%", failed, n)
	}
	for i := 0; i < 50; i++ {
		for _, p := range []string{"/health", "/ready", "/metrics"} {
			if code, _ := timedGet(srv, p); code != http.StatusOK {
				t.Fatalf("%s answered %d under the bad variant: the rollout would stall", p, code)
			}
		}
	}
}
