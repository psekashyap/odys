package datastore

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// This file is the narrow Postgres session capability for the deterministic
// held-lock experiment. It reuses the backend's existing pgx pool: no second
// pool, no second DSN, no second TLS/auth stack, and no generic arbitrary-SQL
// entry point. The whole surface is four methods:
//
//	StartRowLockHold   BEGIN; SELECT ... FOR UPDATE; hold (bounded); release
//	ReleaseRowLockHold end the hold early
//	RowLockHeld        is the hold for a key currently in place
//	RowLockJournal     was the key ever applied, and was it released early
//	ContendRowLock     contender: blocking FOR UPDATE on the same rows, bounded
//
// It is contention by one holder and blocking, bounded contenders. A
// contender holds no lock while it waits and nothing ever waits on a second
// lock while holding one, so it cannot deadlock.

const (
	rowLockAdvisoryClass = 4242
	minRowLockHold       = 100 * time.Millisecond
	maxRowLockHold       = 5 * time.Minute
	maxRowLockRows       = 100
	lockNotAvailable     = "55P03"
	idleSlack            = 2 * time.Second
)

var rowLockKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)

// RowLockRequest describes one bounded held lock.
type RowLockRequest struct {
	// Key is the single-use idempotency key.
	Key  string
	Rows int
	Hold time.Duration
}

func (r RowLockRequest) validate() error {
	if !rowLockKeyPattern.MatchString(r.Key) {
		return fmt.Errorf("row lock key is invalid")
	}
	if r.Rows < 1 || r.Rows > maxRowLockRows {
		return fmt.Errorf("row lock rows must be in 1..%d", maxRowLockRows)
	}
	if r.Hold < minRowLockHold || r.Hold > maxRowLockHold {
		return fmt.Errorf("row lock hold must be in %s..%s", minRowLockHold, maxRowLockHold)
	}

	return nil
}

// rowLockHolds tracks in-process holders of one backend.
type rowLockHolds struct {
	mu   sync.Mutex
	stop map[string]chan struct{}
	done map[string]chan struct{}
}

var holdRegistry sync.Map // *PostgresBackend -> *rowLockHolds

func (b *PostgresBackend) holds() *rowLockHolds {
	v, _ := holdRegistry.LoadOrStore(b, &rowLockHolds{stop: map[string]chan struct{}{}, done: map[string]chan struct{}{}})

	return v.(*rowLockHolds)
}

// StartRowLockHold starts the held lock for a key exactly once. It returns
// started=false when the key was already used, including after the hold
// ended, so a stale retry can never hold a second lock.
func (b *PostgresBackend) StartRowLockHold(ctx context.Context, req RowLockRequest) (bool, error) {
	if err := req.validate(); err != nil {
		return false, err
	}

	if _, err := b.pool.Exec(ctx,
		`CREATE TABLE IF NOT EXISTS arena_hold_journal (
			key TEXT PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			released BOOLEAN NOT NULL DEFAULT false
		)`); err != nil {
		return false, fmt.Errorf("prepare hold journal: %w", err)
	}

	tag, err := b.pool.Exec(ctx, `INSERT INTO arena_hold_journal (key) VALUES ($1) ON CONFLICT (key) DO NOTHING`, req.Key)
	if err != nil {
		return false, fmt.Errorf("record hold key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}

	fail := func(err error) (bool, error) {
		// Nothing was held: free the key so the caller may retry.
		_, _ = b.pool.Exec(context.Background(), `DELETE FROM arena_hold_journal WHERE key = $1`, req.Key)

		return false, err
	}

	var have int
	if err := b.pool.QueryRow(ctx, `SELECT count(*) FROM arena_events`).Scan(&have); err != nil {
		return fail(fmt.Errorf("count lockable rows: %w", err))
	}
	if have < req.Rows {
		if err := b.Insert(ctx, req.Rows-have); err != nil {
			return fail(err)
		}
	}

	// A dedicated connection from the existing pool holds the transaction.
	conn, err := b.pool.Acquire(ctx)
	if err != nil {
		return fail(fmt.Errorf("acquire lock session: %w", err))
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		conn.Release()

		return fail(fmt.Errorf("begin lock transaction: %w", err))
	}
	release := func() {
		_ = tx.Rollback(context.Background())
		conn.Release()
	}

	// Target-native bound: PostgreSQL itself ends this idle transaction, and
	// with it the lock, once the hold has elapsed, with or without this process.
	idle := (req.Hold + idleSlack).Milliseconds()
	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL idle_in_transaction_session_timeout = %d", idle)); err != nil {
		release()

		return fail(fmt.Errorf("bound lock session: %w", err))
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2))`, rowLockAdvisoryClass, req.Key); err != nil {
		release()

		return fail(fmt.Errorf("mark lock session: %w", err))
	}
	rows, err := tx.Query(ctx, `SELECT id FROM arena_events ORDER BY id LIMIT $1 FOR UPDATE`, req.Rows)
	if err != nil {
		release()

		return fail(fmt.Errorf("lock rows: %w", err))
	}
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		release()

		return fail(fmt.Errorf("lock rows: %w", err))
	}
	rows.Close()

	h := b.holds()
	stop, done := make(chan struct{}), make(chan struct{})
	h.mu.Lock()
	h.stop[req.Key], h.done[req.Key] = stop, done
	h.mu.Unlock()

	go func() {
		defer close(done)
		timer := time.NewTimer(req.Hold)
		defer timer.Stop()

		select {
		case <-timer.C:
		case <-stop:
		}
		release()

		h.mu.Lock()
		delete(h.stop, req.Key)
		delete(h.done, req.Key)
		h.mu.Unlock()
	}()

	return true, nil
}

// ReleaseRowLockHold ends a hold early. A hold owned by this process is
// released directly; a hold whose owner is gone (for example a restarted
// controller) is ended by terminating exactly the session that carries that
// key's marker. Releasing an absent hold is a safe no-op.
func (b *PostgresBackend) ReleaseRowLockHold(ctx context.Context, key string) (bool, error) {
	if !rowLockKeyPattern.MatchString(key) {
		return false, fmt.Errorf("row lock key is invalid")
	}

	h := b.holds()
	h.mu.Lock()
	stop, done := h.stop[key], h.done[key]
	h.mu.Unlock()
	if stop != nil {
		select {
		case <-stop:
		default:
			close(stop)
		}
		select {
		case <-done:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		b.markReleased(key)

		return true, nil
	}

	var ended bool
	err := b.pool.QueryRow(ctx,
		`SELECT COALESCE(bool_or(pg_terminate_backend(pid)), false)
		   FROM pg_locks
		  WHERE locktype = 'advisory' AND granted AND objsubid = 2
		    AND classid::bigint = $1 AND objid::bigint = (hashtext($2)::bigint & 4294967295)
		    AND pid <> pg_backend_pid()`,
		rowLockAdvisoryClass, key).Scan(&ended)
	if err != nil {
		return false, fmt.Errorf("end lock session: %w", err)
	}
	if ended {
		b.markReleased(key)
	}

	return ended, nil
}

func (b *PostgresBackend) markReleased(key string) {
	_, _ = b.pool.Exec(context.Background(), `UPDATE arena_hold_journal SET released = true WHERE key = $1`, key)
}

// RowLockJournal reports whether key was ever applied and whether the hold
// was ended early by a release rather than by its own bound.
func (b *PostgresBackend) RowLockJournal(ctx context.Context, key string) (applied, released bool, err error) {
	if !rowLockKeyPattern.MatchString(key) {
		return false, false, fmt.Errorf("row lock key is invalid")
	}

	var exists bool
	if err := b.pool.QueryRow(ctx, `SELECT to_regclass('arena_hold_journal') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return false, false, err
	}

	err = b.pool.QueryRow(ctx, `SELECT released FROM arena_hold_journal WHERE key = $1`, key).Scan(&released)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("read hold journal: %w", err)
	}

	return true, released, nil
}

