package datastore

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRowLockRequestBounds(t *testing.T) {
	ok := RowLockRequest{Key: "k1", Rows: 1, Hold: time.Second}
	if err := ok.validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []RowLockRequest{
		{Key: "", Rows: 1, Hold: time.Second},
		{Key: "a b", Rows: 1, Hold: time.Second},
		{Key: "k'; DROP TABLE x;--", Rows: 1, Hold: time.Second},
		{Key: "k", Rows: 0, Hold: time.Second},
		{Key: "k", Rows: maxRowLockRows + 1, Hold: time.Second},
		{Key: "k", Rows: 1, Hold: time.Millisecond},
		{Key: "k", Rows: 1, Hold: maxRowLockHold + time.Second},
	} {
		if bad.validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// TestRowLockCapabilityShape pins the properties that cannot be seen at
// runtime without a database: the existing pool is reused, there is exactly
// one pool, and no deadlock construction or arbitrary SQL entry point exists.
func TestRowLockCapabilityShape(t *testing.T) {
	src, err := os.ReadFile("pg_rowlock.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	for _, banned := range []string{"pgxpool.New", "pgxpool.ParseConfig", "pgx.Connect", "ParseConfig(", "sslmode", "tls."} {
		if strings.Contains(s, banned) {
			t.Errorf("row lock capability creates its own client/config: %q", banned)
		}
	}
	if !strings.Contains(s, "b.pool.Acquire") {
		t.Error("the holder must take a dedicated connection from the existing pool")
	}
	// The contender must genuinely wait: no NOWAIT, no SKIP LOCKED anywhere.
	for _, banned := range []string{"NOWAIT", "SKIP LOCKED"} {
		if strings.Contains(strings.ReplaceAll(s, "no NOWAIT, no SKIP LOCKED", ""), banned) {
			t.Errorf("row lock capability uses %s; contention must be a real wait", banned)
		}
	}
	// One blocking FOR UPDATE for the holder and one for the contender, each a
	// single lock statement per transaction: no lock is ever requested while
	// another is held, so no cycle can form.
	if strings.Count(s, "FOR UPDATE`") != 2 {
		t.Error("exactly two blocking FOR UPDATE statements are allowed (holder, contender)")
	}
	if !strings.Contains(s, "lock_timeout") {
		t.Error("the contender wait must be bounded on the server")
	}
	for _, exported := range []string{"func (b *PostgresBackend) Exec(", "func (b *PostgresBackend) Pool("} {
		if strings.Contains(s, exported) {
			t.Errorf("generic SQL access exported: %s", exported)
		}
	}
	for _, name := range []string{"backend.go", "pg_rowlock.go"} {
		b, _ := os.ReadFile(name)
		if n := strings.Count(string(b), "pgxpool.NewWithConfig"); n > 1 {
			t.Errorf("%s creates %d pools", name, n)
		}
	}
}

// TestRowLockAgainstRealPostgres runs only when the operator supplies a DSN
// (ARENA_TEST_POSTGRES_DSN). Absent configuration skips; it never fakes.
func TestRowLockAgainstRealPostgres(t *testing.T) {
	dsn := os.Getenv("ARENA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("ARENA_TEST_POSTGRES_DSN not supplied")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	b, err := OpenPostgres(ctx, dsn, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	key := "held-lock-" + time.Now().Format("150405.000000000")
	started, err := b.StartRowLockHold(ctx, RowLockRequest{Key: key, Rows: 2, Hold: 3 * time.Second})
	if err != nil || !started {
		t.Fatalf("start: %v %v", started, err)
	}
	if again, err := b.StartRowLockHold(ctx, RowLockRequest{Key: key, Rows: 2, Hold: 3 * time.Second}); err != nil || again {
		t.Fatalf("duplicate start must not hold a second lock: %v %v", again, err)
	}
	if held, err := b.RowLockHeld(ctx, key); err != nil || !held {
		t.Fatalf("held: %v %v", held, err)
	}
	if c, err := b.ContendRowLock(ctx, 2, 400*time.Millisecond); err != nil || c.Acquired || c.Waited < 300*time.Millisecond {
		t.Fatalf("contender must genuinely wait behind the holder and give up at its bound: %+v %v", c, err)
	}

	if released, err := b.ReleaseRowLockHold(ctx, key); err != nil || !released {
		t.Fatalf("release: %v %v", released, err)
	}
	if released, err := b.ReleaseRowLockHold(ctx, key); err != nil || released {
		t.Fatalf("duplicate release must be a no-op: %v %v", released, err)
	}
	if applied, released, err := b.RowLockJournal(ctx, key); err != nil || !applied || !released {
		t.Fatalf("journal: %v %v %v", applied, released, err)
	}
	if applied, _, err := b.RowLockJournal(ctx, key+"-never"); err != nil || applied {
		t.Fatalf("journal of an unused key: %v %v", applied, err)
	}
	if held, _ := b.RowLockHeld(ctx, key); held {
		t.Fatal("still held after release")
	}
	if c, err := b.ContendRowLock(ctx, 2, 2*time.Second); err != nil || !c.Acquired || c.Waited > time.Second {
		t.Fatalf("contender delayed after release: %+v %v", c, err)
	}
	if again, _ := b.StartRowLockHold(ctx, RowLockRequest{Key: key, Rows: 2, Hold: 3 * time.Second}); again {
		t.Fatal("key reusable after release: stale retry would re-inject")
	}

	// Native bound: the hold ends by itself.
	key2 := key + "-ttl"
	if started, err := b.StartRowLockHold(ctx, RowLockRequest{Key: key2, Rows: 1, Hold: 500 * time.Millisecond}); err != nil || !started {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if held, _ := b.RowLockHeld(ctx, key2); held {
		t.Fatal("hold outlived its bound")
	}

	// A restarted controller (a fresh backend that owns no in-process hold)
	// still ends the hold, by session marker, and the ended hold frees rows.
	key3 := key + "-restart"
	if started, err := b.StartRowLockHold(ctx, RowLockRequest{Key: key3, Rows: 1, Hold: 5 * time.Second}); err != nil || !started {
		t.Fatal(err)
	}
	fresh, err := OpenPostgres(ctx, dsn, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if held, err := fresh.RowLockHeld(ctx, key3); err != nil || !held {
		t.Fatalf("fresh backend cannot see the hold: %v %v", held, err)
	}
	if ended, err := fresh.ReleaseRowLockHold(ctx, key3); err != nil || !ended {
		t.Fatalf("cross-process release: %v %v", ended, err)
	}
	time.Sleep(300 * time.Millisecond)
	if held, _ := fresh.RowLockHeld(ctx, key3); held {
		t.Fatal("hold survived cross-process release")
	}
	if c, err := fresh.ContendRowLock(ctx, 1, 2*time.Second); err != nil || !c.Acquired {
		t.Fatalf("rows still locked after cross-process release: %+v %v", c, err)
	}
}

func openTestPostgres(t *testing.T) (*PostgresBackend, context.Context) {
	t.Helper()

	dsn := os.Getenv("ARENA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("ARENA_TEST_POSTGRES_DSN not supplied")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)

	b, err := OpenPostgres(ctx, dsn, 6)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })

	return b, ctx
}

// TestContenderWaitsBehindHolderAndCompletesAfterRelease proves real,
// measurable blocking: the contender is granted only after the holder lets go.
func TestContenderWaitsBehindHolderAndCompletesAfterRelease(t *testing.T) {
	b, ctx := openTestPostgres(t)
	key := "wait-" + time.Now().Format("150405.000000000")

	if started, err := b.StartRowLockHold(ctx, RowLockRequest{Key: key, Rows: 1, Hold: 20 * time.Second}); err != nil || !started {
		t.Fatalf("hold: %v %v", started, err)
	}

	type outcome struct {
		c   RowLockContention
		err error
		at  time.Time
	}
	done := make(chan outcome, 1)
	begun := time.Now()
	go func() {
		c, err := b.ContendRowLock(ctx, 1, 10*time.Second)
		done <- outcome{c, err, time.Now()}
	}()

	// 1. Still blocked well after it started.
	select {
	case o := <-done:
		t.Fatalf("contender was not blocked by the holder: %+v %v", o.c, o.err)
	case <-time.After(1200 * time.Millisecond):
	}
	if held, _ := b.RowLockHeld(ctx, key); !held {
		t.Fatal("holder gone while contender waits")
	}

	// 3. Release lets it complete.
	releasedAt := time.Now()
	if ok, err := b.ReleaseRowLockHold(ctx, key); err != nil || !ok {
		t.Fatalf("release: %v %v", ok, err)
	}
	select {
	case o := <-done:
		if o.err != nil || !o.c.Acquired {
			t.Fatalf("contender did not complete after release: %+v %v", o.c, o.err)
		}
		// 2. Measurable wait: it spent at least the pre-release time waiting.
		if o.c.Waited < 1100*time.Millisecond {
			t.Fatalf("wait not measured: %v", o.c.Waited)
		}
		if o.at.Sub(releasedAt) > 3*time.Second || o.at.Sub(begun) < 1200*time.Millisecond {
			t.Fatalf("completion timing wrong: %v after release, %v after start", o.at.Sub(releasedAt), o.at.Sub(begun))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("contender still blocked after release")
	}
}

// TestContenderWaitIsBoundedAndCleansUp proves the wait ends without a
// release, on the server bound and on the caller's context, and that every
// connection and transaction goes back to the pool.
func TestContenderWaitIsBoundedAndCleansUp(t *testing.T) {
	b, ctx := openTestPostgres(t)
	key := "bound-" + time.Now().Format("150405.000000000")

	if started, err := b.StartRowLockHold(ctx, RowLockRequest{Key: key, Rows: 1, Hold: 30 * time.Second}); err != nil || !started {
		t.Fatalf("hold: %v %v", started, err)
	}
	defer func() { _, _ = b.ReleaseRowLockHold(ctx, key) }()

	// Server-side bound: gives up at about its lock_timeout, still blocked.
	start := time.Now()
	c, err := b.ContendRowLock(ctx, 1, 600*time.Millisecond)
	if err != nil || c.Acquired {
		t.Fatalf("bounded wait: %+v %v", c, err)
	}
	if el := time.Since(start); el < 500*time.Millisecond || el > 3*time.Second {
		t.Fatalf("wait not bounded near 600ms: %v", el)
	}

	// The caller's deadline wins over a long bound.
	short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	start = time.Now()
	c, err = b.ContendRowLock(short, 1, 20*time.Second)
	if !errors.Is(err, context.DeadlineExceeded) || c.Acquired {
		t.Fatalf("context deadline must bound the wait: %+v %v", c, err)
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("context did not bound the wait: %v", el)
	}

	// Cleanup: only the holder's connection remains acquired.
	time.Sleep(300 * time.Millisecond)
	if n := b.pool.Stat().AcquiredConns(); n != 1 {
		t.Fatalf("%d connections still acquired, want only the holder's", n)
	}
	if ok, err := b.ReleaseRowLockHold(ctx, key); err != nil || !ok {
		t.Fatal(err)
	}
	if n := b.pool.Stat().AcquiredConns(); n != 0 {
		t.Fatalf("%d connections leaked after release", n)
	}
	// Nothing was left waiting server-side.
	var waiting int
	if err := b.pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE NOT granted AND locktype = 'transactionid'`).Scan(&waiting); err != nil || waiting != 0 {
		t.Fatalf("ungranted locks left behind: %d %v", waiting, err)
	}
}

// TestContenderNeverDeadlocks: many contenders behind one holder all end by
// bound or completion; PostgreSQL never reports a deadlock (40P01).
func TestContenderNeverDeadlocks(t *testing.T) {
	b, ctx := openTestPostgres(t)
	key := "dl-" + time.Now().Format("150405.000000000")
	if started, err := b.StartRowLockHold(ctx, RowLockRequest{Key: key, Rows: 2, Hold: 5 * time.Second}); err != nil || !started {
		t.Fatal(err)
	}

	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func() {
			_, err := b.ContendRowLock(ctx, 2, 1500*time.Millisecond)
			errs <- err
		}()
	}
	for i := 0; i < 4; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("contender error (a deadlock would be 40P01): %v", err)
		}
	}
	_, _ = b.ReleaseRowLockHold(ctx, key)
}
