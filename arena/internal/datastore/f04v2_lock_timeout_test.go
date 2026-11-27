package datastore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/intervention"
)

// F04-V2 candidate: the world-side, application-scoped lock_timeout on the
// contention-row UPDATE (datastores[*].lock_timeout_ms). OFF by default.

func TestF04V2LockTimeoutSetterBounds(t *testing.T) {
	b := &PostgresBackend{}
	if b.ContentionLockTimeout() != 0 {
		t.Fatal("a new backend is not OFF")
	}
	for _, d := range []time.Duration{0, time.Millisecond, 500 * time.Millisecond, 300 * time.Second} {
		if err := b.SetContentionLockTimeout(d); err != nil || b.ContentionLockTimeout() != d {
			t.Errorf("%s refused: %v", d, err)
		}
	}
	for _, d := range []time.Duration{-time.Millisecond, 300*time.Second + time.Millisecond, 1500 * time.Microsecond} {
		if err := b.SetContentionLockTimeout(d); err == nil {
			t.Errorf("%s accepted", d)
		}
	}
	if got := lockTimeoutStatement(500 * time.Millisecond); got != "SET LOCAL lock_timeout = 500" {
		t.Fatalf("statement %q", got)
	}
	if contentionUpdateSQL != `UPDATE arena_events SET payload = payload WHERE id = $1` {
		t.Fatal("the contention UPDATE text changed (the lock-evidence sampler matches it exactly)")
	}
}

// timeoutUpdater fails every update the way the bounded backend does at its
// lock_timeout, and counts calls (a hidden retry would show as > 1 per op).
type timeoutUpdater struct {
	fakeBackend
	mu      sync.Mutex
	updates int
}

func (b *timeoutUpdater) UpdateContentionRow(context.Context) error {
	b.mu.Lock()
	b.updates++
	b.mu.Unlock()
	pg := &pgconn.PgError{Code: lockNotAvailable, Message: "canceling statement due to lock timeout"}

	return fmt.Errorf("%w after %s: %w", ErrContentionLockTimeout, 500*time.Millisecond, pg)
}

type outcomeRecorder struct {
	mu   sync.Mutex
	rows []string
}

func (r *outcomeRecorder) ObserveDatastore(slot, kind, op, outcome string, _ time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, op+"="+outcome)
}

// A lock-timeout failure is the existing datastore error path: the op is
// counted once with outcome "timeout", the error reaches the caller (the
// server answers 500 "datastore failure"), and the backend is called exactly
// once (no hidden retry).
func TestF04V2LockTimeoutIsACountedDatastoreErrorNotARetry(t *testing.T) {
	cfg := datastoreTestConfig()
	up := &timeoutUpdater{fakeBackend: fakeBackend{kind: "postgres", identity: "pg:5432"}}
	ex, err := NewExecutor(cfg, map[string]Backend{
		"pg_main":    up,
		"cache_main": &fakeBackend{kind: "redis", identity: "redis:6379"},
	}, config.NewSampler(1))
	if err != nil {
		t.Fatal(err)
	}
	rec := &outcomeRecorder{}
	ex.SetMetrics(rec)
	ops := []config.DatastoreOp{
		{Ref: "pg_main", Op: "query", Rows: config.Dist{Kind: "fixed", Value: 1}, CostMs: config.Dist{Kind: "fixed", Value: 0}, HitRatio: 1},
		{Ref: "pg_main", Op: "update", Rows: config.Dist{Kind: "fixed", Value: 1}, CostMs: config.Dist{Kind: "fixed", Value: 0}, HitRatio: 1},
	}
	err = ex.Execute(context.Background(), 0, ops)
	if !errors.Is(err, ErrContentionLockTimeout) {
		t.Fatalf("error %v is not the lock timeout", err)
	}
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "55P03" {
		t.Fatalf("the server error is not preserved: %v", err)
	}
	if up.updates != 1 {
		t.Fatalf("backend update called %d times, want exactly 1 (no hidden retry)", up.updates)
	}
	if got := strings.Join(rec.rows, ","); got != "query=ok,update=timeout" {
		t.Fatalf("op outcomes %q, want both ops counted (query=ok,update=timeout)", got)
	}
	if normalizedDatastoreError(err) != "timeout" {
		t.Fatalf("span status %q", normalizedDatastoreError(err))
	}
}

// TestF04V2LockTimeoutAgainstRealPostgres runs only with
// ARENA_TEST_POSTGRES_DSN (skips, never fakes): behind the UNCHANGED F4 hold
// an OFF backend's update keeps waiting, an ON backend's update fails with
// ErrContentionLockTimeout after ~T and leaves no idle-in-transaction session
// or changed session setting behind; after release both are fast again.
func TestF04V2LockTimeoutAgainstRealPostgres(t *testing.T) {
	dsn := os.Getenv("ARENA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("ARENA_TEST_POSTGRES_DSN not supplied")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	world := freshDatabase(t, ctx, dsn)
	holder, err := OpenPostgres(ctx, world, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	on, err := OpenPostgres(ctx, world, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer on.Close()
	const T = 500 * time.Millisecond
	if err := on.SetContentionLockTimeout(T); err != nil {
		t.Fatal(err)
	}
	off, err := OpenPostgres(ctx, world, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer off.Close()
	obs := passive{b: holder}

	if err := on.UpdateContentionRow(ctx); err != nil {
		t.Fatalf("healthy bounded update: %v", err)
	}
	key := "f04v2-" + time.Now().Format("150405.000000000")
	if started, err := holder.StartRowLockHold(ctx, RowLockRequest{Key: key, Rows: 1, Hold: 20 * time.Second}); err != nil || !started {
		t.Fatalf("hold: %v %v", started, err)
	}
	offDone := make(chan error, 1)
	go func() { offDone <- off.UpdateContentionRow(ctx) }()

	s := time.Now()
	err = on.UpdateContentionRow(ctx)
	waited := time.Since(s)
	if !errors.Is(err, ErrContentionLockTimeout) {
		t.Fatalf("bounded update behind the hold: %v", err)
	}
	if waited < T || waited > T+2*time.Second {
		t.Fatalf("bounded update waited %s, want ~%s", waited, T)
	}
	if waited < intervention.LockWaitThreshold {
		t.Fatalf("bounded wait %s is below the actuator's LockWaitThreshold", waited)
	}
	select {
	case err := <-offDone:
		t.Fatalf("the OFF update finished while the lock was held: %v", err)
	default:
	}
	// The SET LOCAL never outlives its transaction on the pooled connection.
	var setting string
	if err := on.pool.QueryRow(ctx, `SHOW lock_timeout`).Scan(&setting); err != nil || setting != "0" {
		t.Fatalf("lock_timeout leaked onto the pooled connection: %q %v", setting, err)
	}
	if released, err := holder.ReleaseRowLockHold(ctx, key); err != nil || !released {
		t.Fatalf("release: %v %v", released, err)
	}
	if err := <-offDone; err != nil {
		t.Fatalf("OFF update after release: %v", err)
	}
	if err := on.UpdateContentionRow(ctx); err != nil {
		t.Fatalf("bounded update after release: %v", err)
	}
	if h, w, i := obs.residue(ctx, t); h != 0 || w != 0 || i != 0 {
		t.Fatalf("residue: %d marker lock(s), %d waiting, %d idle-in-transaction", h, w, i)
	}
}
