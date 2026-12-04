// Package sqlite opens a SQLite database the way every process of Hypomnema
// keeps its state: one private file, one connection, WAL, and pragmas checked
// after opening. It follows Omnara's node state database
// (internal/machinedaemon/statedb/store.go) and Orca's orchestration database.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	moderncsqlite "modernc.org/sqlite" // Pure Go SQLite driver, so binaries build without cgo.

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Bounded per-connection PRAGMA limits.
// From: .tmp/9router-go/internal/db/client.go:243-291.
const (
	// sqliteCacheSizeKB caps SQLite's page cache per connection in KiB
	// (negative cache_size = KiB). 8 MiB per connection gives warm-cache
	// headroom while bounding memory across the writer + reader pools.
	sqliteCacheSizeKB = -8000

	// sqliteMmapSizeBytes caps memory-mapped I/O per connection (30 MB).
	sqliteMmapSizeBytes = 30_000_000

	// sqliteJournalSizeLimitBytes bounds the WAL/journal file size after
	// checkpoint truncation (64 MiB).
	sqliteJournalSizeLimitBytes = 67_108_864
)

// Config is where a database lives.
type Config struct {
	Path string
}

// FromEnv reads prefix_DATABASE_PATH, which must be absolute.
func FromEnv(env *platform.Env, prefix string) Config {
	return Config{Path: env.Required(prefix + "_DATABASE_PATH")}
}

// pragmas are set on open and read back, so a driver that ignored one is
// caught before any state is written. synchronous=FULL because losing
// orchestration state on a crash costs more than the slower commit.
var pragmas = map[string]int{
	"busy_timeout":       5000,
	"cache_size":         sqliteCacheSizeKB,
	"foreign_keys":       1,
	"journal_size_limit": sqliteJournalSizeLimitBytes,
	"mmap_size":          sqliteMmapSizeBytes,
	"synchronous":        2,
	"temp_store":         2,
}

// readOnlyPragmas are verified on the concurrent read-only pool.
var readOnlyPragmas = map[string]int{
	"busy_timeout": 5000,
	"cache_size":   sqliteCacheSizeKB,
	"foreign_keys": 1,
	"mmap_size":    sqliteMmapSizeBytes,
	"query_only":   1,
	"temp_store":   2,
}

// memoryPragmas are verified on an in-memory database, which cannot use WAL.
var memoryPragmas = map[string]int{
	"busy_timeout": 5000,
	"cache_size":   sqliteCacheSizeKB,
	"foreign_keys": 1,
	"temp_store":   2,
}

// DB holds a single-connection writer pool and a concurrent read-only pool
// over the same WAL-mode SQLite database (issue #1895). For in-memory
// databases, ReadDB falls back to WriteDB so every query sees the same state.
type DB struct {
	write *sql.DB
	read  *sql.DB
}

// OpenDB opens a SQLite database with a single-connection writer pool and, for
// file-backed WAL databases, a separate concurrent read-only pool (mode=ro,
// query_only=ON). For in-memory databases (:memory:), ReadDB falls back to the
// writer pool.
func OpenDB(ctx context.Context, cfg Config) (*DB, error) {
	if isMemoryPath(cfg.Path) {
		db, err := openMemory(ctx)
		if err != nil {
			return nil, err
		}

		return &DB{write: db, read: db}, nil
	}

	write, err := Open(ctx, cfg)
	if err != nil {
		return nil, err
	}

	read, err := openReadOnly(ctx, cfg.Path)
	if err != nil {
		return nil, errors.Join(err, write.Close())
	}

	return &DB{write: write, read: read}, nil
}

// WriteDB returns the single-connection writer pool.
func (d *DB) WriteDB() *sql.DB { return d.write }

// ReadDB returns the concurrent read-only pool for file-backed WAL databases,
// or falls back to WriteDB for in-memory databases.
func (d *DB) ReadDB() *sql.DB {
	if d.read != nil {
		return d.read
	}

	return d.write
}

// Close closes both the read-only pool (when distinct) and the writer pool.
func (d *DB) Close() error {
	if d == nil {
		return nil
	}

	var readErr error
	if d.read != nil && d.read != d.write {
		readErr = d.read.Close()
	}

	var writeErr error
	if d.write != nil {
		writeErr = d.write.Close()
	}

	return errors.Join(readErr, writeErr)
}

func isMemoryPath(path string) bool {
	return path == ":memory:" ||
		strings.HasPrefix(path, "file::memory:") ||
		strings.Contains(path, "mode=memory")
}

func maxReadConns() int {
	return max(4, min(runtime.GOMAXPROCS(0), 8))
}

func openCachedDB(dsn string) *sql.DB {
	return sql.OpenDB(&stmtCacheConnector{inner: &moderncsqlite.Driver{}, dsn: dsn})
}

func openMemory(ctx context.Context) (*sql.DB, error) {
	db := openCachedDB(memoryDSN())

	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := verifyPragmas(ctx, db, memoryPragmas); err != nil {
		return nil, errors.Join(err, db.Close())
	}

	return db, nil
}

// OpenReadOnly opens an existing SQLite database in read-only mode (mode=ro,
// query_only=ON) without creating the file or its directory.
func OpenReadOnly(ctx context.Context, cfg Config) (*sql.DB, error) {
	path := cfg.Path
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("database path %q must be absolute", path)
	}

	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspecting the database: %w", err)
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("database %q must be a regular file, not a link or directory", path)
	}

	if err := validatePrivateFile(path); err != nil {
		return nil, err
	}

	return openReadOnly(ctx, path)
}

