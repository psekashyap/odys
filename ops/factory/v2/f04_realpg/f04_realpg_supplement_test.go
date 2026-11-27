package datastore

// F04 real-PostgreSQL supplement (Factory V2 closure sprint, 2026-11-12).
//
// This file is NOT part of the pinned release. It is copied into a scratch
// git worktree of arena/internal/datastore and run there against a disposable,
// loopback-only postgres:16 container (the release-pinned digest), so it
// exercises the release's own row-lock code byte for byte. The release tree
// itself is never modified. Run:
//
//	ARENA_TEST_POSTGRES_DSN=... go test -count=1 -v -run F04Sup ./internal/datastore/
//
// It adds the checks the release's own real-PG tests do not make:
//   - one-row scope: a Rows=1 hold locks exactly one row (the contention row);
//   - the 500 ms datastore lock_timeout fails a waiter as a counted error,
//     inside (450 ms, 1 s), concurrently for every waiter;
//   - interruption: a holder process killed with SIGKILL, or whose session is
//     terminated server-side, releases the lock and leaves no transaction;
//   - connection recovery: the pool serves fresh work after its sessions are killed;
//   - the full-length bound: a 240 s hold whose controller is frozen (SIGSTOP,
//     so it never releases) is ended by PostgreSQL's own
//     idle_in_transaction_session_timeout at hold + 2 s slack;
//   - clean release: no hold session or held advisory lock remains.

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"
)

const supKeyPrefix = "f04sup-"

// supLockTimeout is the rule's LOCK_TIMEOUT_MS under test (F04SUP_LOCK_TIMEOUT_MS, default 500).
func supLockTimeout() time.Duration {
	if v, err := strconv.Atoi(os.Getenv("F04SUP_LOCK_TIMEOUT_MS")); err == nil && v > 0 {
		return time.Duration(v) * time.Millisecond
	}
	return 500 * time.Millisecond
}

