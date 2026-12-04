package sqlite_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
)

// A new database is private to its owner and in WAL mode with the pragmas
// set, because it holds orchestration state and, later, the vault's ciphertext.
func TestOpenCreatesAPrivateWALDatabase(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state", "hypomnema.db")

	db, err := sqlite.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)

	t.Cleanup(func() { _ = db.Close() })

	var journal string
	require.NoError(t, db.QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&journal))
	assert.Equal(t, "wal", journal)
	require.NoError(t, sqlite.Ready(db)(t.Context()))

	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

		dir, err := os.Stat(filepath.Dir(path))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), dir.Mode().Perm())
	}
}

// A database the product opens syncs each commit to the disk (synchronous=FULL, 2): losing orchestration state on a
// crash costs more than the slower commit. Tests turn it off only for their own databases, through
// sqlitetest.Open (issue #1436); sqlite.Open itself has no way to.
func TestOpenSyncsEveryCommit(t *testing.T) {
	t.Parallel()

	db, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "hypomnema.db")})
	require.NoError(t, err)

	t.Cleanup(func() { _ = db.Close() })

	var synchronous int
	require.NoError(t, db.QueryRowContext(t.Context(), "PRAGMA synchronous").Scan(&synchronous))
	assert.Equal(t, 2, synchronous, "FULL")
}

// Reopening keeps the data: the file is the state.
func TestOpenReopensTheSameState(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "hypomnema.db")

	db, err := sqlite.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), "CREATE TABLE note (body TEXT); INSERT INTO note VALUES ('kept')")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	db, err = sqlite.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)

	t.Cleanup(func() { _ = db.Close() })

	var body string
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT body FROM note").Scan(&body))
	assert.Equal(t, "kept", body)
}

// A relative path would depend on the working directory of whoever started
// the process; it is refused.
func TestOpenRefusesARelativePath(t *testing.T) {
	t.Parallel()

	_, err := sqlite.Open(t.Context(), sqlite.Config{Path: "hypomnema.db"})
	require.ErrorContains(t, err, "must be absolute")
}

// An existing database that other users can read may already have leaked;
// the process refuses it instead of quietly tightening and continuing.
func TestOpenRefusesADatabaseOthersCanRead(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("permissions are enforced on Linux deployments only")
	}

	path := filepath.Join(t.TempDir(), "hypomnema.db")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	require.NoError(t, os.Chmod(path, 0o644)) //nolint:gosec // The test makes the file too open on purpose.

	_, err := sqlite.Open(t.Context(), sqlite.Config{Path: path})
	require.ErrorContains(t, err, "must be 0600")
}

// On a file-backed WAL database, concurrent reads on ReadDB proceed without
// blocking behind an active BEGIN IMMEDIATE write transaction on WriteDB.
func TestOpenDBConcurrentReadsDoNotBlockOnActiveWrite(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "hypomnema.db")

	pool, err := sqlite.OpenDB(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)

	t.Cleanup(func() { _ = pool.Close() })

	require.NotSame(t, pool.WriteDB(), pool.ReadDB())

	maxRead := pool.ReadDB().Stats().MaxOpenConnections
	assert.GreaterOrEqual(t, maxRead, 4)
	assert.LessOrEqual(t, maxRead, 8)
	assert.Equal(t, 1, pool.WriteDB().Stats().MaxOpenConnections)

	_, err = pool.WriteDB().ExecContext(t.Context(), "CREATE TABLE item (val TEXT); INSERT INTO item VALUES ('initial')")
	require.NoError(t, err)

	// Hold the single writer connection open inside a BEGIN IMMEDIATE write transaction.
	tx, err := pool.WriteDB().BeginTx(t.Context(), nil)
	require.NoError(t, err)

	_, err = tx.ExecContext(t.Context(), "UPDATE item SET val = 'uncommitted'")
	require.NoError(t, err)

	// Concurrent reads (both direct queries and read-only snapshot transactions)
	// must complete while the writer transaction is still uncommitted.
	readCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	const readers = 4

	var wg sync.WaitGroup

	errs := make([]error, readers)
	vals := make([]string, readers)

	for i := range readers {
		wg.Add(1)

		go func(idx int) {
			defer wg.Done()

			var v string
			if idx%2 == 0 {
				errs[idx] = pool.ReadDB().QueryRowContext(readCtx, "SELECT val FROM item").Scan(&v)
			} else {
				rtx, err := pool.ReadDB().BeginTx(readCtx, &sql.TxOptions{ReadOnly: true})
				if err != nil {
					errs[idx] = err
					return
				}

				err = rtx.QueryRowContext(readCtx, "SELECT val FROM item").Scan(&v)
				_ = rtx.Rollback()
				errs[idx] = err
			}

			vals[idx] = v
		}(i)
	}

	wg.Wait()

	for i := range readers {
		require.NoError(t, errs[i], "reader %d blocked or failed during active write", i)
		assert.Equal(t, "initial", vals[i])
	}

	require.NoError(t, tx.Commit())

	var after string
	require.NoError(t, pool.ReadDB().QueryRowContext(t.Context(), "SELECT val FROM item").Scan(&after))
	assert.Equal(t, "uncommitted", after)
}

