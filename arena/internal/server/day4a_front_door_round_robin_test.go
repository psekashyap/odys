package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
)

func TestA05FrontDoorRoutesOneBackendPerRequestRoundRobin(
	t *testing.T,
) {
	cfg := serverTestConfig()
	cfg.Service.Role = "front_door"
	cfg.Endpoints[0].Calls = []config.CallConfig{}
	cfg.Endpoints[0].Routing = config.RoutingConfig{
		Policy: "round_robin",
		Targets: []string{
			"svc-a",
			"svc-b",
			"svc-c",
		},
	}

	var mu sync.Mutex
	var seen []string

	ds := downstreamFunc(func(
		_ context.Context,
		planned []downstream.PlannedCall,
	) downstream.BatchResult {
		if len(planned) != 1 {
			t.Fatalf(
				"planned calls=%d want exactly 1",
				len(planned),
			)
		}

		mu.Lock()
		seen = append(
			seen,
			planned[0].Config.Target,
		)
		mu.Unlock()

		return downstream.BatchResult{
			Results: []downstream.Result{
				{
					Slot:     planned[0].Slot,
					Required: true,
					Outcome:  downstream.OutcomeOK,
					Reason:   downstream.ReasonOK,
				},
			},
		}
	})

	sampler := config.NewSampler(41001)

	srv, err := New(
		cfg,
		sampler,
		Dependencies{
			Downstream: ds,
			Work:       noWork,
		},
	)
	if err != nil {
		t.Fatalf("create front door server: %v", err)
	}

	// Probe traffic must not consume a routing turn.
	for _, path := range []string{
		"/health",
		"/ready",
	} {
		req := httptest.NewRequest(
			http.MethodGet,
			path,
			nil,
		)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf(
				"%s status=%d want 200",
				path,
				rec.Code,
			)
		}
	}

	for i := 0; i < 4; i++ {
		rec := performRequest(t, srv)
		if rec.Code != http.StatusOK {
			t.Fatalf(
				"request %d status=%d want 200",
				i+1,
				rec.Code,
			)
		}
	}

	mu.Lock()
	got := append([]string(nil), seen...)
	mu.Unlock()

	want := []string{
		"svc-a",
		"svc-b",
		"svc-c",
		"svc-a",
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf(
			"routing sequence=%v want %v",
			got,
			want,
		)
	}
}

func TestA05FrontDoorRequiresDownstreamExecutor(t *testing.T) {
	cfg := serverTestConfig()
	cfg.Service.Role = "front_door"
	cfg.Endpoints[0].Calls = nil
	cfg.Endpoints[0].Routing = config.RoutingConfig{
		Policy:  "round_robin",
		Targets: []string{"svc-a", "svc-b"},
	}

	_, err := New(
		cfg,
		config.NewSampler(41001),
		Dependencies{
			Work: noWork,
		},
	)
	if err == nil {
		t.Fatal("front_door without downstream executor unexpectedly started")
	}
}

func TestA05FrontDoorRoundRobinConcurrentBalance(t *testing.T) {
	cfg := serverTestConfig()
	cfg.Service.Role = "front_door"
	cfg.Server.MaxConcurrent = 1000
	cfg.Endpoints[0].Calls = nil
	cfg.Endpoints[0].Routing = config.RoutingConfig{
		Policy:  "round_robin",
		Targets: []string{"svc-a", "svc-b", "svc-c"},
	}

	var mu sync.Mutex
	counts := map[string]int{}
	var badPlanned atomic.Int32

	ds := downstreamFunc(func(
		_ context.Context,
		planned []downstream.PlannedCall,
	) downstream.BatchResult {
		if len(planned) != 1 {
			badPlanned.Add(1)
			return downstream.BatchResult{}
		}

		target := planned[0].Config.Target

		mu.Lock()
		counts[target]++
		mu.Unlock()

		return downstream.BatchResult{
			Results: []downstream.Result{
				{
					Slot:     planned[0].Slot,
					Required: true,
					Outcome:  downstream.OutcomeOK,
					Reason:   downstream.ReasonOK,
				},
			},
		}
	})

	srv, err := New(
		cfg,
		config.NewSampler(41001),
		Dependencies{
			Downstream: ds,
			Work:       noWork,
		},
	)
	if err != nil {
		t.Fatalf("create front door server: %v", err)
	}

	const requests = 300

	statuses := make(chan int, requests)
	var wg sync.WaitGroup
	wg.Add(requests)

	for i := 0; i < requests; i++ {
		go func() {
			defer wg.Done()

			req := httptest.NewRequest(http.MethodGet, "/work", nil)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			statuses <- rec.Code
		}()
	}

	wg.Wait()
	close(statuses)

	for status := range statuses {
		if status != http.StatusOK {
			t.Fatalf("concurrent request status=%d want 200", status)
		}
	}

	if got := badPlanned.Load(); got != 0 {
		t.Fatalf("requests with planned-call count != 1: %d", got)
	}

	mu.Lock()
	gotA := counts["svc-a"]
	gotB := counts["svc-b"]
	gotC := counts["svc-c"]
	total := gotA + gotB + gotC
	mu.Unlock()

	if total != requests {
		t.Fatalf("routed requests=%d want %d", total, requests)
	}

	if gotA != 100 || gotB != 100 || gotC != 100 {
		t.Fatalf(
			"concurrent distribution A=%d B=%d C=%d want 100/100/100",
			gotA,
			gotB,
			gotC,
		)
	}
}
