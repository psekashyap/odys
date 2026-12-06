package server

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/datastore"
	"github.com/psekashyap/odys/arena/internal/downstream"
)

type r40CacheDatastore struct {
	hit bool
}

func (d r40CacheDatastore) Execute(
	context.Context,
	int,
	[]config.DatastoreOp,
) error {
	// The test knows whether this lookup was a hit or miss.
	// The production interface currently has no way to return
	// that semantic result to Server.
	return nil
}

func (d r40CacheDatastore) ExecuteWithResult(
	_ context.Context,
	_ int,
	ops []config.DatastoreOp,
) (datastore.ExecutionResult, error) {
	result := datastore.ExecutionResult{
		Ops: make(
			[]datastore.OpResult,
			0,
			len(ops),
		),
	}

	for _, op := range ops {
		opResult := datastore.OpResult{
			Ref: op.Ref,
			Op:  op.Op,
		}

		if op.Op == "get" {
			found := d.hit
			opResult.Found = &found
		}

		result.Ops = append(
			result.Ops,
			opResult,
		)
	}

	return result, nil
}

func r40CacheServer(
	t *testing.T,
	cacheHit bool,
	downstreamCalls *atomic.Int32,
) *Server {
	t.Helper()

	cfg := serverTestConfig()

	cfg.Endpoints[0].Routing = config.RoutingConfig{}

	cfg.Endpoints[0].Calls = []config.CallConfig{
		{
			Target:       "svc-origin",
			Path:         "/work",
			Kind:         "sync",
			TimeoutMs:    1000,
			Required:     true,
			PayloadBytes: 64,
		},
	}

	cfg.Datastores = map[string]config.DatastoreConfig{
		"cache_main": {
			Kind:    "redis",
			AddrEnv: "ARENA_TEST_CACHE_ADDR",
			Pool:    1,
		},
	}

	hitRatio := float64(0)
	if cacheHit {
		hitRatio = 1
	}

	cfg.Endpoints[0].Datastore = []config.DatastoreOp{
		{
			Ref: "cache_main",
			Op:  "get",
			Rows: config.Dist{
				Kind:  "fixed",
				Value: 1,
			},
			CostMs: config.Dist{
				Kind:  "fixed",
				Value: 0,
			},
			HitRatio: hitRatio,
		},
	}

	cfg.Endpoints[0].Cache = &config.CacheConfig{
		Datastore: "cache_main",
		Origin:    "svc-origin",
	}

	srv, err := New(
		cfg,
		config.NewSampler(4001),
		Dependencies{
			Work: noWork,
			Datastore: r40CacheDatastore{
				hit: cacheHit,
			},
			Downstream: downstreamFunc(func(
				_ context.Context,
				planned []downstream.PlannedCall,
			) downstream.BatchResult {
				downstreamCalls.Add(1)

				results := make(
					[]downstream.Result,
					len(planned),
				)

				for i := range planned {
					results[i] = downstream.Result{
						Slot: planned[i].Slot,
						Required: planned[i].
							Config.Required,
						Outcome: downstream.OutcomeOK,
					}
				}

				return downstream.BatchResult{
					Results: results,
				}
			}),
		},
	)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	return srv
}

func TestR40CacheHitShortCircuitsOrigin(t *testing.T) {
	var downstreamCalls atomic.Int32

	srv := r40CacheServer(
		t,
		true,
		&downstreamCalls,
	)

	rec := performRequest(t, srv)

	if rec.Code != 200 {
		t.Fatalf(
			"cache-hit status=%d, want 200; body=%q",
			rec.Code,
			rec.Body.String(),
		)
	}

	if got := downstreamCalls.Load(); got != 0 {
		t.Fatalf(
			"cache hit executed origin %d time(s), want 0",
			got,
		)
	}
}

func TestR40CacheMissExecutesOrigin(t *testing.T) {
	var downstreamCalls atomic.Int32

	srv := r40CacheServer(
		t,
		false,
		&downstreamCalls,
	)

	rec := performRequest(t, srv)

	if rec.Code != 200 {
		t.Fatalf(
			"cache-miss status=%d, want 200; body=%q",
			rec.Code,
			rec.Body.String(),
		)
	}

	if got := downstreamCalls.Load(); got != 1 {
		t.Fatalf(
			"cache miss executed origin %d time(s), want 1",
			got,
		)
	}
}
