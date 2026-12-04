package orchestration

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Service reads (and sub-store snapshot reads) use the separate read-only pool
// and complete in parallel without blocking behind an active BEGIN IMMEDIATE
// write transaction on the single-connection writer pool (issue #1895).
func TestServiceConcurrentReadsProceedDuringActiveWrite(t *testing.T) {
	t.Parallel()

	pool, err := sqlite.OpenDB(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })

	clock := &fakeClock{now: t0}
	n := 0
	ids := func(prefix string) string {
		n++

		return fmt.Sprintf("%s_%04d", prefix, n)
	}

	svc := New(pool.WriteDB(), clock, ids, WithReadDB(pool.ReadDB()))

	run, err := svc.CreateRun(t.Context(), NewRun{Objective: "verify WAL read pool", CreatedBy: "owner"})
	require.NoError(t, err)

	// Hold the single writer connection open inside a BEGIN IMMEDIATE write transaction.
	tx, err := pool.WriteDB().BeginTx(t.Context(), nil)
	require.NoError(t, err)

	_, err = tx.ExecContext(t.Context(), "UPDATE runs SET objective = 'uncommitted' WHERE id = ?", run.ID)
	require.NoError(t, err)

	readCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	const readers = 4

	var wg sync.WaitGroup

	errs := make([]error, readers)
	objectives := make([]string, readers)

	for i := range readers {
		wg.Add(1)

		go func(idx int) {
			defer wg.Done()

			switch idx % 3 {
			case 0:
				got, err := svc.GetRun(readCtx, run.ID)
				errs[idx] = err
				objectives[idx] = got.Objective
			case 1:
				page, err := svc.ListRuns(readCtx, RunFilter{}, nil, 10)
				errs[idx] = err
				if len(page.Runs) > 0 {
					objectives[idx] = page.Runs[0].Objective
				}
			case 2:
				// Exercises inboxstore.snapshot (BeginTx with ReadOnly: true on readDB).
				_, err := svc.Inbox().List(readCtx, inboxstore.Filter{}, "", 10)
				errs[idx] = err
				objectives[idx] = run.Objective
			}
		}(i)
	}

	wg.Wait()

	for i := range readers {
		require.NoError(t, errs[i], "reader %d blocked or failed during active write", i)
		assert.Equal(t, "verify WAL read pool", objectives[i])
	}

	require.NoError(t, tx.Commit())

	updated, err := svc.GetRun(t.Context(), run.ID)
	require.NoError(t, err)
	assert.Equal(t, "uncommitted", updated.Objective)
}

// Service over an in-memory database (where ReadDB falls back to WriteDB) works cleanly.
func TestServiceWorksWithMemoryDBFallback(t *testing.T) {
	t.Parallel()

	pool, err := sqlite.OpenDB(t.Context(), sqlite.Config{Path: ":memory:"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })

	require.Same(t, pool.WriteDB(), pool.ReadDB())
	require.NoError(t, Migrate(t.Context(), pool.WriteDB()))

	clock := &fakeClock{now: t0}
	n := 0
	ids := func(prefix string) string {
		n++

		return fmt.Sprintf("%s_%04d", prefix, n)
	}

	svc := New(pool.WriteDB(), clock, ids, WithReadDB(pool.ReadDB()))

	run, err := svc.CreateRun(t.Context(), NewRun{Objective: "in-memory run", CreatedBy: "owner"})
	require.NoError(t, err)

	got, err := svc.GetRun(t.Context(), run.ID)
	require.NoError(t, err)
	assert.Equal(t, "in-memory run", got.Objective)

	_, err = svc.Inbox().List(t.Context(), inboxstore.Filter{}, "", 10)
	require.NoError(t, err)
}
