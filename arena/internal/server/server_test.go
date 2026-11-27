package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
	"github.com/psekashyap/odys/arena/internal/work"
)

type downstreamFunc func(
	context.Context,
	[]downstream.PlannedCall,
) downstream.BatchResult

func (f downstreamFunc) Execute(
	ctx context.Context,
	calls []downstream.PlannedCall,
) downstream.BatchResult {
	return f(ctx, calls)
}

func serverTestConfig() config.Config {
	return config.Config{
		Service: config.ServiceConfig{
			Name: "svc-014",
			Role: "mid",
		},
		Server: config.ServerConfig{
			Port:          8080,
			MaxConcurrent: 10,
		},
		Endpoints: []config.EndpointConfig{
			{
				Path:   "/work",
				Weight: 1,
				Work: config.WorkConfig{
					CPUMs: config.Dist{
						Kind:  "fixed",
						Value: 0,
					},
					AllocKB: config.Dist{
						Kind:  "fixed",
						Value: 0,
					},
				},
				Calls: []config.CallConfig{
					{
						Target:    "svc-021",
						Path:      "/dependency",
						Kind:      "sync",
						TimeoutMs: 100,
						Required:  true,
					},
				},
			},
		},
		Datastores: map[string]config.DatastoreConfig{},
		Telemetry: config.TelemetryConfig{
			MetricDialect: "canonical",
			LogFormat:     "json",
			SampleRatio:   1,
		},
		Behaviour: config.BehaviourConfig{
			ShedLoadAbove:   0.8,
			GracefulDegrade: true,
		},
	}
}

func noWork(
	_ *config.Sampler,
	_ config.WorkConfig,
) (work.Result, error) {
	return work.Result{}, nil
}

