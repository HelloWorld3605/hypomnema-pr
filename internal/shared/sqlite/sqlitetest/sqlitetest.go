// Package sqlitetest gives a test a migrated database without migrating one
// for every test (issue #129). The migrations run once in a test process,
// into a template file; a test gets a copy of that file. It is what Coder's
// dbtestutil and Omnara's integrationdb do with a Postgres template database
// (docs/research/2026-11-10-ci-and-tests.md), with a file's copy for SQLite.
//
// Measured on CI on 2026-11-10: migrating a fresh database took 71 to 81 ms,
// and 1.5 to 1.6 s under the race detector, for each of several hundred tests.
package sqlitetest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
)

var (
	once        sync.Once
	template    []byte
	errTemplate error
)

// Migrated returns the path of a new database file in the test's own
// temporary directory, with every migration applied. migrate is run once in
// the process; every test of a process passes the same one.
func Migrated(t testing.TB, migrate func(context.Context, *sql.DB) error) string {
	t.Helper()

	once.Do(func() { template, errTemplate = build(nil, migrate) })

	if errTemplate != nil {
		t.Fatalf("making the migrated template database: %v", errTemplate)
	}

	return copyOf(t, template)
}

// StepFunc advances a database by one migration up to target, returning (appliedVersion, true, nil) or
// (currentVersion, false, nil) when no migration <= target remains.
type StepFunc func(ctx context.Context, target int64) (int64, bool, error)

// Chain gives a test a database at one version of a chain of migrations, for a test of a migration that starts
// before it. Each version a test asks for is made once in a test process, from the copy of the nearest version
// below it that was made before, so the migrations before a test's version run about once in the process instead
// of once in each test (issue #1152). It is what Coder's TestMigrationChain does with one database it steps
// through (coderd/database/migrations/migrate_test.go), with a copy of each step's file so that every test keeps
// a database of its own.
type Chain struct {
	// up migrates a database at a lower version, 0 for an empty one, up to version.
	up func(ctx context.Context, db *sql.DB, version int64) error
	// openStep, when set, prepares a StepFunc over db. Intermediate checkpoints are cached so out-of-order
	// requests never re-run earlier migrations from zero.
	openStep func(db *sql.DB) (StepFunc, error)

	mu sync.Mutex
	// made holds the file of each version made so far.
	made map[int64][]byte
}

// NewChain is a Chain whose versions up makes.
func NewChain(up func(ctx context.Context, db *sql.DB, version int64) error) *Chain {
	return &Chain{up: up, made: map[int64][]byte{}}
}

// NewStepChain is a Chain that advances one migration at a time using the stepper returned by openStep and caches
// intermediate checkpoints so that parallel out-of-order requests never rebuild earlier versions from zero.
func NewStepChain(openStep func(db *sql.DB) (StepFunc, error)) *Chain {
	return &Chain{openStep: openStep, made: map[int64][]byte{}}
}

// At returns the path of a new database file in the test's own temporary directory, migrated up to version.
func (c *Chain) At(t testing.TB, version int64) string {
	t.Helper()

	file, err := c.file(version)
	if err != nil {
		t.Fatalf("making the database at version %d: %v", version, err)
	}

	return copyOf(t, file)
}

func (c *Chain) file(version int64) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if file, ok := c.made[version]; ok {
		return file, nil
	}

	var (
		below int64
		from  []byte
	)

	for v, file := range c.made {
		if v < version && v > below {
			below, from = v, file
		}
	}

	var (
		file []byte
		err  error
	)

	if c.openStep != nil {
		file, err = buildStep(from, below, version, c.openStep, func(v int64, snap []byte) {
			if _, exists := c.made[v]; !exists {
				c.made[v] = snap
			}
		})
	} else {
		file, err = build(from, func(ctx context.Context, db *sql.DB) error { return c.up(ctx, db, version) })
	}

	if err != nil {
		return nil, err
	}

	c.made[version] = file

	return file, nil
}

// Open opens a test's temporary database as sqlite.Open does, every setting it checks included (WAL, foreign keys,
// one connection), then turns syncing off on its connection: PRAGMA synchronous=OFF, read back. A commit then waits
// for no disk, which is what Grafana does for the SQLite databases of its tests
// (pkg/services/sqlstore/sqlutil/sqlutil.go and sqlstore_testinfra.go at e09ef249; issue #1436).
//
// It is for a database a test makes and throws away, whose test checks nothing that syncing decides. A crash of the
// test process loses no committed data; a crash of the operating system or a power failure may corrupt the file,
// which only a test of durability, recovery after a crash, a backup or a restore would notice: those, and the tests
// of package sqlite itself, open their database with sqlite.Open (docs/conventions.md).
//
// The setting is the connection's, not the file's. Should database/sql replace the one connection, the new one is
// back at synchronous=FULL, as sqlite.Open sets: safe, only slower.
func Open(ctx context.Context, cfg sqlite.Config) (*sql.DB, error) {
	db, err := sqlite.Open(ctx, cfg)
	if err != nil {
		return nil, err
	}

	if _, err := db.ExecContext(ctx, "PRAGMA synchronous=OFF"); err != nil {
		return nil, errors.Join(fmt.Errorf("turning syncing off: %w", err), db.Close())
	}

	var synchronous int
	if err := db.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&synchronous); err != nil {
		return nil, errors.Join(fmt.Errorf("reading pragma synchronous: %w", err), db.Close())
	}

	if synchronous != 0 {
		return nil, errors.Join(fmt.Errorf("pragma synchronous is %d, want 0", synchronous), db.Close())
	}

	return db, nil
}

