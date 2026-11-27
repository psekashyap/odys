package config

import (
	"math"
	"strings"
	"testing"
)

func validConfig() Config {
	return Config{
		Service: ServiceConfig{
			Name: "svc-014",
			Role: "mid",
		},
		Server: ServerConfig{
			Port:          8080,
			MaxConcurrent: 32,
		},
		Endpoints: []EndpointConfig{
			{
				Path:   "/orders",
				Weight: 1,
				Work: WorkConfig{
					CPUMs: Dist{
						Kind:   "lognormal",
						Median: 2,
						Sigma:  0.2,
						Min:    0,
						Max:    20,
					},
					AllocKB: Dist{
						Kind: "uniform",
						Min:  1,
						Max:  8,
					},
				},
				Calls: []CallConfig{
					{
						Target:    "svc-021",
						Path:      "/inventory",
						Kind:      "sync",
						TimeoutMs: 500,
						Retries: RetryConfig{
							Count:     1,
							BackoffMs: 10,
						},
					},
					{
						Target:       "queue:orders_events",
						Kind:         "async_publish",
						PayloadBytes: 128,
					},
				},
				Datastore: []DatastoreOp{
					{
						Ref: "pg_main",
						Op:  "query",
						Rows: Dist{
							Kind:  "fixed",
							Value: 1,
						},
						CostMs: Dist{
							Kind:   "lognormal",
							Median: 3,
							Sigma:  0.2,
							Max:    30,
						},
						HitRatio: 0.9,
					},
				},
			},
		},
		Consumers: []ConsumerConfig{
			{
				Queue:       "orders_events",
				Concurrency: 2,
				Work: WorkConfig{
					CPUMs: Dist{
						Kind:  "fixed",
						Value: 1,
					},
					AllocKB: Dist{
						Kind: "uniform",
						Min:  0,
						Max:  4,
					},
				},
				OnError: OnErrConfig{
					Retry: 1,
					DLQ:   true,
				},
			},
		},
		Datastores: map[string]DatastoreConfig{
			"pg_main": {
				Kind:   "postgres",
				DSNEnv: "ARENA_PG_DSN",
				Pool:   4,
			},
			"cache_main": {
				Kind:    "redis",
				AddrEnv: "ARENA_REDIS_ADDR",
				Pool:    4,
			},
		},
		Telemetry: TelemetryConfig{
			MetricDialect: "canonical",
			LogFormat:     "json",
			SampleRatio:   1,
		},
		Behaviour: BehaviourConfig{
			ShedLoadAbove:   0.8,
			GracefulDegrade: true,
		},
	}
}

func TestLoadRejectsUnknownYAMLField(t *testing.T) {
	const raw = `
service:
  name: svc-014
  role: mid
  unknown_field: nope
`
	_, err := Load(strings.NewReader(raw))
	if err == nil {
		t.Fatal("expected unknown YAML field to be rejected")
	}
	if !strings.Contains(err.Error(), "unknown_field") {
		t.Fatalf("expected error to name unknown field, got: %v", err)
	}
}

func TestLoadRejectsMultipleYAMLDocuments(t *testing.T) {
	cfg := validYAML()
	raw := cfg + "\n---\nservice:\n  name: second\n"

	_, err := Load(strings.NewReader(raw))
	if err == nil {
		t.Fatal("expected multiple YAML documents to be rejected")
	}
}

