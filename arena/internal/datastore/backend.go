package datastore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/redis/go-redis/v9"
)

type Backend interface {
	Kind() string
	Identity() string

	Query(context.Context, int) error
	Insert(context.Context, int) error

	Get(context.Context, string) (bool, error)
	Set(context.Context, string, []byte) error

	Close() error
}

// ContentionUpdater is the optional capability behind the "update" datastore
// operation: one short, autocommitted UPDATE of the datastore's contention
// row. Only the PostgreSQL backend has it.
type ContentionUpdater interface {
	UpdateContentionRow(context.Context) error
}

// SizedGetBackend is an optional capability for backends that can
// return the exact number of payload bytes consumed by a successful Get.
//
// Backend intentionally remains unchanged so providers without object-size
// semantics and existing test doubles acquire no new obligation.
type SizedGetBackend interface {
	GetWithSize(
		context.Context,
		string,
	) (
		found bool,
		sizeBytes int64,
		err error,
	)
}

type PostgresBackend struct {
	pool     *pgxpool.Pool
	identity string
	// lockTimeout, when > 0, bounds the contention-row UPDATE's lock wait
	// (config datastores[*].lock_timeout_ms). 0 is OFF: today's statement.
	lockTimeout time.Duration
}

// ErrContentionLockTimeout marks an "update" that gave up waiting for the
// contention row's lock at the configured lock_timeout (SQLSTATE 55P03). It
// is an ordinary datastore error: the request fails like any other datastore
// failure, and nothing retries it inside the backend.
var ErrContentionLockTimeout = errors.New("contention row lock timeout")

// SetContentionLockTimeout sets the bounded wait of UpdateContentionRow
// (0 = OFF). It must be called during runtime construction, before any
// update runs; it never affects Query, Insert or the fault tooling.
func (b *PostgresBackend) SetContentionLockTimeout(d time.Duration) error {
	if d < 0 || d > time.Duration(config.MaxDatastoreLockTimeoutMs)*time.Millisecond {
		return fmt.Errorf("contention lock timeout %s out of range", d)
	}
	if d%time.Millisecond != 0 {
		return fmt.Errorf("contention lock timeout %s is not whole milliseconds", d)
	}
	b.lockTimeout = d

	return nil
}

// ContentionLockTimeout reports the configured bounded wait (0 = OFF).
func (b *PostgresBackend) ContentionLockTimeout() time.Duration {
	return b.lockTimeout
}

func OpenPostgres(
	ctx context.Context,
	dsn string,
	poolSize int,
) (*PostgresBackend, error) {
	backend, err := openPostgresPool(ctx, dsn, poolSize)
	if err != nil {
		return nil, err
	}

	if err := backend.prepareSchema(ctx); err != nil {
		backend.pool.Close()
		return nil, err
	}

	return backend, nil
}

// AttachPostgres opens a pool to an existing Arena datastore WITHOUT
// preparing anything: no table is created and no row is seeded. It is for
// experiment tooling that must observe the world's datastore as the world
// initialized it, so that a missing contention row is detected
// (ContentionRowPresent) rather than silently re-created.
func AttachPostgres(ctx context.Context, dsn string, poolSize int) (*PostgresBackend, error) {
	return openPostgresPool(ctx, dsn, poolSize)
}

// openPostgresPool is the one pool constructor of the PostgreSQL backend.
func openPostgresPool(ctx context.Context, dsn string, poolSize int) (*PostgresBackend, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, fmt.Errorf("postgres DSN is empty")
	}
	if poolSize <= 0 {
		return nil, fmt.Errorf("postgres pool size must be > 0")
	}

	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse postgres DSN: %w", err)
	}

	poolCfg.MaxConns = int32(poolSize)

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("open postgres pool: %w", err)
	}

	backend := &PostgresBackend{
		pool:     pool,
		identity: poolCfg.ConnConfig.Host + ":" + fmt.Sprint(poolCfg.ConnConfig.Port),
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	return backend, nil
}

// ContentionRowID is the stable contention row of every Arena PostgreSQL
// datastore. It is the lowest arena_events id, so it is always the first row
// the F-PG-LOCK-CONTENTION hold locks (SELECT id FROM arena_events ORDER BY
// id LIMIT n FOR UPDATE), and it is the row the ordinary "update" workload
// operation updates. It is world fixture data, not a secret and not truth.
const ContentionRowID int64 = 1

// contentionRowPayload marks the seeded row.
const contentionRowPayload = "arena-contention-row"

// schemaAdvisoryClass serializes schema preparation across every process
// that opens the same datastore (every arena-node using it, and the fault
// tooling), so the contention row is seeded exactly once and before any
// sequence-assigned insert can take its id.
const schemaAdvisoryClass = 4243