// RowLockHeld reports whether the hold for key is currently in place, as the
// database sees it.
func (b *PostgresBackend) RowLockHeld(ctx context.Context, key string) (bool, error) {
	if !rowLockKeyPattern.MatchString(key) {
		return false, fmt.Errorf("row lock key is invalid")
	}

	tx, err := b.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin probe: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var got bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1, hashtext($2))`, rowLockAdvisoryClass, key).Scan(&got); err != nil {
		return false, fmt.Errorf("probe hold: %w", err)
	}

	return !got, nil
}

// RowLockContention is what one contender observed.
type RowLockContention struct {
	// Waited is how long the contender's lock request took to be granted or
	// to give up. A contender behind a held lock genuinely waits; one with
	// nothing in its way is granted at once.
	Waited time.Duration
	// Acquired is true if the lock was granted within the bound.
	Acquired bool
}

const (
	minContendWait = 50 * time.Millisecond
	maxContendWait = 30 * time.Second
	contendSlack   = 500 * time.Millisecond
)

// ContendRowLock is the contender. In a fresh transaction on a pooled
// connection it requests the SAME leading rows the holder locks, with a plain
// blocking FOR UPDATE (no NOWAIT, no SKIP LOCKED), so behind a held lock it
// really waits. The wait is bounded twice: by lock_timeout on the server and
// by ctx on the client (the caller's own deadline always wins). It takes no
// other lock before or while waiting, so it cannot take part in a deadlock
// cycle, and its transaction and connection are always released.
func (b *PostgresBackend) ContendRowLock(ctx context.Context, rows int, maxWait time.Duration) (RowLockContention, error) {
	if rows < 1 || rows > maxRowLockRows {
		return RowLockContention{}, fmt.Errorf("row lock rows must be in 1..%d", maxRowLockRows)
	}
	if maxWait < minContendWait || maxWait > maxContendWait {
		return RowLockContention{}, fmt.Errorf("contender wait must be in %s..%s", minContendWait, maxContendWait)
	}

	// Client-side backstop just beyond the server-side bound.
	waitCtx, cancel := context.WithTimeout(ctx, maxWait+contendSlack)
	defer cancel()

	tx, err := b.pool.Begin(waitCtx)
	if err != nil {
		return RowLockContention{}, fmt.Errorf("begin contender: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	if _, err := tx.Exec(waitCtx, fmt.Sprintf("SET LOCAL lock_timeout = %d", maxWait.Milliseconds())); err != nil {
		return RowLockContention{}, fmt.Errorf("bound contender: %w", err)
	}

	started := time.Now()
	_, err = tx.Exec(waitCtx, `SELECT id FROM arena_events ORDER BY id LIMIT $1 FOR UPDATE`, rows)
	waited := time.Since(started)

	if err == nil {
		return RowLockContention{Waited: waited, Acquired: true}, nil
	}

	var pgErr *pgconn.PgError
	switch {
	case ctx.Err() != nil:
		// The caller's deadline or cancellation ended the wait.
		return RowLockContention{Waited: waited}, ctx.Err()
	case errors.As(err, &pgErr) && pgErr.Code == lockNotAvailable, errors.Is(waitCtx.Err(), context.DeadlineExceeded):
		// Still blocked when the bound expired.
		return RowLockContention{Waited: waited}, nil
	}

	return RowLockContention{}, fmt.Errorf("contender lock: %w", err)
}
