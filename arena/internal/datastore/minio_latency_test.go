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

// F-MINIO-LATENCY reuses the existing DATASTORE_LATENCY hook. A MinIO-backed
// datastore slot goes through executor -> local dN latency hook (inside the
// operation's tracing/metrics interval) -> the existing MinIOBackend (here a
// fake Backend of kind "minio"). This proves the wiring only; nothing here
// touches a MinIO server.
func TestMinIOBackedSlotPassesThroughDatastoreLatencyHook(t *testing.T) {
	cfg := b10MinIOConfig()
	slots := config.AssignSlots(cfg)
	objSlot, ok := slots.DatastoreSlot("object_main")
	if !ok {
		t.Fatal("no slot for the MinIO-backed datastore")
	}
	pgSlot, _ := slots.DatastoreSlot("pg_main")

	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reg := intervention.NewRegistry(func() time.Time { return clock })
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	minio := &fakeBackend{kind: "minio", identity: "minio.internal:9000", getFound: true}
	ex, err := NewExecutorWithTracer(cfg, map[string]Backend{
		"pg_main":     &fakeBackend{kind: "postgres", identity: "postgres.internal:5432"},
		"cache_main":  &fakeBackend{kind: "redis", identity: "redis.internal:6379"},
		"object_main": minio,
	}, config.NewSampler(1010), tp.Tracer("minio-latency"))
	if err != nil {
		t.Fatal(err)
	}
	ex.SetLatencyInjector(reg)

	if _, _, err := reg.Apply(intervention.Spec{
		Key: "k1", Operation: intervention.DatastoreLatency, Slot: objSlot,
		Params: map[string]int64{"latency_ms": clientPathDelay.Milliseconds()}, ExpiresAt: clock.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	// The hook rejects a queue slot for this operation: d<N> only.
	if _, _, err := reg.Apply(intervention.Spec{
		Key: "kq", Operation: intervention.DatastoreLatency, Slot: "q0",
		Params: map[string]int64{"latency_ms": 5}, ExpiresAt: clock.Add(time.Minute),
	}); err == nil {
		t.Fatal("queue slot accepted for datastore latency")
	}

	start := time.Now()
	if err := ex.Execute(context.Background(), 0, cfg.Endpoints[0].Datastore); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < clientPathDelay {
		t.Fatalf("MinIO-backed slot was not delayed: %v", d)
	}

	// The existing backend was reached exactly once, after the delay.
	minio.mu.Lock()
	gets := len(minio.gets)
	minio.mu.Unlock()
	if gets != 1 {
		t.Fatalf("MinIO backend GET calls=%d want=1", gets)
	}

	// The delay sits inside the existing tracing interval of that slot.
	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans=%d want=1", len(spans))
	}
	if v, _ := attrValue(spans[0], "arena.datastore.slot"); v != objSlot {
		t.Fatalf("span slot %q want %q", v, objSlot)
	}
	if got := spans[0].EndTime().Sub(spans[0].StartTime()); got < clientPathDelay {
		t.Fatalf("delay is outside the tracing interval: span lasted %v", got)
	}
	for _, a := range spans[0].Attributes() {
		v := strings.ToLower(a.Value.Emit())
		for _, banned := range []string{"minio.internal", "object_main", "k1", "datastore_latency", "fault", "inject"} {
			if strings.Contains(v, banned) {
				t.Errorf("span attribute %s=%q names %q", a.Key, v, banned)
			}
		}
	}

	// Other slots are untouched and the private counters see only this slot.
	if d := reg.Datastore(pgSlot); d != 0 {
		t.Errorf("unrelated slot delayed %v", d)
	}
	st := reg.Inspect("k1", clock.Add(-time.Second), clock.Add(time.Second))
	if st.Affected < 1 || st.Exercised < st.Affected {
		t.Errorf("exercised=%d affected=%d", st.Exercised, st.Affected)
	}
}

// The mechanism is client-path latency at the executor boundary. The MinIO
// backend and client are untouched, and no destructive or network-shaping
// behaviour exists on the path.
func TestMinIOLatencyMechanismIsClientPathOnly(t *testing.T) {
	for _, f := range []string{"executor.go", "../intervention/registry.go", "../fault/live/objectstore.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s := strings.ToLower(string(b))
		for _, banned := range []string{"removeobject", "removebucket", "makebucket", "putobject", "net_admin", "qdisc", "toxiproxy", "iptables"} {
			if strings.Contains(s, banned) {
				t.Errorf("%s contains %q", f, banned)
			}
		}
	}

	// The latency hook must not be a MinIO-specific path: the backend file is
	// unaware of it.
	b, err := os.ReadFile("minio_backend.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"latency", "intervention", "LatencyInjector"} {
		if strings.Contains(string(b), banned) {
			t.Errorf("minio_backend.go references %q; the existing client must be unchanged", banned)
		}
	}
}
