package datastore

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/intervention"
)

// CP9-GATE-B-SOURCE-REPAIR, Repair F: the world's ordinary PostgreSQL
// workload updates the one contention row F-PG-LOCK-CONTENTION's unchanged
// held row lock covers, so the fault is a real wait for real workload.

// blockingUpdater is a postgres backend whose contention-row update blocks
// until released, as it does behind a held row lock.
type blockingUpdater struct {
	fakeBackend
	mu      sync.Mutex
	gate    chan struct{}
	updates int
}

func (b *blockingUpdater) UpdateContentionRow(ctx context.Context) error {
	b.mu.Lock()
	b.updates++
	gate := b.gate
	b.mu.Unlock()
	if gate == nil {
		return nil
	}
	select {
	case <-gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestUpdateOperationIsWorkloadCodeAndObservedPassively (F4 tests 2, 6, 7):
// the "update" op is executed by the ordinary datastore executor (the code
// every arena-node request runs), and the runtime registry sees each one
// start and end without taking part in it. An update still blocked is
// already counted as waited; one that finished slow is counted at its start;
// a fast one is exercised but never waited.
func TestUpdateOperationIsWorkloadCodeAndObservedPassively(t *testing.T) {
	cfg := datastoreTestConfig()
	pgSlot, _ := config.AssignSlots(cfg).DatastoreSlot("pg_main")

	var mu sync.Mutex
	clock := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	advance := func(d time.Duration) { mu.Lock(); clock = clock.Add(d); mu.Unlock() }
	reg := intervention.NewRegistry(now)

	pg := &blockingUpdater{fakeBackend: fakeBackend{kind: "postgres", identity: "pg:5432"}}
	ex, err := NewExecutor(cfg, map[string]Backend{
		"pg_main":    pg,
		"cache_main": &fakeBackend{kind: "redis", identity: "redis:6379"},
	}, config.NewSampler(1))
	if err != nil {
		t.Fatal(err)
	}
	ex.SetLatencyInjector(reg)
	path := "update/" + pgSlot
	t0 := now()
	window := func() intervention.PathObservation {
		o, err := reg.Observe(path, t0, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}

		return o
	}

	// Healthy: completes at once, exercised, never waited.
	if err := ex.Execute(context.Background(), 0, []config.DatastoreOp{op("pg_main", "update")}); err != nil {
		t.Fatal(err)
	}
	if o := window(); o != (intervention.PathObservation{Exercised: 1, Failed: 0}) {
		t.Fatalf("healthy update observed as %+v", o)
	}

	// Behind a held lock: still blocked, yet already observed as waiting.
	pg.mu.Lock()
	pg.gate = make(chan struct{})
	pg.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- ex.Execute(context.Background(), 0, []config.DatastoreOp{op("pg_main", "update")}) }()
	deadline := time.Now().Add(5 * time.Second)
	for window().Exercised < 2 {
		if time.Now().After(deadline) {
			t.Fatal("the blocked update never started")
		}
		time.Sleep(time.Millisecond)
	}
	advance(intervention.LockWaitThreshold + time.Second)
	if o := window(); o != (intervention.PathObservation{Exercised: 2, Failed: 1}) {
		t.Fatalf("blocked update observed as %+v", o)
	}
	close(pg.gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if o := window(); o != (intervention.PathObservation{Exercised: 2, Failed: 1}) {
		t.Fatalf("finished slow update observed as %+v; it must be counted once, at its start", o)
	}

	// A window opened after the slow update began never inherits it.
	if o, _ := reg.Observe(path, now(), now().Add(time.Minute)); o != (intervention.PathObservation{}) {
		t.Fatalf("a later window inherited %+v", o)
	}
	if pg.updates != 2 {
		t.Fatalf("observation changed the number of updates: %d", pg.updates)
	}

	// Only PostgreSQL has a contention row.
	if err := ex.Execute(context.Background(), 0, []config.DatastoreOp{op("cache_main", "update")}); err == nil {
		t.Fatal("an update ran against a datastore with no contention row")
	}
}

// freshDatabase creates an empty database on the operator-supplied server
// and returns its DSN, so world initialization is tested from nothing.
func freshDatabase(t *testing.T, ctx context.Context, dsn string) string {
	t.Helper()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())

	name := fmt.Sprintf("arena_f4_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), dsn)
		if err == nil {
			_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			_ = c.Close(context.Background())
		}
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name

	return u.String()
}

// passive is the observer's view of the database: pg_locks and
// pg_stat_activity only, read on its own connection. It never takes a lock
// on arena_events.
type passive struct{ b *PostgresBackend }

func (p passive) count(ctx context.Context, t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := p.b.pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n
}

// waitingUpdates counts workload UPDATE sessions waiting on a lock held by
// the F4 session (the one carrying its advisory marker class).
func (p passive) waitingUpdates(ctx context.Context, t *testing.T) int {
	return p.count(ctx, t, `
		SELECT count(*) FROM pg_stat_activity w
		 WHERE w.wait_event_type = 'Lock'
		   AND w.query LIKE 'UPDATE arena_events%'
		   AND pg_blocking_pids(w.pid) && ARRAY(
		         SELECT pid FROM pg_locks WHERE locktype = 'advisory' AND classid::bigint = $1 AND granted)`,
		rowLockAdvisoryClass)
}

func (p passive) residue(ctx context.Context, t *testing.T) (holders, waiting, idleInTx int) {
	holders = p.count(ctx, t, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND classid::bigint = $1`, rowLockAdvisoryClass)
	waiting = p.count(ctx, t, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()`)
	idleInTx = p.count(ctx, t, `SELECT count(*) FROM pg_stat_activity WHERE state LIKE 'idle in transaction%' AND datname = current_database() AND pid <> pg_backend_pid()`)

	return holders, waiting, idleInTx
}

// TestContentionAgainstRealPostgres (F4 tests 1, 4, 5, 9, 10, 11, 14) runs
// only when the operator supplies ARENA_TEST_POSTGRES_DSN; absent it skips
// and never fakes. On a fresh database it proves world initialization seeds
// exactly one stable contention row even when several arena-nodes start at
// once, the healthy update is fast, the UNCHANGED F4 hold (SELECT ... FOR
// UPDATE on the lowest arena_events rows) makes the ordinary update a real
// wait that a passive pg_locks / pg_stat_activity read sees, release lets it
// finish, the update is fast again, and nothing is left behind.
func TestContentionAgainstRealPostgres(t *testing.T) {
	dsn := os.Getenv("ARENA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("ARENA_TEST_POSTGRES_DSN not supplied")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	world := freshDatabase(t, ctx, dsn)

	// Nothing seeded yet: an attach that creates nothing sees no row.
	bare, err := AttachPostgres(ctx, world, 2)
	if err != nil {
		t.Fatal(err)
	}
	if present, err := bare.ContentionRowPresent(ctx); err != nil || present {
		t.Fatalf("contention row present before world initialization: %v %v", present, err)
	}
	bare.Close()

	// Several arena-nodes initialize the same datastore at once.
	var wg sync.WaitGroup
	nodes := make([]*PostgresBackend, 4)
	errs := make([]error, len(nodes))
	for i := range nodes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			nodes[i], errs[i] = OpenPostgres(ctx, world, 4)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("node %d: %v", i, err)
		}
		defer nodes[i].Close()
	}
	b := nodes[0]
	obs := passive{b: nodes[1]}

	if n := obs.count(ctx, t, `SELECT count(*) FROM arena_events WHERE id = $1 AND payload = $2`, ContentionRowID, contentionRowPayload); n != 1 {
		t.Fatalf("contention rows: %d", n)
	}
	// Ordinary inserts never collide with, or precede, the seeded row.
	if err := nodes[2].Insert(ctx, 3); err != nil {
		t.Fatalf("insert after seeding: %v", err)
	}
	if n := obs.count(ctx, t, `SELECT count(*) FROM arena_events WHERE id <= $1`, ContentionRowID); n != 1 {
		t.Fatalf("rows at or below the contention row: %d", n)
	}
	if present, err := b.ContentionRowPresent(ctx); err != nil || !present {
		t.Fatalf("present: %v %v", present, err)
	}

	// Healthy: the ordinary update is fast.
	start := time.Now()
	if err := nodes[3].UpdateContentionRow(ctx); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > intervention.LockWaitThreshold {
		t.Fatalf("healthy update took %s", d)
	}

	// F4, unchanged: the hold's FOR UPDATE on the lowest rows covers the
	// contention row, so the ordinary update genuinely waits behind it.
	key := "f4-contention-" + time.Now().Format("150405.000000000")
	if started, err := b.StartRowLockHold(ctx, RowLockRequest{Key: key, Rows: 1, Hold: 20 * time.Second}); err != nil || !started {
		t.Fatalf("hold: %v %v", started, err)
	}
	updated := make(chan time.Duration, 1)
	updateErr := make(chan error, 1)
	go func() {
		s := time.Now()
		err := nodes[3].UpdateContentionRow(ctx)
		updateErr <- err
		updated <- time.Since(s)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for obs.waitingUpdates(ctx, t) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("no workload update is seen waiting behind the held row lock")
		}
		time.Sleep(50 * time.Millisecond)
	}
	select {
	case <-updated:
		t.Fatal("the workload update completed while the row lock was held")
	case <-time.After(intervention.LockWaitThreshold + 200*time.Millisecond):
	}

	if released, err := b.ReleaseRowLockHold(ctx, key); err != nil || !released {
		t.Fatalf("release: %v %v", released, err)
	}
	if err := <-updateErr; err != nil {
		t.Fatalf("the waiting update failed after release: %v", err)
	}
	if waited := <-updated; waited < intervention.LockWaitThreshold {
		t.Fatalf("the update waited only %s", waited)
	}

	// Recovered: fast again, and nothing left behind.
	start = time.Now()
	if err := nodes[3].UpdateContentionRow(ctx); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > intervention.LockWaitThreshold {
		t.Fatalf("update after recovery took %s", d)
	}
	if held, _ := b.RowLockHeld(ctx, key); held {
		t.Fatal("the F4 hold is still in place")
	}
	if h, w, i := obs.residue(ctx, t); h != 0 || w != 0 || i != 0 {
		t.Fatalf("residue after recovery: %d F4 marker lock(s), %d waiting session(s), %d idle-in-transaction session(s)", h, w, i)
	}

	// The stable row cannot be deleted from under the workload silently:
	// an update of an absent row is an error, never a quiet no-op.
	if _, err := b.pool.Exec(ctx, `DELETE FROM arena_events WHERE id = $1`, ContentionRowID); err != nil {
		t.Fatal(err)
	}
	if err := nodes[3].UpdateContentionRow(ctx); err == nil || !strings.Contains(err.Error(), "absent") {
		t.Fatalf("update of an absent contention row: %v", err)
	}
	if present, err := b.ContentionRowPresent(ctx); err != nil || present {
		t.Fatalf("absent row reported present: %v %v", present, err)
	}
}