// copyOf writes file to a new database file in the test's own temporary directory.
func copyOf(t testing.TB, file []byte) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "hypomnema.db")
	// Private to the user, as sqlite.Open makes a database and refuses any other.
	if err := os.WriteFile(path, file, 0o600); err != nil {
		t.Fatalf("copying the template database: %v", err)
	}

	return path
}

// build migrates one database, from the file from or from an empty one when it is nil, and returns its file's
// bytes.
func build(from []byte, migrate func(context.Context, *sql.DB) error) ([]byte, error) {
	dir, err := os.MkdirTemp("", "hypomnema-template-")
	if err != nil {
		return nil, fmt.Errorf("making a directory: %w", err)
	}

	defer os.RemoveAll(dir) //nolint:errcheck // a leftover temporary directory harms nothing

	ctx := context.Background()
	path := filepath.Join(dir, "template.db")

	if from != nil {
		if err := os.WriteFile(path, from, 0o600); err != nil {
			return nil, fmt.Errorf("copying the database to start from: %w", err)
		}
	}

	db, err := Open(ctx, sqlite.Config{Path: path})
	if err != nil {
		return nil, err
	}

	if err := migrate(ctx, db); err != nil {
		_ = db.Close()

		return nil, fmt.Errorf("migrating: %w", err)
	}

	// Everything goes into the one file before it is read: nothing is left in the write-ahead log.
	if err := checkpoint(ctx, db); err != nil {
		_ = db.Close()

		return nil, err
	}

	if err := db.Close(); err != nil {
		return nil, fmt.Errorf("closing: %w", err)
	}

	return os.ReadFile(path) //nolint:gosec // the file this function just wrote
}

func checkpoint(ctx context.Context, db *sql.DB) error {
	var busy, logPages, ckpt int
	if err := db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logPages, &ckpt); err != nil {
		return fmt.Errorf("checkpointing: %w", err)
	}

	if busy != 0 {
		return fmt.Errorf("checkpointing: wal_checkpoint busy=%d", busy)
	}

	return nil
}

// buildStep migrates one database one step at a time from below up to target, invoking onCheckpoint at periodic
// intervals so later out-of-order lookups start near their target version.
func buildStep(
	from []byte,
	below, target int64,
	openStep func(db *sql.DB) (StepFunc, error),
	onCheckpoint func(version int64, file []byte),
) ([]byte, error) {
	dir, err := os.MkdirTemp("", "hypomnema-template-")
	if err != nil {
		return nil, fmt.Errorf("making a directory: %w", err)
	}

	defer os.RemoveAll(dir) //nolint:errcheck // a leftover temporary directory harms nothing

	ctx := context.Background()
	path := filepath.Join(dir, "template.db")

	if from != nil {
		if err := os.WriteFile(path, from, 0o600); err != nil {
			return nil, fmt.Errorf("copying the database to start from: %w", err)
		}
	}

	db, err := Open(ctx, sqlite.Config{Path: path})
	if err != nil {
		return nil, err
	}

	step, err := openStep(db)
	if err != nil {
		_ = db.Close()

		return nil, fmt.Errorf("opening stepper: %w", err)
	}

	const checkpointEvery = 10

	cur := below
	for cur < target {
		next, advanced, err := step(ctx, target)
		if err != nil {
			_ = db.Close()

			return nil, fmt.Errorf("stepping migration: %w", err)
		}

		if !advanced {
			break
		}

		if next <= cur || next > target {
			_ = db.Close()

			return nil, fmt.Errorf("unexpected migration version %d (current %d, target %d)", next, cur, target)
		}

		cur = next
		if cur < target && cur%checkpointEvery == 0 {
			if err := checkpoint(ctx, db); err != nil {
				_ = db.Close()

				return nil, err
			}

			snap, err := os.ReadFile(path) //nolint:gosec // the file this function just wrote
			if err != nil {
				_ = db.Close()

				return nil, fmt.Errorf("reading checkpoint %d: %w", cur, err)
			}

			onCheckpoint(cur, snap)
		}
	}

	if err := checkpoint(ctx, db); err != nil {
		_ = db.Close()

		return nil, err
	}

	if err := db.Close(); err != nil {
		return nil, fmt.Errorf("closing: %w", err)
	}

	return os.ReadFile(path) //nolint:gosec // the file this function just wrote
}
