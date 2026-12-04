package alertingstore_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *fakeClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

type fixture struct {
	db    *sql.DB
	clock *fakeClock
	store *alertingstore.Store
}

func newFixture(t *testing.T) fixture {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	var ids atomic.Int64

	clock := &fakeClock{now: time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)}
	newID := func(prefix string) string { return fmt.Sprintf("%s_%06d", prefix, ids.Add(1)) }

	return fixture{
		db: db, clock: clock, store: alertingstore.New(db, clock, newID, func() {}),
	}
}

var ec2Rise = alertingstore.Fingerprint{Source: "aws-cost", Subject: "Amazon EC2", Rule: "daily-rise"}

func observation(fp alertingstore.Fingerprint, severity alertingstore.Severity) alertingstore.Observation {
	return alertingstore.Observation{
		Fingerprint: fp, Title: fp.Subject + " costs more", Severity: severity,
		Labels: map[string]string{"service": fp.Subject},
		Blocks: []alertingstore.Block{
			{Kind: alertingstore.BlockText, Text: "Daily cost rose for 3 days."},
			{Kind: alertingstore.BlockTable, Headers: []string{"day", "USD"}, Rows: [][]string{{"2026-12-02", "41.20"}}},
			{Kind: alertingstore.BlockLink, URL: "https://console.aws.amazon.com/cost-management/", Name: "Cost Explorer"},
			{Kind: alertingstore.BlockFile, Name: "costs.csv", Content: "day,usd\n2026-12-02,41.20\n"},
		},
	}
}

// Scenario: a condition seen again updates its one open finding, and a resolve keeps it as history; the next time
// the condition is seen opens a new episode, a new row.
func TestAFingerprintHasOneOpenFindingAndKeepsItsHistory(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	first, opened, err := f.store.Observe(ctx, observation(ec2Rise, alertingstore.SeverityWarning),
		alertingstore.StatePending)
	require.NoError(t, err)
	assert.True(t, opened)
	assert.Equal(t, alertingstore.StatePending, first.State)
	assert.Equal(t, f.clock.Now(), first.StartsAt)
	assert.Nil(t, first.EndsAt)
	assert.Equal(t, observation(ec2Rise, alertingstore.SeverityWarning).Blocks, first.Blocks, "blocks round-trip")
	assert.Equal(t, map[string]string{"service": "Amazon EC2"}, first.Labels)

	f.clock.advance(time.Hour)

	again, opened, err := f.store.Observe(ctx, observation(ec2Rise, alertingstore.SeverityCritical),
		alertingstore.StateFiring)
	require.NoError(t, err)
	assert.False(t, opened, "the open finding is updated")
	assert.Equal(t, first.ID, again.ID)
	assert.Equal(t, alertingstore.SeverityCritical, again.Severity)
	assert.Equal(t, alertingstore.StatePending, again.State, "an update leaves the state to SetState")
	assert.Equal(t, first.StartsAt, again.StartsAt)
	assert.Equal(t, f.clock.Now(), again.LastSeenAt)

	require.NoError(t, f.store.SetState(ctx, first.ID, alertingstore.StatePending, alertingstore.StateFiring))
	require.ErrorIs(t, f.store.SetState(ctx, first.ID, alertingstore.StatePending, alertingstore.StateRecovering),
		storeerr.ErrConflict, "a move from a state the finding left is refused")
	require.NoError(t, f.store.RecordNotice(ctx, first.ID, alertingstore.SeverityCritical))

	f.clock.advance(time.Hour)
	require.NoError(t, f.store.Resolve(ctx, first.ID))
	require.ErrorIs(t, f.store.Resolve(ctx, first.ID), storeerr.ErrConflict)
	require.ErrorIs(t, f.store.Resolve(ctx, "fnd_missing"), storeerr.ErrNotFound)

	_, err = f.store.OpenFinding(ctx, ec2Rise)
	require.ErrorIs(t, err, storeerr.ErrNotFound)

	f.clock.advance(time.Hour)

	second, opened, err := f.store.Observe(ctx, observation(ec2Rise, alertingstore.SeverityWarning),
		alertingstore.StateFiring)
	require.NoError(t, err)
	assert.True(t, opened, "a resolved finding is not reopened")
	assert.NotEqual(t, first.ID, second.ID)
	assert.Equal(t, alertingstore.StateFiring, second.State)

	resolved, err := f.store.GetFinding(ctx, first.ID)
	require.NoError(t, err)
	assert.Equal(t, alertingstore.StateResolved, resolved.State)
	require.NotNil(t, resolved.EndsAt)
	assert.Equal(t, first.StartsAt.Add(2*time.Hour), *resolved.EndsAt)
	require.NotNil(t, resolved.NotifiedAt, "the notice stays with the history")
	assert.Equal(t, alertingstore.SeverityCritical, resolved.NotifiedSeverity)

	open, err := f.store.ListOpen(ctx, "aws-cost")
	require.NoError(t, err)
	require.Len(t, open, 1)
	assert.Equal(t, second.ID, open[0].ID)

	recent, err := f.store.ListRecent(ctx, "", 10)
	require.NoError(t, err)
	require.Len(t, recent, 2)
	assert.Equal(t, []string{second.ID, first.ID}, []string{recent[0].ID, recent[1].ID}, "the newest first")
}

