package datastore

import (
	"context"
	"time"
)

// GateALockScope observes ALL actuator marker sessions in this database, not
// just the current key, and confirms the row the application UPDATE exercises.
// It creates no schema, row, journal entry or lasting lock.
func (b *PostgresBackend) GateALockScope(ctx context.Context) (active int, rowPresent bool, lastApplied time.Time, err error) {
	err = b.pool.QueryRow(ctx, `SELECT count(DISTINCT pid) FROM pg_locks WHERE locktype='advisory' AND granted AND objsubid=2 AND classid::bigint=4242 AND database=(SELECT oid FROM pg_database WHERE datname=current_database())`).Scan(&active)
	if err != nil {
		return
	}
	rowPresent, err = b.ContentionRowPresent(ctx)
	if err != nil {
		return
	}
	var exists bool
	err = b.pool.QueryRow(ctx, `SELECT to_regclass('arena_hold_journal') IS NOT NULL`).Scan(&exists)
	if err != nil || !exists {
		return
	}
	var latest *time.Time
	err = b.pool.QueryRow(ctx, `SELECT max(applied_at) FROM arena_hold_journal`).Scan(&latest)
	if latest != nil {
		lastApplied = *latest
	}
	return
}