func TestLoadValidConfig(t *testing.T) {
	if _, err := Load(strings.NewReader(validYAML())); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestSemanticValidationRejectsHostileCases(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{
			name: "empty service name",
			mutate: func(c *Config) {
				c.Service.Name = ""
			},
		},
		{
			name: "invalid role",
			mutate: func(c *Config) {
				c.Service.Role = "database"
			},
		},
		{
			name: "invalid port",
			mutate: func(c *Config) {
				c.Server.Port = 70000
			},
		},
		{
			name: "max concurrent zero",
			mutate: func(c *Config) {
				c.Server.MaxConcurrent = 0
			},
		},
		{
			name: "duplicate endpoint",
			mutate: func(c *Config) {
				c.Endpoints = append(
					c.Endpoints,
					EndpointConfig{
						Path:   c.Endpoints[0].Path,
						Weight: 1,
						Work:   c.Endpoints[0].Work,
					},
				)
			},
		},
		{
			name: "all zero endpoint weights",
			mutate: func(c *Config) {
				c.Endpoints[0].Weight = 0
			},
		},
		{
			name: "negative retry count",
			mutate: func(c *Config) {
				c.Endpoints[0].Calls[0].Retries.Count = -1
			},
		},
		{
			name: "negative backoff",
			mutate: func(c *Config) {
				c.Endpoints[0].Calls[0].Retries.BackoffMs = -1
			},
		},
		{
			name: "sync target using URL instead of service identity",
			mutate: func(c *Config) {
				c.Endpoints[0].Calls[0].Target = "http://svc-021:8080"
			},
		},
		{
			name: "sync target using queue",
			mutate: func(c *Config) {
				c.Endpoints[0].Calls[0].Target = "queue:not-a-service"
			},
		},
		{
			name: "sync without path",
			mutate: func(c *Config) {
				c.Endpoints[0].Calls[0].Path = ""
			},
		},
		{
			name: "sync timeout zero",
			mutate: func(c *Config) {
				c.Endpoints[0].Calls[0].TimeoutMs = 0
			},
		},
		{
			name: "async target not queue",
			mutate: func(c *Config) {
				c.Endpoints[0].Calls[1].Target = "svc-099"
			},
		},
		{
			name: "async payload zero",
			mutate: func(c *Config) {
				c.Endpoints[0].Calls[1].PayloadBytes = 0
			},
		},
		{
			name: "unknown datastore ref",
			mutate: func(c *Config) {
				c.Endpoints[0].Datastore[0].Ref = "missing"
			},
		},
		{
			name: "postgres missing dsn env",
			mutate: func(c *Config) {
				ds := c.Datastores["pg_main"]
				ds.DSNEnv = ""
				c.Datastores["pg_main"] = ds
			},
		},
		{
			name: "postgres invalid pool",
			mutate: func(c *Config) {
				ds := c.Datastores["pg_main"]
				ds.Pool = 0
				c.Datastores["pg_main"] = ds
			},
		},
		{
			name: "redis missing addr env",
			mutate: func(c *Config) {
				ds := c.Datastores["cache_main"]
				ds.AddrEnv = ""
				c.Datastores["cache_main"] = ds
			},
		},
		{
			name: "redis invalid pool",
			mutate: func(c *Config) {
				ds := c.Datastores["cache_main"]
				ds.Pool = 0
				c.Datastores["cache_main"] = ds
			},
		},
		{
			name: "invalid hit ratio",
			mutate: func(c *Config) {
				c.Endpoints[0].Datastore[0].HitRatio = 1.1
			},
		},
		{
			name: "negative miss penalty",
			mutate: func(c *Config) {
				c.Endpoints[0].Datastore[0].MissPenaltyMs = -1
			},
		},
		{
			name: "invalid sample ratio",
			mutate: func(c *Config) {
				c.Telemetry.SampleRatio = -0.1
			},
		},
		{
			name: "invalid shed load above",
			mutate: func(c *Config) {
				c.Behaviour.ShedLoadAbove = 0
			},
		},
		{
			name: "noncanonical metric dialect",
			mutate: func(c *Config) {
				c.Telemetry.MetricDialect = "legacy"
			},
		},
		{
			name: "nonjson log format",
			mutate: func(c *Config) {
				c.Telemetry.LogFormat = "text"
			},
		},
		{
			name: "invalid consumer concurrency",
			mutate: func(c *Config) {
				c.Consumers[0].Concurrency = 0
			},
		},
		{
			name: "negative consumer retry",
			mutate: func(c *Config) {
				c.Consumers[0].OnError.Retry = -1
			},
		},
		{
			name: "dangerous unbounded cpu",
			mutate: func(c *Config) {
				c.Endpoints[0].Work.CPUMs.Max = 0
			},
		},
		{
			name: "dangerous unbounded allocation",
			mutate: func(c *Config) {
				c.Endpoints[0].Work.AllocKB = Dist{
					Kind:   "lognormal",
					Median: 10,
					Sigma:  1,
				}
			},
		},
		{
			name: "dangerous unbounded datastore cost",
			mutate: func(c *Config) {
				c.Endpoints[0].Datastore[0].CostMs.Max = 0
			},
		},
		{
			name: "dangerous unbounded datastore rows",
			mutate: func(c *Config) {
				c.Endpoints[0].Datastore[0].Rows = Dist{
					Kind:   "lognormal",
					Median: 10,
					Sigma:  1,
				}
			},
		},
		{
			name: "nested invalid consumer distribution",
			mutate: func(c *Config) {
				c.Consumers[0].Work.CPUMs = Dist{
					Kind: "uniform",
					Min:  5,
					Max:  1,
				}
			},
		},
		{
			name: "postgres incompatible op",
			mutate: func(c *Config) {
				c.Endpoints[0].Datastore[0].Op = "get"
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validConfig()
			tt.mutate(&cfg)

			if err := cfg.Validate(); err == nil {
				t.Fatal("expected config validation failure")
			}
		})
	}
}

