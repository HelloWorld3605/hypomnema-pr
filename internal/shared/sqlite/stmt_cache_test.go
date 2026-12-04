package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	moderncsqlite "modernc.org/sqlite"
)

// countingDriver wraps a driver and records how many times each distinct
// query reaches the real Prepare, and how many driver statements are closed.
// From: .tmp/9router-go/internal/db/stmt_cache_test.go:14-100.
type countingDriver struct {
	inner    driver.Driver
	mu       sync.Mutex
	prepares map[string]int
	closes   int
}

func newCountingDriver(inner driver.Driver) *countingDriver {
	return &countingDriver{inner: inner, prepares: map[string]int{}}
}

func (d *countingDriver) Open(name string) (driver.Conn, error) {
	c, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}

	return &countingConn{Conn: c, d: d}, nil
}

func (d *countingDriver) prepareCount(query string) int {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.prepares[query]
}

func (d *countingDriver) totalPrepares() int {
	d.mu.Lock()
	defer d.mu.Unlock()

	n := 0
	for _, c := range d.prepares {
		n += c
	}

	return n
}

func (d *countingDriver) closeCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.closes
}

type countingConn struct {
	driver.Conn
	d *countingDriver
}

func (c *countingConn) Prepare(query string) (driver.Stmt, error) {
	return c.prepare(context.Background(), query)
}

func (c *countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.prepare(ctx, query)
}

func (c *countingConn) prepare(ctx context.Context, query string) (driver.Stmt, error) {
	c.d.mu.Lock()
	c.d.prepares[query]++
	c.d.mu.Unlock()

	var (
		s   driver.Stmt
		err error
	)

	if pc, ok := c.Conn.(driver.ConnPrepareContext); ok {
		s, err = pc.PrepareContext(ctx, query)
	} else {
		s, err = c.Conn.Prepare(query)
	}

	if err != nil {
		return nil, err
	}

	return &countingStmt{Stmt: s, d: c.d}, nil
}

type countingStmt struct {
	driver.Stmt
	d *countingDriver
}

func (s *countingStmt) Close() error {
	s.d.mu.Lock()
	s.d.closes++
	s.d.mu.Unlock()

	return s.Stmt.Close()
}

func openCountingCachedDB(t *testing.T) (*sql.DB, *countingDriver) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "data.sqlite")
	cd := newCountingDriver(&moderncsqlite.Driver{})
	db := sql.OpenDB(&stmtCacheConnector{inner: cd, dsn: dsn(path)})
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	t.Cleanup(func() { _ = db.Close() })

	return db, cd
}

// TestStmtCachePreparesOncePerQuery proves that N repeated one-shot ExecContext
// and QueryRowContext calls result in exactly one engine-level Prepare per
// distinct SQL statement.
func TestStmtCachePreparesOncePerQuery(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, cd := openCountingCachedDB(t)

	const create = `CREATE TABLE kv (
		scope TEXT NOT NULL,
		key TEXT NOT NULL,
		value TEXT NOT NULL,
		PRIMARY KEY (scope, key)
	)`
	_, err := db.ExecContext(ctx, create)
	require.NoError(t, err)

	const insert = `INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)`
	for i := range 50 {
		_, err := db.ExecContext(ctx, insert, "s", fmt.Sprintf("k%d", i), "v")
		require.NoError(t, err)
	}

	const sel = `SELECT value FROM kv WHERE scope = ? AND key = ?`
	for i := range 200 {
		var v string
		require.NoError(t, db.QueryRowContext(ctx, sel, "s", fmt.Sprintf("k%d", i%50)).Scan(&v))
		assert.Equal(t, "v", v)
	}

	for _, q := range []string{create, insert, sel} {
		assert.Equal(t, 1, cd.prepareCount(q), "query %q should be prepared once", q)
	}

	assert.Equal(t, 3, cd.totalPrepares())
}