func openReadOnly(ctx context.Context, path string) (*sql.DB, error) {
	db := openCachedDB(readOnlyDSN(path))

	conns := maxReadConns()
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)

	if err := verifyPragmas(ctx, db, readOnlyPragmas); err != nil {
		return nil, errors.Join(err, db.Close())
	}

	return db, nil
}

// Open opens the database at cfg.Path, creating it, and its directory, as
// private to the current user when it does not exist. An existing file that
// another user could read is refused: it may hold secrets.
func Open(ctx context.Context, cfg Config) (*sql.DB, error) {
	path := cfg.Path
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("database path %q must be absolute", path)
	}

	existed, err := prepare(path)
	if err != nil {
		return nil, err
	}

	db := openCachedDB(dsn(path))

	// One connection: every write is serialized, so no two writers race, and
	// transactions take the write lock when they begin (_txlock=immediate).
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := verify(ctx, db); err != nil {
		return nil, errors.Join(err, db.Close())
	}

	if !existed {
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, errors.Join(fmt.Errorf("securing the new database: %w", err), db.Close())
		}
	}

	if err := validatePrivateFile(path); err != nil {
		return nil, errors.Join(err, db.Close())
	}

	return db, nil
}

// prepare makes the directory private and validates an existing file.
func prepare(path string) (existed bool, err error) {
	info, err := os.Lstat(path)

	switch {
	case errors.Is(err, os.ErrNotExist):
		dir := filepath.Dir(path)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return false, fmt.Errorf("creating the database directory: %w", err)
		}

		// The directory is what keeps the file private between its creation
		// by the driver and the chmod below, so it is made private even when
		// it already existed.
		if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // A directory needs the execute bit; 0700 is owner-only.
			return false, fmt.Errorf("securing the database directory: %w", err)
		}

		return false, nil
	case err != nil:
		return false, fmt.Errorf("inspecting the database: %w", err)
	case !info.Mode().IsRegular():
		return false, fmt.Errorf("database %q must be a regular file, not a link or directory", path)
	}

	return true, validatePrivateFile(path)
}

func uriPath(path string) string {
	slashPath := filepath.ToSlash(path)
	if runtime.GOOS == "windows" && len(slashPath) >= 2 && slashPath[1] == ':' {
		slashPath = "/" + slashPath
	}

	return slashPath
}

func dsn(path string) string {
	query := url.Values{}
	query.Set("_txlock", "immediate")

	for _, p := range []string{
		"busy_timeout=5000",
		"cache_size=" + strconv.Itoa(sqliteCacheSizeKB),
		"foreign_keys=ON",
		"journal_mode=WAL",
		"journal_size_limit=" + strconv.Itoa(sqliteJournalSizeLimitBytes),
		"mmap_size=" + strconv.Itoa(sqliteMmapSizeBytes),
		"synchronous=FULL",
		"temp_store=MEMORY",
		"trusted_schema=OFF",
	} {
		query.Add("_pragma", p)
	}

	return (&url.URL{Scheme: "file", Path: uriPath(path), RawQuery: query.Encode()}).String()
}

func readOnlyDSN(path string) string {
	query := url.Values{}
	query.Set("mode", "ro")

	for _, p := range []string{
		"busy_timeout=5000",
		"cache_size=" + strconv.Itoa(sqliteCacheSizeKB),
		"foreign_keys=ON",
		"mmap_size=" + strconv.Itoa(sqliteMmapSizeBytes),
		"query_only=ON",
		"temp_store=MEMORY",
		"trusted_schema=OFF",
	} {
		query.Add("_pragma", p)
	}

	return (&url.URL{Scheme: "file", Path: uriPath(path), RawQuery: query.Encode()}).String()
}

func memoryDSN() string {
	query := url.Values{}
	query.Set("_txlock", "immediate")

	for _, p := range []string{
		"busy_timeout=5000",
		"cache_size=" + strconv.Itoa(sqliteCacheSizeKB),
		"foreign_keys=ON",
		"temp_store=MEMORY",
		"trusted_schema=OFF",
	} {
		query.Add("_pragma", p)
	}

	return ":memory:?" + query.Encode()
}

func verify(ctx context.Context, db *sql.DB) error {
	if err := verifyPragmas(ctx, db, pragmas); err != nil {
		return err
	}

	var journal string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
		return fmt.Errorf("reading pragma journal_mode: %w", err)
	}

	if !strings.EqualFold(journal, "wal") {
		return fmt.Errorf("pragma journal_mode is %q, want wal", journal)
	}

	return nil
}

func verifyPragmas(ctx context.Context, db *sql.DB, wantPragmas map[string]int) error {
	for name, want := range wantPragmas {
		var got int
		if err := db.QueryRowContext(ctx, "PRAGMA "+name).Scan(&got); err != nil {
			return fmt.Errorf("reading pragma %s: %w", name, err)
		}

		if got != want {
			return fmt.Errorf("pragma %s is %d, want %d", name, got, want)
		}
	}

	return nil
}

// Ready reports whether the database answers.
func Ready(db *sql.DB) func(context.Context) error {
	return func(ctx context.Context) error {
		var one int

		return db.QueryRowContext(ctx, "SELECT 1").Scan(&one)
	}
}
