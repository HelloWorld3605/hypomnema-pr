package subscription_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

func TestSubscriptionLimitHistoryRecordsChangesFromBothSources(t *testing.T) {
	w := newClaudeWorld(t)
	ids := w.loginN(2)
	accountID := w.account("history-session")
	other := ids[0]
	if other == accountID {
		other = ids[1]
	}

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	gateway := modelgateway.New(db, w.clock, platform.NewID, nil, nil)
	startLimitHistory(t, w.subs, gateway.RecordLimitReading)

	var calls atomic.Int32
	var used atomic.Int32
	used.Store(10)
	w.oauth.answerUsage(func(rw http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = fmt.Fprintf(rw, `{"five_hour":{"utilization":%d},"seven_day":{"utilization":10},
			"email":"private@example.test","token":"private-token","ignored":"raw-response-only"}`, used.Load())
	})
	for _, value := range []int32{10, 10, 25} {
		used.Store(value)
		_, err = w.subs.Limits(t.Context(), accountID, true)
		require.NoError(t, err)
		w.clock.advance(time.Second)
	}
	_, err = w.subs.Limits(t.Context(), accountID, false)
	require.NoError(t, err)
	assert.EqualValues(t, 3, calls.Load(), "history does not ask the vendor or record cache hits")

	reset := w.clock.Now().Add(time.Hour)
	answer := http.Header{"Authorization": {"Bearer private-token"}, "X-Raw-Answer": {"raw-response-only"}}
	for _, reading := range []struct {
		accountID string
		part      string
		resetAt   time.Time
	}{
		{accountID, "0.5", reset},
		{accountID, "0.5", reset},
		{accountID, "0.5", reset.Add(time.Second)},
		{accountID, "0.5", reset.Add(time.Hour)},
		{accountID, "0.99", reset.Add(time.Hour)},
		{other, "0.99", reset.Add(time.Hour)},
	} {
		answer.Set("Anthropic-Ratelimit-Unified-5h-Utilization", reading.part)
		answer.Set("Anthropic-Ratelimit-Unified-5h-Reset", strconv.FormatInt(reading.resetAt.Unix(), 10))
		w.subs.NoteAnswer("claude", reading.accountID, answer)
		w.clock.advance(time.Second)
	}

	type row struct {
		account, window string
		percent         float64
		reset, read     int64
	}

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		rows, err := db.QueryContext(t.Context(), `SELECT * FROM subscription_limit_readings ORDER BY rowid`)
		if !assert.NoError(c, err) {
			return
		}
		defer func() { _ = rows.Close() }()

		var got []row
		for rows.Next() {
			var r row
			var resetAt *int64
			if !assert.NoError(c, rows.Scan(&r.account, &r.window, &r.percent, &resetAt, &r.read)) {
				return
			}
			if resetAt != nil {
				r.reset = *resetAt
			}
			got = append(got, r)
		}
		assert.NoError(c, rows.Err())
		assert.Equal(c, []row{
			{accountID, "5 hours", 10, 0, t0.UnixMilli()},
			{accountID, "week", 10, 0, t0.UnixMilli()},
			{accountID, "5 hours", 25, 0, t0.Add(2 * time.Second).UnixMilli()},
			{accountID, "5 hours", 50, reset.Add(time.Second).UnixMilli(), t0.Add(3 * time.Second).UnixMilli()},
			{accountID, "5 hours", 50, reset.Add(time.Hour).UnixMilli(), t0.Add(6 * time.Second).UnixMilli()},
			{accountID, "5 hours", 99, reset.Add(time.Hour).UnixMilli(), t0.Add(7 * time.Second).UnixMilli()},
			{other, "5 hours", 99, reset.Add(time.Hour).UnixMilli(), t0.Add(8 * time.Second).UnixMilli()},
		}, got)
	}, 2*time.Second, 10*time.Millisecond)

	assert.Equal(t, accountID, w.account("history-session"), "history does not put the home account in reserve")
}

func TestSubscriptionLimitsReturnWhileHistoryWriteIsBlockedAndCanRetry(t *testing.T) {
	w := newClaudeWorld(t)
	account, err := w.login()
	require.NoError(t, err)
	w.oauth.answerUsage(func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = rw.Write([]byte(`{"five_hour":{"utilization":10}}`))
	})

	started := make(chan struct{})
	release := make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	retried := make(chan subscription.Window, 2)
	var attempts int
	startLimitHistory(t, w.subs, func(_ context.Context, _, name string, used float64, reset, _ time.Time) error {
		attempts++
		if attempts == 1 {
			close(started)
			<-release

			return errors.New("history unavailable")
		}

		retried <- subscription.Window{Name: name, UsedPercent: used, ResetsAt: reset}

		return nil
	})

	for i := range 2 {
		result := make(chan error, 1)
		go func() {
			_, err := w.subs.Limits(t.Context(), account.ID, true)
			result <- err
		}()
		select {
		case err := <-result:
			require.NoError(t, err, "limits call %d", i+1)
		case <-time.After(time.Second):
			t.Fatalf("limits call %d waited on the store", i+1)
		}
		if i == 0 {
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("the first write never started")
			}
		}
	}
	unblock.Do(func() { close(release) })

	select {
	case window := <-retried:
		assert.Equal(t, subscription.Window{Name: "5 hours", UsedPercent: 10}, window)
	case <-time.After(time.Second):
		t.Fatal("the failed value was never retried")
	}
	assert.Len(t, w.logs.events("subscription.limit_history_write_failed"), 1)
}

