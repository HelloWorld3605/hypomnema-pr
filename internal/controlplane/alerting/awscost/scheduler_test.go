package awscost_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting"
	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting/awscost"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// These tests run the source registered in the alerting core, in a synctest bubble whose clock the core, the store
// and the source all read: days go by in no time. Cost Explorer is a stub at the SDK's boundary.

// owner keeps the titles of the cards the owner was sent.
type owner struct {
	mu     sync.Mutex
	titles []string
}

func (o *owner) TellOwner(_ context.Context, _, _, title, _ string) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.titles = append(o.titles, title)
}

func (o *owner) told() []string {
	o.mu.Lock()
	defer o.mu.Unlock()

	return append([]string(nil), o.titles...)
}

type scheduled struct {
	t     *testing.T
	start time.Time
	store *alertingstore.Store
	ce    *stubClient
	owner *owner
}

// runScheduled registers the source in the core and runs it until the test ends.
func runScheduled(t *testing.T) *scheduled {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	var ids atomic.Int64

	store := alertingstore.New(db, platform.SystemClock{}, func(prefix string) string {
		return fmt.Sprintf("%s_%04d", prefix, ids.Add(1))
	}, func() {})
	s := &scheduled{t: t, start: time.Now(), store: store, ce: newStub(), owner: &owner{}}

	registry := alerting.NewRegistry()
	require.NoError(t, awscost.Register(registry, awscost.New(awscost.Config{
		Store: store, Accounts: bothAccounts, Client: s.ce.client,
	})))

	a := alerting.New(alerting.Config{
		Store: store, Registry: registry,
		Destinations: []alerting.Destination{alerting.NewOwnerCard(s.owner, "bot_main", nil)},
	})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		a.Run(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	return s
}

func (s *scheduled) set(enabled bool, connection string) {
	s.t.Helper()

	require.NoError(s.t, s.store.SetSource(s.t.Context(), alertingstore.SourceSettings{
		Name: awscost.Name, Enabled: enabled, Connection: connection,
	}))
}

// after waits until d after the start, and until every goroutine waits.
func (s *scheduled) after(d time.Duration) {
	time.Sleep(time.Until(s.start.Add(d)))
	synctest.Wait()
}

func (s *scheduled) open() []string {
	s.t.Helper()

	open, err := s.store.ListOpen(s.t.Context(), awscost.Name)
	require.NoError(s.t, err)

	var out []string
	for _, f := range open {
		out = append(out, f.Subject+" "+f.Rule)
	}

	return out
}

// risingEC2 is a bill whose EC2 cost doubled three days before the bubble's start and stays up.
func risingEC2(start time.Time) *bill {
	b := &bill{}
	today := start.UTC().Truncate(24 * time.Hour)
	b.daily(ec2, 10, today.AddDate(0, 0, -60), today.AddDate(0, 0, -5))
	b.daily(ec2, 20, today.AddDate(0, 0, -4), today.AddDate(0, 0, 30))

	return b
}

// Scenario: the source is registered with the core and read once a day. Switched on without a Connection, it asks
// Cost Explorer nothing; with one, it is read once a day, and its rise is told once, not every day. That a source
// switched off is never read is the core's (TestTheSchedulerReadsTheSwitchedOnSourcesOnTheirInterval); what each
// read asks is TestTheFirstReadAsksForThirtyDaysInOneRequest's.
func TestTheSourceIsReadDailyOnlyWithAConnection(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := runScheduled(t)
		s.ce.setBill(mainAccount, risingEC2(s.start))

		s.set(true, "")
		s.after(24 * time.Hour)
		assert.Zero(t, s.ce.asked(), "a source without a Connection is not read")

		s.set(true, mainConn)
		s.after(48 * time.Hour)
		require.Equal(t, 1, s.ce.asked(), "read once in its first day")

		s.after(72 * time.Hour)
		assert.Equal(t, 2, s.ce.asked(), "then once a day")
		assert.Equal(t, []string{mainAccount + "/" + ec2 + " daily-rise"}, s.open())
		assert.Len(t, s.owner.told(), 1, "a rise is told once, not every day")
	})
}