// The read-only pool enforces mode=ro and query_only=ON so accidental writes fail loudly.
func TestOpenDBReadPoolRefusesWrites(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "hypomnema.db")

	pool, err := sqlite.OpenDB(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)

	t.Cleanup(func() { _ = pool.Close() })

	_, err = pool.WriteDB().ExecContext(t.Context(), "CREATE TABLE item (val TEXT)")
	require.NoError(t, err)

	_, err = pool.ReadDB().ExecContext(t.Context(), "INSERT INTO item VALUES ('nope')")
	require.Error(t, err)
}

// In-memory databases cannot share state across separate mode=ro connections,
// so ReadDB falls back to WriteDB and Close closes the single pool cleanly.
func TestOpenDBMemoryFallsBackToWriter(t *testing.T) {
	t.Parallel()

	pool, err := sqlite.OpenDB(t.Context(), sqlite.Config{Path: ":memory:"})
	require.NoError(t, err)

	require.Same(t, pool.WriteDB(), pool.ReadDB())

	_, err = pool.WriteDB().ExecContext(t.Context(), "CREATE TABLE item (val TEXT); INSERT INTO item VALUES ('mem')")
	require.NoError(t, err)

	var got string
	require.NoError(t, pool.ReadDB().QueryRowContext(t.Context(), "SELECT val FROM item").Scan(&got))
	assert.Equal(t, "mem", got)

	require.NoError(t, pool.Close())
}

// Close closes both the reader and writer pools on a file-backed database.
func TestOpenDBCloseClosesBothPools(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "hypomnema.db")

	pool, err := sqlite.OpenDB(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)

	require.NoError(t, pool.Close())

	require.Error(t, pool.WriteDB().PingContext(t.Context()))
	require.Error(t, pool.ReadDB().PingContext(t.Context()))
}

// OpenReadOnly opens an existing database without creating a missing file and refuses writes.
func TestOpenReadOnly(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "missing.db")
	_, err := sqlite.OpenReadOnly(t.Context(), sqlite.Config{Path: missing})
	require.Error(t, err)
	_, statErr := os.Stat(missing)
	require.True(t, os.IsNotExist(statErr), "OpenReadOnly must not create a missing database file")

	path := filepath.Join(t.TempDir(), "existing.db")
	rw, err := sqlite.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	_, err = rw.ExecContext(t.Context(), "CREATE TABLE item (val TEXT); INSERT INTO item VALUES ('ok')")
	require.NoError(t, err)
	require.NoError(t, rw.Close())

	ro, err := sqlite.OpenReadOnly(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = ro.Close() })

	var got string
	require.NoError(t, ro.QueryRowContext(t.Context(), "SELECT val FROM item").Scan(&got))
	assert.Equal(t, "ok", got)

	_, err = ro.ExecContext(t.Context(), "INSERT INTO item VALUES ('nope')")
	require.Error(t, err)
}