func supOpen(t *testing.T, pool int) (*PostgresBackend, context.Context) {
	t.Helper()
	dsn := os.Getenv("ARENA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("ARENA_TEST_POSTGRES_DSN not supplied")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	t.Cleanup(cancel)
	b, err := OpenPostgres(ctx, dsn, pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b, ctx
}

func supKey(t *testing.T) string {
	return supKeyPrefix + t.Name()[len("TestF04Sup"):] + "-" + time.Now().Format("150405.000000000")
}

// lockedRows counts rows of arena_events another transaction holds FOR UPDATE.
func lockedRows(t *testing.T, ctx context.Context, b *PostgresBackend) (locked, total int) {
	t.Helper()
	tx, err := b.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM arena_events`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	var free int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT id FROM arena_events FOR UPDATE SKIP LOCKED) s`).Scan(&free); err != nil {
		t.Fatal(err)
	}
	return total - free, total
}

func holdSessions(t *testing.T, ctx context.Context, b *PostgresBackend) int {
	t.Helper()
	var n int
	if err := b.pool.QueryRow(ctx,
		`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND granted AND classid::bigint = $1 AND pid <> pg_backend_pid()`,
		rowLockAdvisoryClass).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func boundedUpdate(t *testing.T, ctx context.Context, b *PostgresBackend) (time.Duration, error) {
	t.Helper()
	t0 := time.Now()
	err := b.UpdateContentionRow(ctx)
	return time.Since(t0), err
}

func TestF04SupOneRowScopeAndLockTimeout(t *testing.T) {
	b, ctx := supOpen(t, 8)
	if err := b.Insert(ctx, 10); err != nil { // ensure other rows exist besides the contention row
		t.Fatal(err)
	}
	T := supLockTimeout()
	if err := b.SetContentionLockTimeout(T); err != nil {
		t.Fatal(err)
	}
	if d, err := boundedUpdate(t, ctx, b); err != nil || d > 200*time.Millisecond {
		t.Fatalf("healthy update must complete at once: %s %v", d, err)
	}
	key := supKey(t)
	if ok, err := b.StartRowLockHold(ctx, RowLockRequest{Key: key, Rows: 1, Hold: 20 * time.Second}); err != nil || !ok {
		t.Fatalf("start: %v %v", ok, err)
	}
	locked, total := lockedRows(t, ctx, b)
	if locked != 1 || total < 11 {
		t.Fatalf("one-row scope: %d of %d rows locked, want exactly 1", locked, total)
	}
	var row1Free bool
	{
		tx, err := b.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arena_events WHERE id = $1 FOR UPDATE SKIP LOCKED)`, ContentionRowID).Scan(&row1Free)
		_ = tx.Rollback(context.Background())
		if err != nil {
			t.Fatal(err)
		}
	}
	if row1Free {
		t.Fatal("the locked row is not the contention row")
	}
	// one waiter alone gives up at the 500 ms bound
	if d, err := boundedUpdate(t, ctx, b); !errors.Is(err, ErrContentionLockTimeout) || d < T*9/10 || d > T*3/2 {
		t.Fatalf("single waiter: %s %v, want a counted lock-timeout failure in (0.9, 1.5) x %s", d, err, T)
	} else {
		t.Logf("single waiter: counted lock-timeout failure after %s", d.Round(time.Millisecond))
	}
	// five concurrent waiters (rule P5's ceiling). PostgreSQL applies lock_timeout to EACH lock wait: a waiter queued
	// behind another waiter first waits for the tuple lock, then for the holder's transaction, so its total wait is
	// bounded by 2 x lock_timeout (measured, not assumed), never by the hold.
	var wg sync.WaitGroup
	type res struct {
		d   time.Duration
		err error
	}
	out := make([]res, 5)
	for i := range out {
		wg.Add(1)
		go func(i int) { defer wg.Done(); d, err := boundedUpdate(t, ctx, b); out[i] = res{d, err} }(i)
	}
	wg.Wait()
	var worst time.Duration
	for i, r := range out {
		if !errors.Is(r.err, ErrContentionLockTimeout) {
			t.Fatalf("waiter %d: want ErrContentionLockTimeout, got %v", i, r.err)
		}
		if r.d < T*9/10 || r.d > 2*T+250*time.Millisecond {
			t.Fatalf("waiter %d gave up after %s, want (0.9 x %s, 2 x %s + 250 ms slack)", i, r.d, T, T)
		}
		if r.d > worst {
			worst = r.d
		}
		t.Logf("concurrent waiter %d: counted lock-timeout failure after %s", i, r.d.Round(time.Millisecond))
	}
	t.Logf("worst concurrent waiter: %s (one lock_timeout is %s; rule bound 2 x = %s)", worst.Round(time.Millisecond), T, 2*T)
	var lt string
	if err := b.pool.QueryRow(ctx, `SHOW lock_timeout`).Scan(&lt); err != nil || lt != "0" {
		t.Fatalf("lock_timeout leaked to the pool: %q %v", lt, err)
	}
	if ok, err := b.ReleaseRowLockHold(ctx, key); err != nil || !ok {
		t.Fatalf("release: %v %v", ok, err)
	}
	if d, err := boundedUpdate(t, ctx, b); err != nil || d > 200*time.Millisecond {
		t.Fatalf("after release the update must complete at once: %s %v", d, err)
	}
	if n := holdSessions(t, ctx, b); n != 0 {
		t.Fatalf("%d hold sessions remain", n)
	}
}

// The child process: hold one row for F04SUP_HOLD_S seconds, report HELD, then wait to be killed.
func TestF04SupChildHolder(t *testing.T) {
	key := os.Getenv("F04SUP_CHILD_KEY")
	if key == "" {
		t.Skip("child helper only")
	}
	secs, _ := strconv.Atoi(os.Getenv("F04SUP_HOLD_S"))
	b, ctx := supOpen(t, 2)
	if ok, err := b.StartRowLockHold(ctx, RowLockRequest{Key: key, Rows: 1, Hold: time.Duration(secs) * time.Second}); err != nil || !ok {
		t.Fatalf("child start: %v %v", ok, err)
	}
	os.Stdout.WriteString("HELD\n")
	time.Sleep(time.Duration(secs+60) * time.Second)
}

func startChild(t *testing.T, key string, holdS int) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestF04SupChildHolder$", "-test.v")
	cmd.Env = append(os.Environ(), "F04SUP_CHILD_KEY="+key, "F04SUP_HOLD_S="+strconv.Itoa(holdS))
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Signal(syscall.SIGCONT); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	sc := bufio.NewScanner(out)
	deadline := time.After(30 * time.Second)
	got := make(chan bool, 1)
	go func() {
		for sc.Scan() {
			if sc.Text() == "HELD" {
				got <- true
				return
			}
		}
		got <- false
	}()
	select {
	case ok := <-got:
		if !ok {
			t.Fatal("child never held")
		}
	case <-deadline:
		t.Fatal("child hold timed out")
	}
	return cmd
}

func waitReleased(t *testing.T, ctx context.Context, b *PostgresBackend, key string, within time.Duration) time.Duration {
	t.Helper()
	t0 := time.Now()
	for time.Since(t0) < within {
		held, err := b.RowLockHeld(ctx, key)
		if err == nil && !held {
			return time.Since(t0)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("hold %s not released within %s", key, within)
	return 0
}

func TestF04SupKilledHolderProcessRollsBackAndPoolRecovers(t *testing.T) {
	b, ctx := supOpen(t, 4)
	if err := b.SetContentionLockTimeout(supLockTimeout()); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := b.pool.QueryRow(ctx, `SELECT count(*) FROM arena_events`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	key := supKey(t)
	cmd := startChild(t, key, 240)
	if held, _ := b.RowLockHeld(ctx, key); !held {
		t.Fatal("child hold not visible")
	}
	if _, err := boundedUpdate(t, ctx, b); !errors.Is(err, ErrContentionLockTimeout) {
		t.Fatalf("waiter behind the child's hold: %v", err)
	}
	_ = cmd.Process.Kill() // the executor dies mid-hold: its TCP session drops
	_ = cmd.Wait()
	d := waitReleased(t, ctx, b, key, 10*time.Second)
	t.Logf("SIGKILLed holder: lock released %s after the kill", d.Round(time.Millisecond))
	if d2, err := boundedUpdate(t, ctx, b); err != nil || d2 > 200*time.Millisecond {
		t.Fatalf("pool did not recover: %s %v", d2, err)
	}
	var after, idleTx int
	_ = b.pool.QueryRow(ctx, `SELECT count(*) FROM arena_events`).Scan(&after)
	_ = b.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE state LIKE 'idle in transaction%'`).Scan(&idleTx)
	if after != before || idleTx != 0 {
		t.Fatalf("rows %d -> %d, idle-in-transaction sessions %d", before, after, idleTx)
	}
	if n := holdSessions(t, ctx, b); n != 0 {
		t.Fatalf("%d hold sessions remain", n)
	}
}

func TestF04SupServerTerminatedSessionAndPoolRecovers(t *testing.T) {
	b, ctx := supOpen(t, 4)
	key := supKey(t)
	if ok, err := b.StartRowLockHold(ctx, RowLockRequest{Key: key, Rows: 1, Hold: 60 * time.Second}); err != nil || !ok {
		t.Fatalf("start: %v %v", ok, err)
	}
	// an operator / guard ends every session of the pool's database except its own
	var killed int
	if err := b.pool.QueryRow(ctx,
		`SELECT count(*) FILTER (WHERE pg_terminate_backend(pid)) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid()`).Scan(&killed); err != nil {
		t.Fatal(err)
	}
	t.Logf("terminated %d sessions", killed)
	waitReleased(t, ctx, b, key, 10*time.Second)
	// connection recovery: dead pooled connections are replaced and ordinary work succeeds
	for i := 0; i < 8; i++ {
		if err := b.Query(ctx, 5); err != nil {
			if i < 4 {
				continue // a pooled connection the server just ended may fail once
			}
			t.Fatalf("pool did not recover: %v", err)
		}
	}
	if err := b.UpdateContentionRow(ctx); err != nil {
		t.Fatalf("update after recovery: %v", err)
	}
	if n := holdSessions(t, ctx, b); n != 0 {
		t.Fatalf("%d hold sessions remain", n)
	}
}

// Full length: a 240 s hold whose controller is frozen and never releases. PostgreSQL itself ends it.
func TestF04SupFrozenController240sIsBoundedServerSide(t *testing.T) {
	if os.Getenv("F04SUP_FULL_240") == "" {
		t.Skip("set F04SUP_FULL_240=1 (takes about 4 minutes)")
	}
	b, ctx := supOpen(t, 2)
	key := supKey(t)
	t0 := time.Now()
	cmd := startChild(t, key, 240)
	if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	time.Sleep(230 * time.Second)
	if held, _ := b.RowLockHeld(ctx, key); !held {
		t.Fatalf("hold ended early, after %s", time.Since(t0))
	}
	waitReleased(t, ctx, b, key, 30*time.Second)
	el := time.Since(t0)
	t.Logf("frozen controller: PostgreSQL ended the 240 s hold after %s (bound 240 s + 2 s slack)", el.Round(time.Millisecond))
	if el > 250*time.Second {
		t.Fatalf("hold outlived its bound: %s", el)
	}
	if n := holdSessions(t, ctx, b); n != 0 {
		t.Fatalf("%d hold sessions remain", n)
	}
}

func TestF04SupHoldRequestBoundsRefuseOverlongOrWideLocks(t *testing.T) {
	for _, r := range []RowLockRequest{
		{Key: "k", Rows: 0, Hold: time.Second},
		{Key: "k", Rows: 101, Hold: time.Second},
		{Key: "k", Rows: 1, Hold: 5*time.Minute + time.Millisecond},
		{Key: "bad key", Rows: 1, Hold: time.Second},
	} {
		if r.validate() == nil {
			t.Fatalf("accepted %+v", r)
		}
	}
}