// TestStmtCacheResultsCorrect verifies cached statements bind arguments and
// scan rows identically across repeated executions.
func TestStmtCacheResultsCorrect(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, _ := openCountingCachedDB(t)

	_, err := db.ExecContext(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT NOT NULL, n INTEGER)`)
	require.NoError(t, err)

	for i := 1; i <= 5; i++ {
		_, err := db.ExecContext(ctx, `INSERT INTO t (id, name, n) VALUES (?, ?, ?)`, i, fmt.Sprintf("row%d", i), i*10)
		require.NoError(t, err)
	}

	for range 3 {
		var (
			name string
			n    int
		)

		require.NoError(t, db.QueryRowContext(ctx, `SELECT name, n FROM t WHERE id = ?`, 3).Scan(&name, &n))
		assert.Equal(t, "row3", name)
		assert.Equal(t, 30, n)

		func() {
			rows, err := db.QueryContext(ctx, `SELECT id, name FROM t ORDER BY id`)
			require.NoError(t, err)

			defer func() { require.NoError(t, rows.Close()) }()

			var ids []int

			for rows.Next() {
				var (
					id int
					nm string
				)

				require.NoError(t, rows.Scan(&id, &nm))
				ids = append(ids, id)
			}

			require.NoError(t, rows.Err())
			assert.Len(t, ids, 5)
		}()
	}
}

// TestStmtCachePreparedStmtPathUncached verifies explicit PrepareContext is
// never intercepted by the cache, while one-shot calls with the same SQL text
// still reuse one cached handle.
func TestStmtCachePreparedStmtPathUncached(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, cd := openCountingCachedDB(t)

	_, err := db.ExecContext(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)`)
	require.NoError(t, err)

	const insert = `INSERT INTO t (id, v) VALUES (?, ?)`
	stmt, err := db.PrepareContext(ctx, insert)
	require.NoError(t, err)
	t.Cleanup(func() { _ = stmt.Close() })

	for i := 1; i <= 10; i++ {
		_, err := stmt.ExecContext(ctx, i, fmt.Sprintf("v%d", i))
		require.NoError(t, err)
	}

	_, err = db.ExecContext(ctx, insert, 11, "v11")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, insert, 12, "v12")
	require.NoError(t, err)

	assert.Equal(t, 2, cd.prepareCount(insert), "1 explicit Prepare + 1 cached one-shot")

	var count int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM t`).Scan(&count))
	assert.Equal(t, 12, count)
}

// TestStmtCacheEvictionBoundedAndKeepsLivePreparedStmt shrinks maxCachedStmts,
// forces multiple eviction passes, verifies evicted statements are finalized,
// and confirms an explicit live *sql.Stmt keeps working across evictions.
func TestStmtCacheEvictionBoundedAndKeepsLivePreparedStmt(t *testing.T) {
	ctx := t.Context()
	db, cd := openCountingCachedDB(t)

	old := maxCachedStmts
	maxCachedStmts = 4

	t.Cleanup(func() { maxCachedStmts = old })

	_, err := db.ExecContext(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO t (id, v) VALUES (1, 'one')`)
	require.NoError(t, err)

	stmt, err := db.PrepareContext(ctx, `SELECT v FROM t WHERE id = ?`)
	require.NoError(t, err)
	t.Cleanup(func() { _ = stmt.Close() })

	for i := range 10 {
		var n int
		require.NoError(t, db.QueryRowContext(ctx, fmt.Sprintf(`SELECT %d AS n`, i)).Scan(&n))
		assert.Equal(t, i, n)
	}

	// Eviction must have finalized older cached handles (at least 2 passes of 4).
	assert.GreaterOrEqual(t, cd.closeCount(), 8)

	// The explicit live *sql.Stmt must still execute after evictions.
	var v string
	require.NoError(t, stmt.QueryRowContext(ctx, 1).Scan(&v))
	assert.Equal(t, "one", v)

	// One-shot queries also continue working after eviction.
	require.NoError(t, db.QueryRowContext(ctx, `SELECT v FROM t WHERE id = ?`, 1).Scan(&v))
	assert.Equal(t, "one", v)
}

// TestStmtCacheTransactionReuse verifies cached handles are connection-scoped
// and stay valid across Commit.
func TestStmtCacheTransactionReuse(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, cd := openCountingCachedDB(t)

	_, err := db.ExecContext(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)`)
	require.NoError(t, err)

	const insert = `INSERT INTO t (id, v) VALUES (?, ?)`
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	for i := 1; i <= 3; i++ {
		_, err := tx.ExecContext(ctx, insert, i, "tx")
		require.NoError(t, err)
	}

	require.NoError(t, tx.Commit())

	_, err = db.ExecContext(ctx, insert, 4, "post")
	require.NoError(t, err)

	assert.Equal(t, 1, cd.prepareCount(insert))

	var count int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM t`).Scan(&count))
	assert.Equal(t, 4, count)
}

// TestStmtCacheCloseFinalizesStmts proves Conn.Close does not leak driver
// statements: closing *sql.DB finalizes every cached statement exactly once.
func TestStmtCacheCloseFinalizesStmts(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "close.sqlite")
	cd := newCountingDriver(&moderncsqlite.Driver{})
	db := sql.OpenDB(&stmtCacheConnector{inner: cd, dsn: dsn(path)})
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	_, err := db.ExecContext(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY)`)
	require.NoError(t, err)

	for i := range 5 {
		_, err := db.ExecContext(ctx, `INSERT INTO t (id) VALUES (?)`, i)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE t SET id = id WHERE id = ?`, i)
		require.NoError(t, err)
	}

	prepares := cd.totalPrepares()
	require.Equal(t, 3, prepares)
	require.NoError(t, db.Close())
	assert.Equal(t, prepares, cd.closeCount())
}