// prepareSchema creates the arena table and seeds the contention row, under
// one transaction-scoped advisory lock. The row is inserted with its explicit
// id, and the id sequence is advanced past it only if it has never been used:
// once any process has prepared the schema the sequence is already past it,
// so a later preparer never moves the sequence and can never make a
// concurrent insert collide.
func (b *PostgresBackend) prepareSchema(ctx context.Context) error {
	tx, err := b.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("prepare arena postgres table: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	for _, stmt := range []string{
		fmt.Sprintf(`SELECT pg_advisory_xact_lock(%d, 0)`, schemaAdvisoryClass),
		`CREATE TABLE IF NOT EXISTS arena_events (
			id BIGSERIAL PRIMARY KEY,
			payload TEXT NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`,
		`INSERT INTO arena_events (id, payload) VALUES (1, '` + contentionRowPayload + `') ON CONFLICT (id) DO NOTHING`,
		`SELECT setval('arena_events_id_seq', 1, true) FROM arena_events_id_seq WHERE NOT is_called`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("prepare arena postgres table: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("prepare arena postgres table: %w", err)
	}

	return nil
}

// UpdateContentionRow is the ordinary "update" workload operation: one short
// autocommitted UPDATE of the contention row. It holds the row lock only for
// the statement, so healthy it completes at once; behind a held FOR UPDATE on
// that row it genuinely waits until the holder releases.
//
// With a configured lock timeout (> 0) the same UPDATE runs in its own short
// transaction under SET LOCAL lock_timeout, so the setting never outlives the
// statement or leaks to another use of the pooled connection. A wait that
// reaches the timeout fails with ErrContentionLockTimeout (wrapping the
// server's 55P03 error); it is not retried here.
func (b *PostgresBackend) UpdateContentionRow(ctx context.Context) error {
	if b.lockTimeout <= 0 {
		tag, err := b.pool.Exec(ctx, contentionUpdateSQL, ContentionRowID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("the contention row is absent")
		}

		return nil
	}

	return b.updateContentionRowBounded(ctx)
}

// contentionUpdateSQL is the one contention-row UPDATE text, identical with
// the lock timeout ON or OFF (a lock-wait sampler matches it exactly).
const contentionUpdateSQL = `UPDATE arena_events SET payload = payload WHERE id = $1`

func (b *PostgresBackend) updateContentionRowBounded(ctx context.Context) error {
	tx, err := b.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	if _, err := tx.Exec(ctx, lockTimeoutStatement(b.lockTimeout)); err != nil {
		return err
	}

	tag, err := tx.Exec(ctx, contentionUpdateSQL, ContentionRowID)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == lockNotAvailable {
			return fmt.Errorf("%w after %s: %w", ErrContentionLockTimeout, b.lockTimeout, err)
		}

		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("the contention row is absent")
	}

	return tx.Commit(ctx)
}

// lockTimeoutStatement is the transaction-scoped bound (whole milliseconds,
// validated > 0 by SetContentionLockTimeout).
func lockTimeoutStatement(d time.Duration) string {
	return fmt.Sprintf("SET LOCAL lock_timeout = %d", d.Milliseconds())
}