func TestSubscriptionLimitHistoryDropsReadingsWhenItsQueueIsFull(t *testing.T) {
	w := newClaudeWorld(t)
	account, err := w.login()
	require.NoError(t, err)

	started := make(chan struct{})
	release := make(chan struct{})
	var once, unblock sync.Once
	defer unblock.Do(func() { close(release) })
	startLimitHistory(t, w.subs, func(context.Context, string, string, float64, time.Time, time.Time) error {
		once.Do(func() { close(started) })
		<-release

		return nil
	})

	answer := http.Header{}
	answer.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.5")
	w.subs.NoteAnswer("claude", account.ID, answer)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("the first write never started")
	}

	// The writer is held, so the queue fills and the rest must be dropped without waiting.
	noted := make(chan struct{})
	go func() {
		defer close(noted)
		for range 500 {
			w.subs.NoteAnswer("claude", account.ID, answer)
		}
	}()
	select {
	case <-noted:
	case <-time.After(time.Second):
		t.Fatal("an answer waited on a full history queue")
	}
	unblock.Do(func() { close(release) })

	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Len(c, w.logs.events("subscription.limit_history_queue_full"), 1, "drops are logged once a minute")
	}, 2*time.Second, 10*time.Millisecond)
}

func startLimitHistory(t *testing.T, s *subscription.Service, write subscription.LimitReadingWriter) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := s.StartLimitHistory(ctx, write)
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// Scenario (issues #1826, #1838, TestAClaudeWeekResetKeepsVendorPrecisionAcrossARestart): a reading already
// in-flight or queued just before the control plane stops was dropped when shutdown canceled the recorder's
// context, so after the restart the used-up week was not known and a request reached Anthropic. The recorder
// finishes the in-flight reading and writes what is already queued before it stops.
func TestLimitHistoryWritesQueuedReadingsWhenItStops(t *testing.T) {
	w := newClaudeWorld(t)
	w.loginN(1)
	accountID := w.account("history-stop")

	var used atomic.Int32
	w.oauth.answerUsage(func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(rw, `{"five_hour":{"utilization":%d},"seven_day":{"utilization":10}}`, used.Load())
	})

	firstWrite := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var written []string
	write := func(writeCtx context.Context, _, window string, usedPercent float64, _, _ time.Time) error {
		once.Do(func() {
			close(firstWrite)
			<-release
		})
		if err := writeCtx.Err(); err != nil {
			return err
		}
		mu.Lock()
		written = append(written, fmt.Sprintf("%s:%.0f", window, usedPercent))
		mu.Unlock()

		return nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := w.subs.StartLimitHistory(ctx, write)

	used.Store(10)
	_, err := w.subs.Limits(t.Context(), accountID, true)
	require.NoError(t, err)
	<-firstWrite

	used.Store(55)
	w.clock.advance(time.Second)
	_, err = w.subs.Limits(t.Context(), accountID, true)
	require.NoError(t, err)

	cancel()
	close(release)
	<-done

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"5 hours:10", "week:10", "5 hours:55", "week:10"}, written,
		"both the in-flight reading and the reading queued before the stop are written")
}

