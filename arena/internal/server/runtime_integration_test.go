package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/datastore"
	"github.com/psekashyap/odys/arena/internal/downstream"
	"github.com/psekashyap/odys/arena/internal/queue"
	"github.com/redis/go-redis/v9"
)

func TestRuntimeIntegrationHTTPDatastoresDownstreamAndQueue(t *testing.T) {
	postgresDSN := os.Getenv("ARENA_TEST_POSTGRES_DSN")
	redisAddr := os.Getenv("ARENA_TEST_REDIS_ADDR")

	if postgresDSN == "" || redisAddr == "" {
		t.Skip(
			"ARENA_TEST_POSTGRES_DSN and ARENA_TEST_REDIS_ADDR must both be set",
		)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var downstreamHits atomic.Int32

	dependency := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			downstreamHits.Add(1)

			if r.URL.Path != "/inventory" {
				http.NotFound(w, r)
				return
			}

			w.WriteHeader(http.StatusNoContent)
		}),
	)
	defer dependency.Close()

	cfg := config.Config{
		Service: config.ServiceConfig{
			Name:      "svc-014",
			Role:      "mid",
			Version:   "v1",
			DeploySHA: "integration",
		},
		Server: config.ServerConfig{
			Port:          8080,
			MaxConcurrent: 32,
		},
		Endpoints: []config.EndpointConfig{
			{
				Path:   "/orders",
				Weight: 1,
				Work: config.WorkConfig{
					CPUMs: config.Dist{
						Kind:  "fixed",
						Value: 0,
					},
					AllocKB: config.Dist{
						Kind:  "fixed",
						Value: 1,
					},
				},
				Calls: []config.CallConfig{
					{
						Target:    "svc-021",
						Path:      "/inventory",
						Kind:      "sync",
						TimeoutMs: 500,
						Retries: config.RetryConfig{
							Count:     1,
							BackoffMs: 5,
						},
						Required: true,
					},
					{
						Target:       "queue:orders_events",
						Kind:         "async_publish",
						PayloadBytes: 64,
						Required:     false,
					},
				},
				Datastore: []config.DatastoreOp{
					{
						Ref: "pg_main",
						Op:  "query",
						Rows: config.Dist{
							Kind:  "fixed",
							Value: 2,
						},
						CostMs: config.Dist{
							Kind:  "fixed",
							Value: 0,
						},
						HitRatio: 1,
					},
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
						HitRatio:      1,
						MissPenaltyMs: 0,
					},
				},
			},
		},
		Datastores: map[string]config.DatastoreConfig{
			"pg_main": {
				Kind:   "postgres",
				DSNEnv: "ARENA_TEST_POSTGRES_DSN",
				Pool:   4,
			},
			"cache_main": {
				Kind:    "redis",
				AddrEnv: "ARENA_TEST_REDIS_ADDR",
				Pool:    4,
			},
		},
		Telemetry: config.TelemetryConfig{
			MetricDialect: "canonical",
			LogFormat:     "json",
			SampleRatio:   1,
		},
		Behaviour: config.BehaviourConfig{
			QueueDepthMetric: true,
			ShedLoadAbove:    0.8,
			GracefulDegrade:  true,
		},
	}

	if err := cfg.Validate(); err != nil {
		t.Fatalf("integration config invalid: %v", err)
	}

	backends, err := datastore.OpenConfiguredBackends(ctx, cfg)
	if err != nil {
		t.Fatalf("open configured datastores: %v", err)
	}
	defer datastore.CloseBackends(backends)

	sampler := config.NewSampler(300)

	datastoreExecutor, err := datastore.NewExecutor(
		cfg,
		backends,
		sampler,
	)
	if err != nil {
		t.Fatal(err)
	}

	downstreamClient := downstream.New(
		sampler,
		downstream.StaticResolver{
			"svc-021": dependency.URL,
		},
	)

	redisClient := redis.NewClient(&redis.Options{
		Addr: redisAddr,
	})
	defer redisClient.Close()

	if err := redisClient.Ping(ctx).Err(); err != nil {
		t.Fatalf("ping queue Redis: %v", err)
	}

	const stream = "orders_events"

	if err := redisClient.Del(
		ctx,
		stream,
		stream+".dlq",
	).Err(); err != nil {
		t.Fatalf("clean integration streams: %v", err)
	}

	defer redisClient.Del(
		context.Background(),
		stream,
		stream+".dlq",
	)

	queuePublisher := queue.NewPublisher(
		queue.NewRedisStore(redisClient),
	)

	srv, err := New(
		cfg,
		sampler,
		Dependencies{
			Downstream: downstreamClient,
			Queue:      queuePublisher,
			Datastore:  datastoreExecutor,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(
		http.MethodGet,
		"/orders",
		nil,
	)
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf(
			"HTTP status=%d, want 200; body=%q",
			rec.Code,
			rec.Body.String(),
		)
	}

	if rec.Header().Get("X-Arena-Degraded") != "" {
		t.Fatalf(
			"healthy integrated request unexpectedly degraded: %q",
			rec.Header().Get("X-Arena-Degraded"),
		)
	}

	if downstreamHits.Load() != 1 {
		t.Fatalf(
			"downstream hits=%d, want 1",
			downstreamHits.Load(),
		)
	}

	depth, err := redisClient.XLen(ctx, stream).Result()
	if err != nil {
		t.Fatalf("read Redis stream depth: %v", err)
	}

	if depth != 1 {
		t.Fatalf("Redis stream depth=%d, want 1", depth)
	}

	messages, err := redisClient.XRangeN(
		ctx,
		stream,
		"-",
		"+",
		1,
	).Result()
	if err != nil {
		t.Fatalf("read published Redis message: %v", err)
	}

	if len(messages) != 1 {
		t.Fatalf("published Redis messages=%d, want 1", len(messages))
	}

	if eventID := stringValueForServerTest(messages[0].Values["event_id"]); eventID == "" {
		t.Fatal("published Redis message has no event_id")
	}

	if srv.Inflight() != 0 {
		t.Fatalf("inflight after integrated request=%d, want 0", srv.Inflight())
	}
}

func stringValueForServerTest(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case []byte:
		return string(v)
	default:
		return ""
	}
}
