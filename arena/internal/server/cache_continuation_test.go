package server

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
)

type r40ContinuationDownstream struct {
	calls atomic.Int32
}

func (d *r40ContinuationDownstream) Execute(
	_ context.Context,
	planned []downstream.PlannedCall,
) downstream.BatchResult {
	d.calls.Add(
		int32(len(planned)),
	)

	results := make(
		[]downstream.Result,
		0,
		len(planned),
	)

	for _, call := range planned {
		results = append(
			results,
			downstream.Result{
				Slot:     call.Slot,
				Required: call.Config.Required,
				Outcome:  downstream.OutcomeOK,
				Reason:   downstream.ReasonOK,
				Duration: time.Millisecond,
			},
		)
	}

	return downstream.BatchResult{
		Results: results,
	}
}

func TestR40CacheContinuationHitAndMiss(
	t *testing.T,
) {
	for _, tc := range []struct {
		name      string
		hit       bool
		wantCalls int32
	}{
		{
			name:      "hit_suppresses_origin",
			hit:       true,
			wantCalls: 0,
		},
		{
			name:      "miss_executes_origin",
			hit:       false,
			wantCalls: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := continuationServerConfig()

			cfg.Datastores = map[string]config.DatastoreConfig{
				"cache_main": {
					Kind:    "redis",
					AddrEnv: "ARENA_TEST_CACHE_ADDR",
					Pool:    1,
				},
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
					HitRatio: 1,
				},
			}

			cfg.Endpoints[0].Cache = &config.CacheConfig{
				Datastore: "cache_main",
				Origin:    "svc-011",
			}

			downstreamRecorder :=
				&r40ContinuationDownstream{}

			srv, err := New(
				cfg,
				config.NewSampler(9940),
				Dependencies{
					Downstream: downstreamRecorder,
					Datastore: r40CacheDatastore{
						hit: tc.hit,
					},
					Work: noWork,
				},
			)
			if err != nil {
				t.Fatalf(
					"create server: %v",
					err,
				)
			}

			if err := srv.Continue(
				context.Background(),
				"/work",
			); err != nil {
				t.Fatalf(
					"continue: %v",
					err,
				)
			}

			if got := downstreamRecorder.calls.Load(); got != tc.wantCalls {
				t.Fatalf(
					"downstream calls=%d, want %d",
					got,
					tc.wantCalls,
				)
			}
		})
	}
}