// Scenario (issue #1835): a 50%, 51%, 50% reading sequence where the final reset
// is 750ms later than the first must NOT mutate the first 50% row; only the
// newest row is checked for utilization and tolerance before updating.
func TestLimitHistoryUpdateOnlyChecksNewestRow(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	w := newClaudeWorld(t)
	gateway := modelgateway.New(db, w.clock, platform.NewID, nil, nil)

	reset := t0.Add(time.Hour)
	require.NoError(t, gateway.RecordLimitReading(t.Context(), "acc_1", subscription.WindowFiveHours, 50, reset, t0))
	require.NoError(t, gateway.RecordLimitReading(t.Context(), "acc_1", subscription.WindowFiveHours, 51, reset,
		t0.Add(time.Second)))
	require.NoError(t, gateway.RecordLimitReading(t.Context(), "acc_1", subscription.WindowFiveHours, 50,
		reset.Add(750*time.Millisecond), t0.Add(2*time.Second)))

	type row struct {
		percent float64
		reset   int64
		read    int64
	}

	rows, err := db.QueryContext(t.Context(),
		`SELECT used_percent, resets_at, read_at FROM subscription_limit_readings ORDER BY rowid`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()

	var got []row
	for rows.Next() {
		var r row
		require.NoError(t, rows.Scan(&r.percent, &r.reset, &r.read))
		got = append(got, r)
	}
	require.NoError(t, rows.Err())

	assert.Equal(t, []row{
		{50, reset.UnixMilli(), t0.UnixMilli()},
		{51, reset.UnixMilli(), t0.Add(time.Second).UnixMilli()},
		{50, reset.Add(750 * time.Millisecond).UnixMilli(), t0.Add(2 * time.Second).UnixMilli()},
	}, got, "the earlier 50% row must keep its original reset when a 51% row sits between them")
}

// Scenario (issue #1835): when the latest provider read omits the weekly window,
// restarting must not restore a stale exhausted weekly window from an older read.
// By contrast, when the weekly window stays present and unchanged at 100%,
// restarting still restores it even if the 5-hour window changed more recently.
func TestRestoreDoesNotResurrectOmittedExhaustedWeeklyWindow(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	w := newClaudeWorld(t)
	ids := w.loginN(2)
	omittedID, keptID := ids[0], ids[1]
	gateway := modelgateway.New(db, w.clock, platform.NewID, nil, nil)

	ctx, cancel := context.WithCancel(t.Context())
	done := w.subs.StartLimitHistory(ctx, gateway.RecordLimitReading)

	now := w.clock.Now()
	weekReset := now.Add(4 * 24 * time.Hour)

	// Both accounts start with an exhausted weekly window.
	w.subs.NoteAnswer("claude", omittedID, claudeWindows(now, 0.2, 2*time.Hour, 1, 4*24*time.Hour))
	w.subs.NoteAnswer("claude", keptID, claudeWindows(now, 0.2, 2*time.Hour, 1, 4*24*time.Hour))

	w.clock.advance(time.Minute)
	later := w.clock.Now()

	// omittedID's latest provider read omits the weekly window.
	only5h := http.Header{}
	only5h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.3")
	only5h.Set("Anthropic-Ratelimit-Unified-5h-Reset", strconv.FormatInt(later.Add(2*time.Hour).Unix(), 10))
	w.subs.NoteAnswer("claude", omittedID, only5h)

	// keptID's latest provider read changes 5h but keeps week exhausted with the same reset.
	w.subs.NoteAnswer("claude", keptID, claudeWindows(later, 0.0, 5*time.Hour, 1, weekReset.Sub(later)))

	cancel()
	<-done

	stored, err := gateway.StoredLimitReadings(t.Context())
	require.NoError(t, err)

	restored := make([]subscription.LimitReading, 0, len(stored))
	for _, r := range stored {
		restored = append(restored, subscription.LimitReading{
			AccountID: r.AccountID, WindowName: r.WindowName, UsedPercent: r.UsedPercent,
			ResetsAt: r.ResetsAt, ReadAt: r.ReadAt,
		})
	}

	fresh := newClaudeWorld(t)
	fresh.clock.advance(time.Minute)
	freshIDs := fresh.loginN(2)
	// Map stored IDs to fresh world IDs.
	for i := range restored {
		if restored[i].AccountID == omittedID {
			restored[i].AccountID = freshIDs[0]
		} else if restored[i].AccountID == keptID {
			restored[i].AccountID = freshIDs[1]
		}
	}
	fresh.subs.RestoreLimitReadings(restored)

	gotOmitted, err := fresh.subs.Get(t.Context(), freshIDs[0])
	require.NoError(t, err)
	assert.Nil(t, gotOmitted.CoolingUntil, "omitted weekly window must not be restored as exhausted")

	gotKept, err := fresh.subs.Get(t.Context(), freshIDs[1])
	require.NoError(t, err)
	require.NotNil(t, gotKept.CoolingUntil, "unchanged exhausted weekly window must still be restored")
	assert.Equal(t, weekReset, *gotKept.CoolingUntil)
}

func TestLoadLimitHistoryRestoresReadingsAndIgnoresLoaderError(t *testing.T) {
	t.Parallel()

	w := newClaudeWorld(t)
	id := w.loginN(1)[0]
	resetAt := w.clock.Now().Add(2 * time.Hour)

	// Loader errors must not panic or block startup.
	w.subs.LoadLimitHistory(t.Context(), func(context.Context) ([]subscription.LimitReading, error) {
		return nil, errors.New("boom")
	})

	w.subs.LoadLimitHistory(t.Context(), func(context.Context) ([]subscription.LimitReading, error) {
		return []subscription.LimitReading{{
			AccountID:   id,
			WindowName:  "5 hours",
			UsedPercent: 100,
			ResetsAt:    resetAt,
			ReadAt:      w.clock.Now(),
		}}, nil
	})

	got, err := w.subs.Get(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, got.CoolingUntil)
	assert.Equal(t, resetAt, *got.CoolingUntil)
}