// ContentionRowPresent reports, read-only, whether the world seeded its
// contention row.
func (b *PostgresBackend) ContentionRowPresent(ctx context.Context) (bool, error) {
	var table bool
	if err := b.pool.QueryRow(ctx, `SELECT to_regclass('arena_events') IS NOT NULL`).Scan(&table); err != nil || !table {
		return false, err
	}

	var present bool
	err := b.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arena_events WHERE id = $1)`, ContentionRowID).Scan(&present)

	return present, err
}

func (b *PostgresBackend) Kind() string {
	return "postgres"
}

func (b *PostgresBackend) Identity() string {
	return b.identity
}

func (b *PostgresBackend) Query(ctx context.Context, rows int) error {
	if rows < 1 {
		rows = 1
	}

	result, err := b.pool.Query(
		ctx,
		`SELECT generate_series(1, $1)`,
		rows,
	)
	if err != nil {
		return err
	}
	defer result.Close()

	for result.Next() {
		var value int
		if err := result.Scan(&value); err != nil {
			return err
		}
	}

	return result.Err()
}

func (b *PostgresBackend) Insert(ctx context.Context, rows int) error {
	if rows < 1 {
		rows = 1
	}

	_, err := b.pool.Exec(
		ctx,
		`INSERT INTO arena_events(payload)
		 SELECT 'arena'
		 FROM generate_series(1, $1)`,
		rows,
	)

	return err
}

func (b *PostgresBackend) Get(
	context.Context,
	string,
) (bool, error) {
	return false, fmt.Errorf("get is unsupported by postgres backend")
}

func (b *PostgresBackend) Set(
	context.Context,
	string,
	[]byte,
) error {
	return fmt.Errorf("set is unsupported by postgres backend")
}

func (b *PostgresBackend) Close() error {
	if b != nil && b.pool != nil {
		b.pool.Close()
	}
	return nil
}

type RedisBackend struct {
	client   *redis.Client
	identity string
}

func OpenRedis(
	ctx context.Context,
	addr string,
	poolSize int,
) (*RedisBackend, error) {
	if strings.TrimSpace(addr) == "" {
		return nil, fmt.Errorf("redis address is empty")
	}
	if poolSize <= 0 {
		return nil, fmt.Errorf("redis pool size must be > 0")
	}

	client := redis.NewClient(&redis.Options{
		Addr:     addr,
		PoolSize: poolSize,
	})

	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("ping redis: %w", err)
	}

	// Stable key used only to make configured hit_ratio testable even when a
	// workload has GET operations before any SET operations.
	if err := client.Set(
		ctx,
		"arena:seed:hit",
		[]byte("1"),
		0,
	).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("prepare redis hit key: %w", err)
	}

	return &RedisBackend{
		client:   client,
		identity: addr,
	}, nil
}

func (b *RedisBackend) Kind() string {
	return "redis"
}

func (b *RedisBackend) Identity() string {
	return b.identity
}

func (b *RedisBackend) Query(
	context.Context,
	int,
) error {
	return fmt.Errorf("query is unsupported by redis backend")
}

func (b *RedisBackend) Insert(
	context.Context,
	int,
) error {
	return fmt.Errorf("insert is unsupported by redis backend")
}

func (b *RedisBackend) Get(
	ctx context.Context,
	key string,
) (bool, error) {
	_, err := b.client.Get(ctx, key).Result()

	switch err {
	case nil:
		return true, nil
	case redis.Nil:
		return false, nil
	default:
		return false, err
	}
}

func (b *RedisBackend) Set(
	ctx context.Context,
	key string,
	value []byte,
) error {
	return b.client.Set(ctx, key, value, 0).Err()
}

func (b *RedisBackend) Close() error {
	if b == nil || b.client == nil {
		return nil
	}
	return b.client.Close()
}

func OpenConfiguredBackends(
	ctx context.Context,
	cfg config.Config,
) (map[string]Backend, error) {
	backends := make(map[string]Backend, len(cfg.Datastores))

	closeOpened := func() {
		for _, backend := range backends {
			_ = backend.Close()
		}
	}

	for ref, ds := range cfg.Datastores {
		var (
			backend Backend
			err     error
		)

		switch ds.Kind {
		case "postgres":
			dsn := os.Getenv(ds.DSNEnv)
			if strings.TrimSpace(dsn) == "" {
				closeOpened()
				return nil, fmt.Errorf(
					"datastore %q environment %q is empty",
					ref,
					ds.DSNEnv,
				)
			}

			var pg *PostgresBackend
			pg, err = OpenPostgres(ctx, dsn, ds.Pool)
			if err == nil {
				if err = pg.SetContentionLockTimeout(time.Duration(ds.LockTimeoutMs) * time.Millisecond); err != nil {
					_ = pg.Close()
				} else {
					backend = pg
				}
			}

		case "redis":
			addr := os.Getenv(ds.AddrEnv)
			if strings.TrimSpace(addr) == "" {
				closeOpened()
				return nil, fmt.Errorf(
					"datastore %q environment %q is empty",
					ref,
					ds.AddrEnv,
				)
			}

			backend, err = OpenRedis(ctx, addr, ds.Pool)

		case "minio":
			addr := os.Getenv(ds.AddrEnv)
			if strings.TrimSpace(addr) == "" {
				closeOpened()
				return nil, fmt.Errorf(
					"datastore %q environment %q is empty",
					ref,
					ds.AddrEnv,
				)
			}

			accessKey := os.Getenv(
				ds.AccessKeyEnv,
			)
			if strings.TrimSpace(accessKey) == "" {
				closeOpened()
				return nil, fmt.Errorf(
					"datastore %q environment %q is empty",
					ref,
					ds.AccessKeyEnv,
				)
			}

			secretKey := os.Getenv(
				ds.SecretKeyEnv,
			)
			if strings.TrimSpace(secretKey) == "" {
				closeOpened()
				return nil, fmt.Errorf(
					"datastore %q environment %q is empty",
					ref,
					ds.SecretKeyEnv,
				)
			}

			backend, err = OpenMinIO(
				ctx,
				addr,
				accessKey,
				secretKey,
				ds.Bucket,
				ds.Pool,
			)

		default:
			err = fmt.Errorf("unsupported datastore kind %q", ds.Kind)
		}

		if err != nil {
			closeOpened()
			return nil, fmt.Errorf("open datastore %q: %w", ref, err)
		}

		backends[ref] = backend
	}

	return backends, nil
}

func CloseBackends(backends map[string]Backend) error {
	var firstErr error

	for _, backend := range backends {
		if err := backend.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	return firstErr
}