// Scenario: many calls observe one new condition at once; one row opens and every call returns it.
func TestConcurrentObservationsOpenOneFinding(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	const callers = 8

	var (
		wg     sync.WaitGroup
		opened atomic.Int64
		ids    sync.Map
		errs   = make(chan error, callers)
	)

	for range callers {
		wg.Go(func() {
			found, isNew, err := f.store.Observe(ctx, observation(ec2Rise, alertingstore.SeverityWarning),
				alertingstore.StatePending)
			errs <- err

			if isNew {
				opened.Add(1)
			}

			ids.Store(found.ID, true)
		})
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	assert.Equal(t, int64(1), opened.Load(), "one call opened the finding")

	var distinct int

	ids.Range(func(any, any) bool { distinct++; return true })
	assert.Equal(t, 1, distinct, "every call saw the same finding")

	var rows int
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM alerting_findings`).Scan(&rows))
	assert.Equal(t, 1, rows)
}

// Scenario: what a rule cannot store is refused before it reaches the database.
func TestAnIncompleteObservationIsRefused(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	for name, tc := range map[string]struct {
		o     alertingstore.Observation
		state alertingstore.State
	}{
		"no rule": {
			alertingstore.Observation{Fingerprint: alertingstore.Fingerprint{Source: "s", Subject: "x"}, Severity: "info"},
			alertingstore.StatePending,
		},
		"unknown severity": {alertingstore.Observation{Fingerprint: ec2Rise, Severity: "page"}, alertingstore.StatePending},
		"opened resolved":  {observation(ec2Rise, alertingstore.SeverityInfo), alertingstore.StateResolved},
		"empty block": {alertingstore.Observation{
			Fingerprint: ec2Rise, Severity: alertingstore.SeverityInfo,
			Blocks: []alertingstore.Block{{Kind: alertingstore.BlockTable}},
		}, alertingstore.StatePending},
	} {
		_, _, err := f.store.Observe(ctx, tc.o, tc.state)
		require.ErrorIs(t, err, storeerr.ErrInvalid, name)
	}

	require.ErrorIs(t, f.store.SetState(ctx, "fnd_x", alertingstore.StateFiring, alertingstore.StateResolved),
		storeerr.ErrInvalid, "resolving is Resolve")
}

// Scenario: storing the same answer twice leaves the same rows; a failed read marks the days it could not refresh
// stale, and the next answer clears the mark; a range returns its days, both ends included.
func TestCostsUpsertIdempotentlyAndKeepTheirStaleMark(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	var month []alertingstore.Cost
	for d := 1; d <= 30; d++ {
		month = append(month,
			alertingstore.Cost{Day: fmt.Sprintf("2026-11-%02d", d), Service: "Amazon EC2", Amount: 10 + float64(d), Unit: "USD"},
			alertingstore.Cost{Day: fmt.Sprintf("2026-11-%02d", d), Service: "Amazon S3", Amount: 1.25, Unit: "USD"})
	}

	require.NoError(t, f.store.UpsertCosts(ctx, "aws-cost", month))
	require.NoError(t, f.store.UpsertCosts(ctx, "aws-cost", month))

	all, err := f.store.Costs(ctx, "aws-cost", "2026-11-01", "2026-11-30")
	require.NoError(t, err)
	assert.Len(t, all, 60, "a second store of the same answer adds no row")

	week, err := f.store.Costs(ctx, "aws-cost", "2026-11-10", "2026-11-16")
	require.NoError(t, err)
	require.Len(t, week, 14)
	assert.Equal(t, "2026-11-10", week[0].Day)
	assert.Equal(t, "Amazon EC2", week[0].Service)
	assert.InDelta(t, 20.0, week[0].Amount, 1e-9)
	assert.Equal(t, "2026-11-16", week[13].Day)
	assert.Equal(t, f.clock.Now(), week[0].ReadAt)

	other, err := f.store.Costs(ctx, "other", "2026-11-01", "2026-11-30")
	require.NoError(t, err)
	assert.Empty(t, other, "a source reads only its own answers")

	marked, err := f.store.MarkCostsStale(ctx, "aws-cost", "2026-11-29", "2026-11-30")
	require.NoError(t, err)
	assert.Equal(t, 4, marked)

	tail, err := f.store.Costs(ctx, "aws-cost", "2026-11-28", "2026-11-30")
	require.NoError(t, err)
	require.Len(t, tail, 6)
	assert.False(t, tail[0].Stale, "a day outside the failed read stays fresh")
	assert.True(t, tail[2].Stale)
	assert.InDelta(t, 39.0, tail[2].Amount, 1e-9, "a stale row keeps the last answer: missing is never zero")

	f.clock.advance(24 * time.Hour)
	require.NoError(t, f.store.UpsertCosts(ctx, "aws-cost", []alertingstore.Cost{
		{Day: "2026-11-30", Service: "Amazon EC2", Amount: 41, Unit: "USD"},
	}))

	tail, err = f.store.Costs(ctx, "aws-cost", "2026-11-30", "2026-11-30")
	require.NoError(t, err)
	require.Len(t, tail, 2)
	assert.False(t, tail[0].Stale, "a fresh answer clears the mark")
	assert.InDelta(t, 41.0, tail[0].Amount, 1e-9)
	assert.Equal(t, f.clock.Now(), tail[0].ReadAt)
	assert.True(t, tail[1].Stale, "the service not in the answer stays stale")

	require.ErrorIs(t, f.store.UpsertCosts(ctx, "aws-cost", []alertingstore.Cost{
		{Day: "30/11/2026", Service: "Amazon EC2", Unit: "USD"},
	}), storeerr.ErrInvalid)
	_, err = f.store.Costs(ctx, "aws-cost", "2026-11", "2026-12")
	require.ErrorIs(t, err, storeerr.ErrInvalid)
}

// Scenario: the owner's settings of a source round-trip and leave its counters; the paid requests of a day stop at
// the cap, even under concurrent calls, and start again the next day; a Bot's wake-up is taken at most once per
// interval.
func TestSourceSettingsAndCountersRoundTrip(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	_, err := f.store.GetSource(ctx, "aws-cost")
	require.ErrorIs(t, err, storeerr.ErrNotFound)

	_, err = f.store.TakePaidRequest(ctx, "aws-cost", 20)
	require.ErrorIs(t, err, storeerr.ErrNotFound, "a source never set has no counter")

	set := alertingstore.SourceSettings{
		Name: "aws-cost", Enabled: true, Connection: "aws:main-read", Bot: orchestration.DefaultBotID,
	}
	require.NoError(t, f.store.SetSource(ctx, set))

	got, err := f.store.GetSource(ctx, "aws-cost")
	require.NoError(t, err)
	assert.Equal(t, set, got.SourceSettings)
	assert.Zero(t, got.PaidRequests)
	assert.Nil(t, got.LastWokeAt)
	assert.Nil(t, got.LastCollectedAt)

	require.Error(t, f.store.SetSource(ctx, alertingstore.SourceSettings{Name: "aws-cost", Bot: "bot_missing"}),
		"a source wakes only a Bot that exists")

	const limit = 20

	var (
		wg    sync.WaitGroup
		taken atomic.Int64
		errs  = make(chan error, limit+5)
	)

	for range limit + 5 {
		wg.Go(func() {
			ok, err := f.store.TakePaidRequest(ctx, "aws-cost", limit)
			errs <- err

			if ok {
				taken.Add(1)
			}
		})
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	assert.Equal(t, int64(limit), taken.Load(), "no more than the cap a day")

	f.clock.advance(15 * time.Hour)
	ok, err := f.store.TakePaidRequest(ctx, "aws-cost", limit)
	require.NoError(t, err)
	assert.True(t, ok, "a new day starts the count again")

	woke, err := f.store.TakeWake(ctx, "aws-cost", time.Hour)
	require.NoError(t, err)
	assert.True(t, woke)

	f.clock.advance(59 * time.Minute)
	woke, err = f.store.TakeWake(ctx, "aws-cost", time.Hour)
	require.NoError(t, err)
	assert.False(t, woke, "within the interval")

	f.clock.advance(time.Minute)
	woke, err = f.store.TakeWake(ctx, "aws-cost", time.Hour)
	require.NoError(t, err)
	assert.True(t, woke, "after the interval")

	collected := f.clock.Now().Add(-time.Minute)
	require.NoError(t, f.store.RecordCollected(ctx, "aws-cost", set.Connection, collected))
	require.ErrorIs(t, f.store.RecordCollected(ctx, "nope", set.Connection, collected), storeerr.ErrNotFound)

	set.Enabled = false
	set.Bot = ""
	require.NoError(t, f.store.SetSource(ctx, set))

	sources, err := f.store.ListSources(ctx)
	require.NoError(t, err)
	require.Len(t, sources, 1)
	got = sources[0]
	assert.Equal(t, set, got.SourceSettings)
	assert.Equal(t, 1, got.PaidRequests, "settings leave the counters")
	assert.Equal(t, "2026-12-04", got.PaidDay)
	require.NotNil(t, got.LastWokeAt)
	assert.Equal(t, f.clock.Now(), *got.LastWokeAt)
	require.NotNil(t, got.LastCollectedAt)
	assert.Equal(t, collected, *got.LastCollectedAt)
}

// Scenario: with 10,000 findings stored, observing a condition and listing what is open stay quick; the times are
// logged (issue #1757).
func TestTheStoreStaysQuickWithTenThousandFindings(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	const findings = 10_000

	start := time.Now()
	seedFindings(t, f.db, findings)
	t.Logf("%d made-up findings written, half resolved: %s", findings, time.Since(start))

	start = time.Now()
	_, opened, err := f.store.Observe(ctx, observation(alertingstore.Fingerprint{
		Source: "aws-cost", Subject: "service-2500", Rule: "daily-rise",
	}, alertingstore.SeverityCritical), alertingstore.StateFiring)
	require.NoError(t, err)
	assert.False(t, opened)
	t.Logf("one observation among %d findings: %s", findings, time.Since(start))

	start = time.Now()
	open, err := f.store.ListOpen(ctx, "aws-cost")
	require.NoError(t, err)
	assert.Len(t, open, findings/2)
	t.Logf("%d open findings listed: %s", len(open), time.Since(start))

	start = time.Now()
	recent, err := f.store.ListRecent(ctx, "", 50)
	require.NoError(t, err)
	assert.Len(t, recent, 50)
	t.Logf("the 50 most recent listed: %s", time.Since(start))
}

// seedFindings writes n made-up findings over n/2 fingerprints of aws-cost, each with a resolved episode and an open
// one, in one transaction.
func seedFindings(t *testing.T, db *sql.DB, n int) {
	t.Helper()

	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	insert, err := tx.PrepareContext(ctx, `INSERT INTO alerting_findings (id, source, subject, rule, title, severity,
		state, starts_at, last_seen_at, ends_at, state_changed_at) VALUES (?, 'aws-cost', ?, 'daily-rise', 'Made up',
		'warning', ?, ?, ?, ?, ?)`)
	require.NoError(t, err)

	defer func() { _ = insert.Close() }()

	for i := range n {
		state, ends := "firing", sql.NullInt64{}
		if i%2 == 0 {
			state, ends = "resolved", sql.NullInt64{Int64: int64(i) + 1, Valid: true}
		}

		_, err = insert.ExecContext(ctx, fmt.Sprintf("fnd_seed_%05d", i), fmt.Sprintf("service-%d", i/2), state,
			int64(i), int64(i), ends, int64(i))
		require.NoError(t, err)
	}

	require.NoError(t, tx.Commit())
}

// Scenario: the paid requests count on the UTC day of the write, not of the caller, so a call that waited past
// midnight counts on the new day; a clock that steps back never sets the count back to the older day, which would
// let the new day count past the cap (review of #1765).
func TestThePaidRequestDayNeverGoesBack(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	require.NoError(t, f.store.SetSource(ctx, alertingstore.SourceSettings{Name: "aws-cost", Enabled: true}))

	const limit = 2

	f.clock.set(time.Date(2026, 12, 3, 23, 59, 0, 0, time.UTC))

	ok, err := f.store.TakePaidRequest(ctx, "aws-cost", limit)
	require.NoError(t, err)
	require.True(t, ok)

	f.clock.set(time.Date(2026, 12, 4, 0, 1, 0, 0, time.UTC))

	for range limit {
		ok, err := f.store.TakePaidRequest(ctx, "aws-cost", limit)
		require.NoError(t, err)
		require.True(t, ok, "the write's day is the new day")
	}

	f.clock.set(time.Date(2026, 12, 3, 23, 59, 30, 0, time.UTC))

	late, err := f.store.TakePaidRequest(ctx, "aws-cost", limit)
	require.NoError(t, err)
	assert.False(t, late, "an older day is refused")

	f.clock.set(time.Date(2026, 12, 4, 0, 2, 0, 0, time.UTC))

	ok, err = f.store.TakePaidRequest(ctx, "aws-cost", limit)
	require.NoError(t, err)
	assert.False(t, ok, "the new day's count stays at the cap")

	got, err := f.store.GetSource(ctx, "aws-cost")
	require.NoError(t, err)
	assert.Equal(t, "2026-12-04", got.PaidDay)
	assert.Equal(t, limit, got.PaidRequests)
}

// Scenario: the end of a source's last read belongs to the Connection it read: switching the source to another
// Connection forgets it, while setting the same Connection again keeps it (review of #1765), and a read of the
// Connection set before that ends after the switch records nothing (review of #1778).
func TestAnotherConnectionForgetsTheLastRead(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	set := alertingstore.SourceSettings{Name: "aws-cost", Enabled: true, Connection: "aws:main-read"}
	require.NoError(t, f.store.SetSource(ctx, set))
	require.NoError(t, f.store.RecordCollected(ctx, "aws-cost", set.Connection, f.clock.Now()))

	set.Enabled = false
	require.NoError(t, f.store.SetSource(ctx, set))

	got, err := f.store.GetSource(ctx, "aws-cost")
	require.NoError(t, err)
	require.NotNil(t, got.LastCollectedAt, "the same Connection keeps its last read")

	set.Connection = "aws:other-read"
	require.NoError(t, f.store.SetSource(ctx, set))

	got, err = f.store.GetSource(ctx, "aws-cost")
	require.NoError(t, err)
	assert.Nil(t, got.LastCollectedAt, "another Connection starts with no read")

	require.NoError(t, f.store.RecordCollected(ctx, "aws-cost", "aws:main-read", f.clock.Now()),
		"a read of the Connection set before ends after the switch")

	got, err = f.store.GetSource(ctx, "aws-cost")
	require.NoError(t, err)
	assert.Nil(t, got.LastCollectedAt, "it records nothing for the new Connection")
}

// Scenario: UpdateSource reads and writes a source's settings in one transaction, starts from zero settings when the
// source does not exist yet, leaves the row untouched when fn returns an error, and serializes concurrent disjoint
// updates so neither overwrites the other.
func TestUpdateSourceReadsAndWritesAtomically(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	_, err := f.store.UpdateSource(ctx, "", func(cur alertingstore.SourceSettings) (alertingstore.SourceSettings, error) {
		return cur, nil
	})
	require.ErrorIs(t, err, storeerr.ErrInvalid)

	created, err := f.store.UpdateSource(ctx, "aws-cost", func(
		cur alertingstore.SourceSettings,
	) (alertingstore.SourceSettings, error) {
		assert.Equal(t, alertingstore.SourceSettings{Name: "aws-cost"}, cur)
		cur.Enabled = true
		cur.Connection = "aws:main-read"

		return cur, nil
	})
	require.NoError(t, err)
	assert.Equal(t, alertingstore.SourceSettings{
		Name: "aws-cost", Enabled: true, Connection: "aws:main-read",
	}, created.SourceSettings)

	abortErr := errors.New("abort update")
	_, err = f.store.UpdateSource(ctx, "aws-cost", func(
		cur alertingstore.SourceSettings,
	) (alertingstore.SourceSettings, error) {
		cur.Connection = "aws:aborted"

		return cur, abortErr
	})
	require.ErrorIs(t, err, abortErr)

	var (
		wg   sync.WaitGroup
		errs = make(chan error, 2)
	)

	wg.Go(func() {
		_, err := f.store.UpdateSource(ctx, "aws-cost", func(
			cur alertingstore.SourceSettings,
		) (alertingstore.SourceSettings, error) {
			cur.Connection = "aws:other-read"

			return cur, nil
		})
		errs <- err
	})

	wg.Go(func() {
		_, err := f.store.UpdateSource(ctx, "aws-cost", func(
			cur alertingstore.SourceSettings,
		) (alertingstore.SourceSettings, error) {
			cur.Bot = orchestration.DefaultBotID

			return cur, nil
		})
		errs <- err
	})

	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	got, err := f.store.GetSource(ctx, "aws-cost")
	require.NoError(t, err)
	assert.Equal(t, alertingstore.SourceSettings{
		Name: "aws-cost", Enabled: true, Connection: "aws:other-read", Bot: orchestration.DefaultBotID,
	}, got.SourceSettings)
}
