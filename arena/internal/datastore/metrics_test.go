package datastore

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/telemetry"
)

type metricTestBackend struct {
	kind      string
	identity  string
	queryHits atomic.Int32
}

func (b *metricTestBackend) Kind() string {
	return b.kind
}

func (b *metricTestBackend) Identity() string {
	return b.identity
}

func (b *metricTestBackend) Query(context.Context, int) error {
	b.queryHits.Add(1)
	return nil
}

func (b *metricTestBackend) Insert(context.Context, int) error {
	return nil
}

func (b *metricTestBackend) Get(context.Context, string) (bool, error) {
	return true, nil
}

func (b *metricTestBackend) Set(context.Context, string, []byte) error {
	return nil
}

func (b *metricTestBackend) Close() error {
	return nil
}

func datastoreMetricTestConfig(
	ref string,
	costMs float64,
) config.Config {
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
				Datastore: []config.DatastoreOp{
					{
						Ref: ref,
						Op:  "query",
						Rows: config.Dist{
							Kind:  "fixed",
							Value: 2,
						},
						CostMs: config.Dist{
							Kind:  "fixed",
							Value: costMs,
						},
						HitRatio: 1,
					},
				},
			},
		},
		Datastores: map[string]config.DatastoreConfig{
			ref: {
				Kind:   "postgres",
				DSNEnv: "IGNORED_IN_UNIT_TEST",
				Pool:   2,
			},
		},
	}
}

func scrapeDatastoreMetrics(
	t *testing.T,
	metrics *telemetry.Metrics,
) string {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()

	metrics.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf(
			"metrics status=%d body=%q",
			rec.Code,
			rec.Body.String(),
		)
	}

	return rec.Body.String()
}

func metricLine(body, prefix string) string {
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}

	return ""
}

func TestDatastoreSuccessMovesCanonicalSlotMetricsWithoutIdentityLeak(
	t *testing.T,
) {
	const (
		hostileRef      = "pg_hidden_main"
		hostileIdentity = "postgres.hidden.internal:5432"
	)

	cfg := datastoreMetricTestConfig(
		hostileRef,
		0,
	)

	backend := &metricTestBackend{
		kind:     "postgres",
		identity: hostileIdentity,
	}

	executor, err := NewExecutor(
		cfg,
		map[string]Backend{
			hostileRef: backend,
		},
		config.NewSampler(420),
	)
	if err != nil {
		t.Fatal(err)
	}

	metrics, err := telemetry.NewMetrics("svc-014")
	if err != nil {
		t.Fatal(err)
	}

	executor.SetMetrics(metrics)

	if err := executor.Execute(
		context.Background(),
		0,
		cfg.Endpoints[0].Datastore,
	); err != nil {
		t.Fatalf("execute datastore query: %v", err)
	}

	if backend.queryHits.Load() != 1 {
		t.Fatalf(
			"query backend calls=%d, want 1",
			backend.queryHits.Load(),
		)
	}

	body := scrapeDatastoreMetrics(t, metrics)

	counter := metricLine(
		body,
		"datastore_ops_total{",
	)

	for _, expected := range []string{
		`datastore_slot="d0"`,
		`kind="postgres"`,
		`op="query"`,
		`outcome="ok"`,
		`service="svc-014"`,
		`} 1`,
	} {
		if !strings.Contains(counter, expected) {
			t.Fatalf(
				"datastore success counter missing %q: %q",
				expected,
				counter,
			)
		}
	}

	duration := metricLine(
		body,
		"datastore_duration_seconds_count{",
	)

	for _, expected := range []string{
		`datastore_slot="d0"`,
		`kind="postgres"`,
		`op="query"`,
		`service="svc-014"`,
		`} 1`,
	} {
		if !strings.Contains(duration, expected) {
			t.Fatalf(
				"datastore duration metric missing %q: %q",
				expected,
				duration,
			)
		}
	}

	for _, forbidden := range []string{
		hostileRef,
		hostileIdentity,
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf(
				"metrics leaked datastore identity %q",
				forbidden,
			)
		}
	}
}

func TestDatastoreTimeoutMovesTimeoutMetricWithoutCallingBackend(
	t *testing.T,
) {
	const hostileRef = "pg_timeout_secret"

	cfg := datastoreMetricTestConfig(
		hostileRef,
		500,
	)

	backend := &metricTestBackend{
		kind:     "postgres",
		identity: "timeout-db.internal:5432",
	}

	executor, err := NewExecutor(
		cfg,
		map[string]Backend{
			hostileRef: backend,
		},
		config.NewSampler(421),
	)
	if err != nil {
		t.Fatal(err)
	}

	metrics, err := telemetry.NewMetrics("svc-014")
	if err != nil {
		t.Fatal(err)
	}

	executor.SetMetrics(metrics)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		20*time.Millisecond,
	)
	defer cancel()

	err = executor.Execute(
		ctx,
		0,
		cfg.Endpoints[0].Datastore,
	)

	if err == nil {
		t.Fatal("timeout datastore operation unexpectedly succeeded")
	}

	if backend.queryHits.Load() != 0 {
		t.Fatalf(
			"backend query ran after timeout; calls=%d",
			backend.queryHits.Load(),
		)
	}

	body := scrapeDatastoreMetrics(t, metrics)

	counter := metricLine(
		body,
		"datastore_ops_total{",
	)

	for _, expected := range []string{
		`datastore_slot="d0"`,
		`kind="postgres"`,
		`op="query"`,
		`outcome="timeout"`,
		`} 1`,
	} {
		if !strings.Contains(counter, expected) {
			t.Fatalf(
				"datastore timeout counter missing %q: %q",
				expected,
				counter,
			)
		}
	}

	duration := metricLine(
		body,
		"datastore_duration_seconds_count{",
	)

	if !strings.Contains(duration, `} 1`) {
		t.Fatalf(
			"timeout duration histogram count should be 1: %q",
			duration,
		)
	}

	if strings.Contains(body, hostileRef) {
		t.Fatalf(
			"metrics leaked timeout datastore ref %q",
			hostileRef,
		)
	}
}