// TestOpenAndOpenDBBoundedPragmas verifies bounded cache_size, journal_size_limit,
// mmap_size, and intact synchronous=FULL across Open, OpenDB (writer + reader),
// and :memory: databases.
func TestOpenAndOpenDBBoundedPragmas(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "pragmas.db")

	pool, err := OpenDB(ctx, Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })

	var (
		cacheSize        int
		journalSizeLimit int
		synchronous      int
		mmapSize         int
	)

	require.NoError(t, pool.WriteDB().QueryRowContext(ctx, "PRAGMA cache_size").Scan(&cacheSize))
	assert.Equal(t, sqliteCacheSizeKB, cacheSize)

	require.NoError(t, pool.WriteDB().QueryRowContext(ctx, "PRAGMA journal_size_limit").Scan(&journalSizeLimit))
	assert.Equal(t, sqliteJournalSizeLimitBytes, journalSizeLimit)

	require.NoError(t, pool.WriteDB().QueryRowContext(ctx, "PRAGMA synchronous").Scan(&synchronous))
	assert.Equal(t, 2, synchronous, "synchronous must remain FULL")

	require.NoError(t, pool.WriteDB().QueryRowContext(ctx, "PRAGMA mmap_size").Scan(&mmapSize))
	assert.Equal(t, sqliteMmapSizeBytes, mmapSize)

	var (
		roCacheSize int
		roMmapSize  int
	)

	require.NoError(t, pool.ReadDB().QueryRowContext(ctx, "PRAGMA cache_size").Scan(&roCacheSize))
	assert.Equal(t, sqliteCacheSizeKB, roCacheSize)

	require.NoError(t, pool.ReadDB().QueryRowContext(ctx, "PRAGMA mmap_size").Scan(&roMmapSize))
	assert.Equal(t, sqliteMmapSizeBytes, roMmapSize)

	// In-memory database gets cache_size and works cleanly through stmtCacheConnector.
	memPool, err := OpenDB(ctx, Config{Path: ":memory:"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = memPool.Close() })

	var memCacheSize int
	require.NoError(t, memPool.WriteDB().QueryRowContext(ctx, "PRAGMA cache_size").Scan(&memCacheSize))
	assert.Equal(t, sqliteCacheSizeKB, memCacheSize)
}

// TestStmtCacheConcurrentReadWrite verifies concurrent reads on ReadDB and
// writes on WriteDB through the statement cache without races or errors.
func TestStmtCacheConcurrentReadWrite(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "concurrent.db")

	pool, err := OpenDB(ctx, Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })

	require.NoError(t, pool.WriteDB().PingContext(ctx))
	require.NoError(t, pool.ReadDB().PingContext(ctx))

	_, err = pool.WriteDB().ExecContext(ctx, `CREATE TABLE counters (id INTEGER PRIMARY KEY, val INTEGER NOT NULL)`)
	require.NoError(t, err)
	_, err = pool.WriteDB().ExecContext(ctx, `INSERT INTO counters (id, val) VALUES (1, 0)`)
	require.NoError(t, err)

	var wg sync.WaitGroup

	// Concurrent writer updates.
	wg.Add(1)

	go func() {
		defer wg.Done()

		for i := 1; i <= 50; i++ {
			if _, err := pool.WriteDB().ExecContext(ctx, `UPDATE counters SET val = ? WHERE id = 1`, i); err != nil {
				assert.NoError(t, err)
				return
			}
		}
	}()

	// Concurrent reader pool queries exercising cached statements across multiple connections.
	for range 4 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for range 100 {
				var v int
				if err := pool.ReadDB().QueryRowContext(ctx, `SELECT val FROM counters WHERE id = ?`, 1).Scan(&v); err != nil {
					assert.NoError(t, err)
					return
				}
			}
		}()
	}

	wg.Wait()

	var final int
	require.NoError(t, pool.ReadDB().QueryRowContext(ctx, `SELECT val FROM counters WHERE id = ?`, 1).Scan(&final))
	assert.Equal(t, 50, final)
}

func benchmarkPointQuery(b *testing.B, cached bool) {
	ctx := b.Context()
	path := filepath.Join(b.TempDir(), "bench.sqlite")

	var (
		db  *sql.DB
		err error
	)

	if cached {
		db = openCachedDB(dsn(path))
	} else {
		db, err = sql.Open("sqlite", dsn(path))
		require.NoError(b, err)
	}

	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	b.Cleanup(func() { _ = db.Close() })

	_, err = db.ExecContext(ctx, `CREATE TABLE settings (id INTEGER PRIMARY KEY, data TEXT NOT NULL)`)
	require.NoError(b, err)
	_, err = db.ExecContext(ctx, `INSERT INTO settings (id, data) VALUES (1, '{"a":1}')`)
	require.NoError(b, err)

	const q = `SELECT data FROM settings WHERE id = ?`

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		var data string
		if err := db.QueryRowContext(ctx, q, 1).Scan(&data); err != nil {
			b.Fatalf("query: %v", err)
		}
	}
}

func BenchmarkPointQueryStmtCache(b *testing.B) { benchmarkPointQuery(b, true) }

func BenchmarkPointQueryUncached(b *testing.B) { benchmarkPointQuery(b, false) }
