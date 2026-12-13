package datastore

import (
	"context"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
)

func TestR40RedisGetReturnsActualFoundState(
	t *testing.T,
) {
	for _, tc := range []struct {
		name  string
		found bool
	}{
		{
			name:  "actual_hit",
			found: true,
		},
		{
			name:  "actual_miss",
			found: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := datastoreTestConfig()

			backend := &fakeBackend{
				kind:     "redis",
				identity: "redis.internal:6379",
				getFound: tc.found,
			}

			executor, err := NewExecutor(
				cfg,
				map[string]Backend{
					"pg_main": &fakeBackend{
						kind:     "postgres",
						identity: "postgres.internal:5432",
					},
					"cache_main": backend,
				},
				config.NewSampler(4040),
			)
			if err != nil {
				t.Fatal(err)
			}

			op := config.DatastoreOp{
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
				// Force the sampled expectation to HIT.
				// Backend state must still remain authoritative.
				HitRatio: 1,
			}

			result, err :=
				executor.ExecuteWithResult(
					context.Background(),
					0,
					[]config.DatastoreOp{op},
				)
			if err != nil {
				t.Fatal(err)
			}

			if len(result.Ops) != 1 {
				t.Fatalf(
					"results=%d, want 1",
					len(result.Ops),
				)
			}

			found := result.Ops[0].Found

			if found == nil {
				t.Fatal(
					"Redis GET result missing Found",
				)
			}

			if *found != tc.found {
				t.Fatalf(
					"Found=%v, want %v",
					*found,
					tc.found,
				)
			}
		})
	}
}