// Scenario: a read that fails opens its own finding, and the owner is told; what the last data showed stays open.
// The next day's read succeeds and the failed read's finding resolves, told once.
func TestAFailedReadIsItsOwnFindingUntilAReadSucceeds(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := runScheduled(t)
		s.ce.setBill(mainAccount, risingEC2(s.start))
		s.set(true, mainConn)

		rise := mainAccount + "/" + ec2 + " daily-rise"

		s.after(24 * time.Hour)
		require.Equal(t, []string{rise}, s.open())

		good, err := s.store.GetSource(t.Context(), awscost.Name)
		require.NoError(t, err)
		require.NotNil(t, good.LastCollectedAt, "the first read succeeded")

		s.ce.fail(mainAccount, errors.New("connection reset by peer"))
		s.after(48 * time.Hour)
		assert.ElementsMatch(t, []string{rise, mainAccount + " read-failed"}, s.open(), "the rise stays open")
		assert.Contains(t, s.owner.told(), "Warning: AWS cost of account "+mainAccount+" was not read")

		// The failed read is not a read that succeeded (review of PR #1778): the last one stays the first day's.
		afterFailure, err := s.store.GetSource(t.Context(), awscost.Name)
		require.NoError(t, err)
		assert.Equal(t, good.LastCollectedAt, afterFailure.LastCollectedAt, "a failed read is not the last good one")

		s.ce.fail(mainAccount, nil)
		s.after(72 * time.Hour)
		assert.Equal(t, []string{rise}, s.open(), "a read that succeeds resolves the failed read")

		recovered, err := s.store.GetSource(t.Context(), awscost.Name)
		require.NoError(t, err)
		require.NotNil(t, recovered.LastCollectedAt)
		assert.True(t, recovered.LastCollectedAt.After(*good.LastCollectedAt), "the read that succeeded is recorded")
		assert.Contains(t, s.owner.told(), "Resolved (was Warning): AWS cost of account "+mainAccount+" was not read")
	})
}

// Scenario: the owner switches the source from account A's Connection to account B's while A is being read. A's
// read ends after the switch: B is not recorded as read, since nothing of B was (review of #1778).
func TestASwitchDuringAReadRecordsNothingForTheNewConnection(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := runScheduled(t)
		s.ce.setBill(mainAccount, risingEC2(s.start))
		release := s.ce.holdRequests()
		s.set(true, mainConn)

		s.after(24 * time.Hour)
		require.Equal(t, 1, s.ce.asked(), "A's read is under way")

		s.set(true, otherConn)
		release()
		synctest.Wait()

		got, err := s.store.GetSource(t.Context(), awscost.Name)
		require.NoError(t, err)
		assert.Equal(t, otherConn, got.Connection)
		assert.Nil(t, got.LastCollectedAt, "B was never read")

		costs, err := s.store.Costs(t.Context(), "aws-cost:"+otherAccount, "2000-01-01", "2100-01-01")
		require.NoError(t, err)
		assert.Empty(t, costs)
	})
}

// Scenario: account A's read fails and its finding opens; the owner switches the source to account B, whose read
// succeeds. A's failed read stays open and is never told as resolved: nothing of A was read (review of #1778).
func TestAReadOfAnotherAccountResolvesNothingOfTheFirst(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := runScheduled(t)
		s.ce.fail(mainAccount, errors.New("connection reset by peer"))
		flat := &bill{}
		today := s.start.UTC().Truncate(24 * time.Hour)
		flat.daily(s3, 3, today.AddDate(0, 0, -60), today.AddDate(0, 0, 30))
		s.ce.setBill(otherAccount, flat)
		s.set(true, mainConn)

		failed := mainAccount + " read-failed"

		s.after(24 * time.Hour)
		require.Equal(t, []string{failed}, s.open())

		s.set(true, otherConn)
		s.after(48 * time.Hour)
		require.Equal(t, 2, s.ce.asked(), "B was read")
		assert.Equal(t, []string{failed}, s.open(), "A's failed read stays open")
		assert.NotContains(t, s.owner.told(), "Resolved (was Warning): AWS cost of account "+mainAccount+" was not read")
	})
}
