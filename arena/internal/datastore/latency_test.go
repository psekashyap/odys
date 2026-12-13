package datastore

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/intervention"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const clientPathDelay = 80 * time.Millisecond

func latencyFixture(t *testing.T) (*Executor, *intervention.Registry, config.Config, *tracetest.SpanRecorder, string, string, func(time.Time)) {
	t.Helper()

	cfg := datastoreTestConfig()
	slots := config.AssignSlots(cfg)
	redisSlot, _ := slots.DatastoreSlot("cache_main")
	pgSlot, _ := slots.DatastoreSlot("pg_main")

	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	set := func(v time.Time) { clock = v }
	reg := intervention.NewRegistry(func() time.Time { return clock })

	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	ex, err := NewExecutorWithTracer(cfg, map[string]Backend{
		"pg_main":    &fakeBackend{kind: "postgres", identity: "postgres.internal:5432"},
		"cache_main": &fakeBackend{kind: "redis", identity: "redis.internal:6379", getFound: true},
	}, config.NewSampler(1), tp.Tracer("t"))
	if err != nil {
		t.Fatal(err)
	}
	ex.SetLatencyInjector(reg)

	return ex, reg, cfg, recorder, redisSlot, pgSlot, set
}

func op(ref, kind string) config.DatastoreOp {
	return config.DatastoreOp{
		Ref: ref, Op: kind, HitRatio: 1,
		Rows:   config.Dist{Kind: "fixed", Value: 1},
		CostMs: config.Dist{Kind: "fixed", Value: 0},
	}
}

func timed(t *testing.T, ex *Executor, o config.DatastoreOp) time.Duration {
	t.Helper()

	start := time.Now()
	if err := ex.Execute(context.Background(), 0, []config.DatastoreOp{o}); err != nil {
		t.Fatal(err)
	}

	return time.Since(start)
}

func TestF5OnlyTargetedSlotDelayedInsideTracingInterval(t *testing.T) {
	ex, reg, _, rec, redisSlot, _, _ := latencyFixture(t)
	_, _, err := reg.Apply(intervention.Spec{
		Key: "k1", Operation: intervention.DatastoreLatency, Slot: redisSlot,
		Params: map[string]int64{"latency_ms": clientPathDelay.Milliseconds()}, ExpiresAt: time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}

	if d := timed(t, ex, op("pg_main", "query")); d >= clientPathDelay/2 {
		t.Errorf("untargeted slot delayed %v", d)
	}
	if d := timed(t, ex, op("cache_main", "get")); d < clientPathDelay {
		t.Errorf("targeted slot not delayed: %v", d)
	}

	var redisSpan sdktrace.ReadOnlySpan
	for _, s := range rec.Ended() {
		if v, _ := attrValue(s, "arena.datastore.slot"); v == redisSlot {
			redisSpan = s
		}
	}
	if redisSpan == nil {
		t.Fatal("no span for the targeted slot")
	}
	if got := redisSpan.EndTime().Sub(redisSpan.StartTime()); got < clientPathDelay {
		t.Errorf("delay is outside the tracing interval: span lasted %v", got)
	}

	// Spans carry only the local slot; the private slot -> resource mapping
	// and the intervention identity never appear.
	for _, s := range rec.Ended() {
		for _, a := range s.Attributes() {
			v := strings.ToLower(a.Value.Emit())
			for _, banned := range []string{"redis.internal", "cache_main", "pg_main", "k1", "datastore_latency", "fault", "inject"} {
				if strings.Contains(v, banned) {
					t.Errorf("span attribute %s=%q names %q", a.Key, v, banned)
				}
			}
		}
	}
}

func TestF5ExpiryRemovesDelayWithoutController(t *testing.T) {
	ex, reg, _, _, redisSlot, _, setClock := latencyFixture(t)
	exp := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	if _, _, err := reg.Apply(intervention.Spec{
		Key: "k1", Operation: intervention.DatastoreLatency, Slot: redisSlot,
		Params: map[string]int64{"latency_ms": clientPathDelay.Milliseconds()}, ExpiresAt: exp,
	}); err != nil {
		t.Fatal(err)
	}
	setClock(exp)
	if d := timed(t, ex, op("cache_main", "get")); d >= clientPathDelay/2 {
		t.Fatalf("delay survived its deadline: %v", d)
	}
}

func TestExecutorWithoutInjectorUnchanged(t *testing.T) {
	ex, _, _, _, _, _, _ := latencyFixture(t)
	ex.SetLatencyInjector(nil)
	if d := timed(t, ex, op("cache_main", "get")); d >= clientPathDelay/2 {
		t.Fatalf("unexpected delay %v", d)
	}
}

// TestF5MechanismIsClientPathOnly: no Redis server-side or network command
// exists anywhere on the F5 path.
func TestF5MechanismIsClientPathOnly(t *testing.T) {
	for _, f := range []string{"executor.go", "../intervention/registry.go", "../intervention/control.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s := strings.ToLower(string(b))
		for _, banned := range []string{"client pause", "debug sleep", "flushall", "flushdb", "shutdown nosave", "net_admin", "qdisc", "slowlog"} {
			if strings.Contains(s, banned) {
				t.Errorf("%s contains %q", f, banned)
			}
		}
	}
}