func TestDistributionValidation(t *testing.T) {
	valid := []Dist{
		{Kind: "fixed", Value: 0},
		{Kind: "fixed", Value: 4},
		{Kind: "uniform", Min: 0, Max: 10},
		{Kind: "lognormal", Median: 5, Sigma: 0.5, Min: 0, Max: 50},
		{Kind: "zipf", Min: 0, Max: 100, S: 1.2},
	}
	for _, d := range valid {
		if err := d.Validate(); err != nil {
			t.Fatalf("valid distribution %+v rejected: %v", d, err)
		}
	}

	invalid := []Dist{
		{Kind: "unknown"},
		{Kind: "fixed", Value: -1},
		{Kind: "fixed", Value: math.Inf(1)},
		{Kind: "uniform", Min: -1, Max: 2},
		{Kind: "uniform", Min: 5, Max: 2},
		{Kind: "lognormal", Median: 0, Sigma: 1},
		{Kind: "lognormal", Median: 5, Sigma: -1},
		{Kind: "zipf", Min: -1, Max: 10, S: 2},
		{Kind: "zipf", Min: 0.5, Max: 10, S: 2},
		{Kind: "zipf", Min: 0, Max: 10, S: 1},
	}
	for _, d := range invalid {
		if err := d.Validate(); err == nil {
			t.Fatalf("invalid distribution %+v unexpectedly accepted", d)
		}
	}
}

func TestSlotAssignmentDeterministicAndNonIdentity(t *testing.T) {
	cfg := validConfig()

	first := AssignSlots(cfg)
	second := AssignSlots(cfg)

	c0a, ok := first.CallSlot(0, 0)
	if !ok {
		t.Fatal("missing first call slot")
	}
	c0b, _ := second.CallSlot(0, 0)

	if c0a != "c0" || c0b != c0a {
		t.Fatalf("call slot not deterministic: %q / %q", c0a, c0b)
	}
	if c0a == "svc-021" {
		t.Fatal("call slot leaked downstream identity")
	}

	c1, ok := first.CallSlot(0, 1)
	if !ok || c1 != "c1" {
		t.Fatalf("unexpected second call slot: %q ok=%v", c1, ok)
	}

	q0, ok := first.QueueSlot("orders_events")
	if !ok || q0 != "q0" {
		t.Fatalf("unexpected queue slot: %q ok=%v", q0, ok)
	}
	if q0 == "orders_events" {
		t.Fatal("queue slot leaked queue identity")
	}

	d0, ok := first.DatastoreSlot("pg_main")
	if !ok || d0 != "d0" {
		t.Fatalf("unexpected pg datastore slot: %q ok=%v", d0, ok)
	}
	if d0 == "pg_main" {
		t.Fatal("datastore slot leaked datastore identity")
	}

	d1, ok := first.DatastoreSlot("cache_main")
	if !ok || d1 != "d1" {
		t.Fatalf("unexpected unused datastore slot: %q ok=%v", d1, ok)
	}

	truth := first.GroundTruth()
	if truth.Calls["c0"] != "svc-021" {
		t.Fatalf("ground truth did not preserve call mapping: %#v", truth.Calls)
	}
	if truth.Queues["q0"] != "orders_events" {
		t.Fatalf("ground truth did not preserve queue mapping: %#v", truth.Queues)
	}
	if truth.Datastores["d0"] != "pg_main" {
		t.Fatalf("ground truth did not preserve datastore mapping: %#v", truth.Datastores)
	}
}