func performRequest(t *testing.T, srv *Server) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, "/work", nil)
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestHTTPSyncSuccess(t *testing.T) {
	cfg := serverTestConfig()

	var calls atomic.Int32

	ds := downstreamFunc(func(
		_ context.Context,
		planned []downstream.PlannedCall,
	) downstream.BatchResult {
		calls.Add(1)

		if len(planned) != 1 {
			t.Fatalf("planned calls=%d, want 1", len(planned))
		}
		if planned[0].Slot != "c0" {
			t.Fatalf("slot=%q, want c0", planned[0].Slot)
		}

		return downstream.BatchResult{
			Results: []downstream.Result{
				{
					Slot:     planned[0].Slot,
					Required: planned[0].Config.Required,
					Outcome:  downstream.OutcomeOK,
				},
			},
		}
	})

	srv, err := New(
		cfg,
		config.NewSampler(1),
		Dependencies{
			Downstream: ds,
			Work:       noWork,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	rec := performRequest(t, srv)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Arena-Degraded"); got != "" {
		t.Fatalf("unexpected degraded header %q", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("downstream executions=%d, want 1", calls.Load())
	}
	if srv.Inflight() != 0 {
		t.Fatalf("inflight after request=%d, want 0", srv.Inflight())
	}
}

func TestHTTPOptionalFailureReturnsSuccessfulDegradedResponse(t *testing.T) {
	cfg := serverTestConfig()
	cfg.Endpoints[0].Calls[0].Required = false

	ds := downstreamFunc(func(
		_ context.Context,
		planned []downstream.PlannedCall,
	) downstream.BatchResult {
		return downstream.BatchResult{
			Results: []downstream.Result{
				{
					Slot:     planned[0].Slot,
					Required: false,
					Outcome:  downstream.OutcomeError,
					Reason:   downstream.ReasonHTTP5xx,
				},
			},
		}
	})

	srv, err := New(
		cfg,
		config.NewSampler(2),
		Dependencies{
			Downstream: ds,
			Work:       noWork,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	rec := performRequest(t, srv)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Arena-Degraded"); got != "true" {
		t.Fatalf("degraded header=%q, want true", got)
	}
	if rec.Body.String() != "degraded\n" {
		t.Fatalf("body=%q, want degraded", rec.Body.String())
	}
}

func TestHTTPRequiredFailureReturnsBadGateway(t *testing.T) {
	cfg := serverTestConfig()

	ds := downstreamFunc(func(
		_ context.Context,
		planned []downstream.PlannedCall,
	) downstream.BatchResult {
		return downstream.BatchResult{
			Results: []downstream.Result{
				{
					Slot:     planned[0].Slot,
					Required: true,
					Outcome:  downstream.OutcomeTimeout,
					Reason:   downstream.ReasonTimeout,
				},
			},
		}
	})

	srv, err := New(
		cfg,
		config.NewSampler(3),
		Dependencies{
			Downstream: ds,
			Work:       noWork,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	rec := performRequest(t, srv)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf(
			"status=%d, want 502; body=%q",
			rec.Code,
			rec.Body.String(),
		)
	}
}

func TestServerRejectsMissingRequiredRuntimeDependency(t *testing.T) {
	cfg := serverTestConfig()

	_, err := New(
		cfg,
		config.NewSampler(4),
		Dependencies{
			Work: noWork,
		},
	)
	if err == nil {
		t.Fatal("server accepted config requiring downstream without executor")
	}
}

func TestHealthAndReadyDoNotExecuteBusinessWork(t *testing.T) {
	cfg := serverTestConfig()

	var workCalls atomic.Int32

	srv, err := New(
		cfg,
		config.NewSampler(5),
		Dependencies{
			Downstream: downstreamFunc(func(
				context.Context,
				[]downstream.PlannedCall,
			) downstream.BatchResult {
				t.Fatal("probe executed downstream work")
				return downstream.BatchResult{}
			}),
			Work: func(
				*config.Sampler,
				config.WorkConfig,
			) (work.Result, error) {
				workCalls.Add(1)
				return work.Result{}, nil
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"/health", "/ready"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()

		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d, want 200", path, rec.Code)
		}
	}

	if workCalls.Load() != 0 {
		t.Fatalf("probe routes executed business work %d times", workCalls.Load())
	}
}

func TestHTTPSustainedTrafficReturnsInflightToZero(t *testing.T) {
	cfg := serverTestConfig()
	cfg.Server.MaxConcurrent = 1000
	cfg.Behaviour.ShedLoadAbove = 1

	ds := downstreamFunc(func(
		_ context.Context,
		planned []downstream.PlannedCall,
	) downstream.BatchResult {
		results := make([]downstream.Result, len(planned))

		for i := range planned {
			results[i] = downstream.Result{
				Slot:     planned[i].Slot,
				Required: planned[i].Config.Required,
				Outcome:  downstream.OutcomeOK,
			}
		}

		return downstream.BatchResult{Results: results}
	})

	srv, err := New(
		cfg,
		config.NewSampler(6),
		Dependencies{
			Downstream: ds,
			Work:       noWork,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	const (
		workers    = 16
		perWorker  = 50
		totalCalls = workers * perWorker
	)

	var wg sync.WaitGroup
	var failures atomic.Int32

	for workerID := 0; workerID < workers; workerID++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for i := 0; i < perWorker; i++ {
				req := httptest.NewRequest(http.MethodGet, "/work", nil)
				rec := httptest.NewRecorder()

				srv.Handler().ServeHTTP(rec, req)

				if rec.Code != http.StatusOK {
					failures.Add(1)
				}
			}
		}()
	}

	wg.Wait()

	if failures.Load() != 0 {
		t.Fatalf(
			"%d of %d sustained-traffic requests failed",
			failures.Load(),
			totalCalls,
		)
	}
	if srv.Inflight() != 0 {
		t.Fatalf("inflight after sustained traffic=%d, want 0", srv.Inflight())
	}
}

func TestHTTPGracefulThresholdSkipsOptionalDownstream(t *testing.T) {
	cfg := serverTestConfig()
	cfg.Server.MaxConcurrent = 10
	cfg.Behaviour.ShedLoadAbove = 0.2
	cfg.Behaviour.GracefulDegrade = true

	cfg.Endpoints[0].Calls = []config.CallConfig{
		{
			Target:    "svc-021",
			Path:      "/required",
			Kind:      "sync",
			TimeoutMs: 100,
			Required:  true,
		},
		{
			Target:    "svc-022",
			Path:      "/optional",
			Kind:      "sync",
			TimeoutMs: 100,
			Required:  false,
		},
	}

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})

	var executions atomic.Int32
	var mu sync.Mutex
	var seen [][]string

	ds := downstreamFunc(func(
		ctx context.Context,
		planned []downstream.PlannedCall,
	) downstream.BatchResult {
		n := executions.Add(1)

		slots := make([]string, len(planned))
		results := make([]downstream.Result, len(planned))

		for i := range planned {
			slots[i] = planned[i].Slot
			results[i] = downstream.Result{
				Slot:     planned[i].Slot,
				Required: planned[i].Config.Required,
				Outcome:  downstream.OutcomeOK,
			}
		}

		mu.Lock()
		seen = append(seen, slots)
		mu.Unlock()

		if n == 1 {
			close(firstEntered)

			select {
			case <-releaseFirst:
			case <-ctx.Done():
			}
		}

		return downstream.BatchResult{Results: results}
	})

	srv, err := New(
		cfg,
		config.NewSampler(20),
		Dependencies{
			Downstream: ds,
			Work:       noWork,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	firstDone := make(chan *httptest.ResponseRecorder, 1)

	go func() {
		firstDone <- performRequest(t, srv)
	}()

	<-firstEntered

	second := performRequest(t, srv)

	if second.Code != http.StatusOK {
		t.Fatalf(
			"second status=%d, want 200 degraded; body=%q",
			second.Code,
			second.Body.String(),
		)
	}
	if got := second.Header().Get("X-Arena-Degraded"); got != "true" {
		t.Fatalf("second degraded header=%q, want true", got)
	}

	mu.Lock()
	if len(seen) < 2 {
		mu.Unlock()
		t.Fatalf("downstream executions recorded=%d, want at least 2", len(seen))
	}
	secondSlots := append([]string(nil), seen[1]...)
	mu.Unlock()

	if len(secondSlots) != 1 || secondSlots[0] != "c0" {
		t.Fatalf(
			"degraded request executed slots=%v, want required slot [c0] only",
			secondSlots,
		)
	}

	close(releaseFirst)

	first := <-firstDone
	if first.Code != http.StatusOK {
		t.Fatalf("first status=%d, want 200", first.Code)
	}

	if srv.Inflight() != 0 {
		t.Fatalf("inflight after requests=%d, want 0", srv.Inflight())
	}
}

func TestHTTPThresholdWithoutGracefulDegradeReturns503(t *testing.T) {
	cfg := serverTestConfig()
	cfg.Server.MaxConcurrent = 10
	cfg.Behaviour.ShedLoadAbove = 0.2
	cfg.Behaviour.GracefulDegrade = false

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})

	var executions atomic.Int32

	ds := downstreamFunc(func(
		ctx context.Context,
		planned []downstream.PlannedCall,
	) downstream.BatchResult {
		n := executions.Add(1)

		if n == 1 {
			close(firstEntered)

			select {
			case <-releaseFirst:
			case <-ctx.Done():
			}
		}

		results := make([]downstream.Result, len(planned))
		for i := range planned {
			results[i] = downstream.Result{
				Slot:     planned[i].Slot,
				Required: planned[i].Config.Required,
				Outcome:  downstream.OutcomeOK,
			}
		}

		return downstream.BatchResult{Results: results}
	})

	srv, err := New(
		cfg,
		config.NewSampler(21),
		Dependencies{
			Downstream: ds,
			Work:       noWork,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		firstDone <- performRequest(t, srv)
	}()

	<-firstEntered

	second := performRequest(t, srv)

	if second.Code != http.StatusServiceUnavailable {
		t.Fatalf(
			"threshold request status=%d, want 503; body=%q",
			second.Code,
			second.Body.String(),
		)
	}

	if executions.Load() != 1 {
		t.Fatalf(
			"shed request reached downstream; executions=%d, want 1",
			executions.Load(),
		)
	}

	close(releaseFirst)
	<-firstDone

	if srv.Inflight() != 0 {
		t.Fatalf("inflight after requests=%d, want 0", srv.Inflight())
	}
}

func TestHTTPMaxConcurrentAlwaysReturns503(t *testing.T) {
	cfg := serverTestConfig()
	cfg.Server.MaxConcurrent = 2
	cfg.Behaviour.ShedLoadAbove = 1
	cfg.Behaviour.GracefulDegrade = true

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})

	var executions atomic.Int32

	ds := downstreamFunc(func(
		ctx context.Context,
		planned []downstream.PlannedCall,
	) downstream.BatchResult {
		n := executions.Add(1)

		if n == 1 {
			close(firstEntered)

			select {
			case <-releaseFirst:
			case <-ctx.Done():
			}
		}

		results := make([]downstream.Result, len(planned))
		for i := range planned {
			results[i] = downstream.Result{
				Slot:     planned[i].Slot,
				Required: planned[i].Config.Required,
				Outcome:  downstream.OutcomeOK,
			}
		}

		return downstream.BatchResult{Results: results}
	})

	srv, err := New(
		cfg,
		config.NewSampler(22),
		Dependencies{
			Downstream: ds,
			Work:       noWork,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		firstDone <- performRequest(t, srv)
	}()

	<-firstEntered

	second := performRequest(t, srv)

	if second.Code != http.StatusServiceUnavailable {
		t.Fatalf(
			"max-concurrent request status=%d, want 503; body=%q",
			second.Code,
			second.Body.String(),
		)
	}

	if executions.Load() != 1 {
		t.Fatalf(
			"max-concurrent shed request reached downstream; executions=%d",
			executions.Load(),
		)
	}

	close(releaseFirst)
	<-firstDone

	if srv.Inflight() != 0 {
		t.Fatalf("inflight after requests=%d, want 0", srv.Inflight())
	}
}

type datastoreFunc func(
	context.Context,
	int,
	[]config.DatastoreOp,
) error

func (f datastoreFunc) Execute(
	ctx context.Context,
	endpoint int,
	ops []config.DatastoreOp,
) error {
	return f(ctx, endpoint, ops)
}

func TestHTTPRequestExecutionOrderWorkDatastoreDownstream(t *testing.T) {
	cfg := serverTestConfig()

	cfg.Datastores = map[string]config.DatastoreConfig{
		"pg_main": {
			Kind:   "postgres",
			DSNEnv: "TEST_PG_DSN",
			Pool:   1,
		},
	}

	cfg.Endpoints[0].Datastore = []config.DatastoreOp{
		{
			Ref: "pg_main",
			Op:  "query",
			Rows: config.Dist{
				Kind:  "fixed",
				Value: 1,
			},
			CostMs: config.Dist{
				Kind:  "fixed",
				Value: 0,
			},
			HitRatio: 1,
		},
	}

	var mu sync.Mutex
	var order []string

	record := func(step string) {
		mu.Lock()
		order = append(order, step)
		mu.Unlock()
	}

	srv, err := New(
		cfg,
		config.NewSampler(30),
		Dependencies{
			Work: func(
				*config.Sampler,
				config.WorkConfig,
			) (work.Result, error) {
				record("work")
				return work.Result{}, nil
			},
			Datastore: datastoreFunc(func(
				context.Context,
				int,
				[]config.DatastoreOp,
			) error {
				record("datastore")
				return nil
			}),
			Downstream: downstreamFunc(func(
				_ context.Context,
				planned []downstream.PlannedCall,
			) downstream.BatchResult {
				record("downstream")

				results := make([]downstream.Result, len(planned))
				for i := range planned {
					results[i] = downstream.Result{
						Slot:     planned[i].Slot,
						Required: planned[i].Config.Required,
						Outcome:  downstream.OutcomeOK,
					}
				}

				return downstream.BatchResult{Results: results}
			}),
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	rec := performRequest(t, srv)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200; body=%q", rec.Code, rec.Body.String())
	}

	mu.Lock()
	got := append([]string(nil), order...)
	mu.Unlock()

	want := []string{"work", "datastore", "downstream"}

	if len(got) != len(want) {
		t.Fatalf("execution order=%v, want %v", got, want)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("execution order=%v, want %v", got, want)
		}
	}
}

func TestHTTPDatastoreFailureStopsBeforeDownstream(t *testing.T) {
	cfg := serverTestConfig()

	cfg.Datastores = map[string]config.DatastoreConfig{
		"pg_main": {
			Kind:   "postgres",
			DSNEnv: "TEST_PG_DSN",
			Pool:   1,
		},
	}

	cfg.Endpoints[0].Datastore = []config.DatastoreOp{
		{
			Ref: "pg_main",
			Op:  "query",
			Rows: config.Dist{
				Kind:  "fixed",
				Value: 1,
			},
			CostMs: config.Dist{
				Kind:  "fixed",
				Value: 0,
			},
			HitRatio: 1,
		},
	}

	var downstreamCalls atomic.Int32

	srv, err := New(
		cfg,
		config.NewSampler(31),
		Dependencies{
			Work: noWork,
			Datastore: datastoreFunc(func(
				context.Context,
				int,
				[]config.DatastoreOp,
			) error {
				return context.DeadlineExceeded
			}),
			Downstream: downstreamFunc(func(
				context.Context,
				[]downstream.PlannedCall,
			) downstream.BatchResult {
				downstreamCalls.Add(1)
				return downstream.BatchResult{}
			}),
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	rec := performRequest(t, srv)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf(
			"status=%d, want 500; body=%q",
			rec.Code,
			rec.Body.String(),
		)
	}

	if downstreamCalls.Load() != 0 {
		t.Fatalf(
			"downstream executed %d times after datastore failure",
			downstreamCalls.Load(),
		)
	}
}