func TestProducerOnlyQueueReceivesStableSlot(t *testing.T) {
	cfg := validConfig()
	cfg.Consumers = nil

	slots := AssignSlots(cfg)

	q0, ok := slots.QueueSlot("orders_events")
	if !ok || q0 != "q0" {
		t.Fatalf("producer-only queue slot=%q ok=%v, want q0 true", q0, ok)
	}

	truth := slots.GroundTruth()
	if truth.Queues["q0"] != "orders_events" {
		t.Fatalf("queue ground truth=%v", truth.Queues)
	}
}

func TestDuplicateProducerConsumerQueueUsesOneSlot(t *testing.T) {
	cfg := validConfig()

	slots := AssignSlots(cfg)

	q0, ok := slots.QueueSlot("orders_events")
	if !ok || q0 != "q0" {
		t.Fatalf("queue slot=%q ok=%v, want q0 true", q0, ok)
	}

	if got := len(slots.GroundTruth().Queues); got != 1 {
		t.Fatalf("queue mapping count=%d, want 1", got)
	}
}

func TestDatastoreSlotsIgnoreMapIterationOrder(t *testing.T) {
	a := validConfig()
	b := validConfig()

	a.Datastores["z_unused"] = DatastoreConfig{
		Kind:    "redis",
		AddrEnv: "Z_REDIS",
		Pool:    1,
	}
	a.Datastores["a_unused"] = DatastoreConfig{
		Kind:    "redis",
		AddrEnv: "A_REDIS",
		Pool:    1,
	}

	b.Datastores = map[string]DatastoreConfig{
		"a_unused": {
			Kind:    "redis",
			AddrEnv: "A_REDIS",
			Pool:    1,
		},
		"cache_main": a.Datastores["cache_main"],
		"pg_main":    a.Datastores["pg_main"],
		"z_unused": {
			Kind:    "redis",
			AddrEnv: "Z_REDIS",
			Pool:    1,
		},
	}

	sa := AssignSlots(a)
	sb := AssignSlots(b)

	for _, ref := range []string{
		"pg_main",
		"a_unused",
		"cache_main",
		"z_unused",
	} {
		aa, _ := sa.DatastoreSlot(ref)
		bb, _ := sb.DatastoreSlot(ref)

		if aa != bb {
			t.Fatalf(
				"slot for %q changed with map order: %q vs %q",
				ref,
				aa,
				bb,
			)
		}
	}
}

func validYAML() string {
	return `
service:
  name: svc-014
  role: mid
  version: v1
  deploy_sha: abc123

server:
  port: 8080
  max_concurrent: 32

endpoints:
  - path: /orders
    weight: 1
    work:
      cpu_ms:
        dist: lognormal
        median: 2
        sigma: 0.2
        min: 0
        max: 20
      alloc_kb:
        dist: uniform
        min: 1
        max: 8
    calls:
      - target: svc-021
        path: /inventory
        kind: sync
        timeout_ms: 500
        retries:
          count: 1
          backoff_ms: 10
        parallel: false
        required: true
        payload_bytes: 0
      - target: queue:orders_events
        path: ""
        kind: async_publish
        timeout_ms: 0
        retries:
          count: 0
          backoff_ms: 0
        parallel: false
        required: false
        payload_bytes: 128
    datastore:
      - ref: pg_main
        op: query
        rows:
          dist: fixed
          value: 1
        cost_ms:
          dist: lognormal
          median: 3
          sigma: 0.2
          min: 0
          max: 30
        hit_ratio: 0.9
        miss_penalty_ms: 0

consumers:
  - queue: orders_events
    concurrency: 2
    work:
      cpu_ms:
        dist: fixed
        value: 1
      alloc_kb:
        dist: uniform
        min: 0
        max: 4
    on_error:
      retry: 1
      dlq: true

datastores:
  pg_main:
    kind: postgres
    dsn_env: ARENA_PG_DSN
    addr_env: ""
    pool: 4
  cache_main:
    kind: redis
    dsn_env: ""
    addr_env: ARENA_REDIS_ADDR
    pool: 4

telemetry:
  otel_endpoint_env: OTEL_EXPORTER_OTLP_ENDPOINT
  metric_dialect: canonical
  log_format: json
  sample_ratio: 1

behaviour:
  queue_depth_metric: true
  shed_load_above: 0.8
  graceful_degrade: true
`
}
