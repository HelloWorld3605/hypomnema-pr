package orchestration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Topic-scoped subscribers only wake for commits on their subscribed topics,
// while wildcard Subscribe(ctx) callers remain backward-compatible and wake
// for every commit (issue #1920).
func TestSubscribeTopicsIsolation(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx, cancel := context.WithCancel(t.Context())

	allCh := w.s.Subscribe(ctx)
	orchCh := w.s.SubscribeTopics(ctx, TopicOrchestration)
	schedCh := w.s.SubscribeTopics(ctx, TopicOrchestration, TopicProfiles)
	memCh := w.s.SubscribeTopics(ctx, TopicMemories)
	inboxCh := w.s.SubscribeTopics(ctx, TopicInbox)

	pending := func(ch <-chan struct{}) bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}

	// Commit to Memories wakes TopicMemories and wildcard, not orchestration/scheduler/inbox.
	_, err := w.s.Memories().SetOwnerMemory(t.Context(), "remember this")
	require.NoError(t, err)

	assert.True(t, pending(memCh), "TopicMemories subscriber must wake")
	assert.True(t, pending(allCh), "wildcard Subscribe subscriber must wake")
	assert.False(t, pending(orchCh), "TopicOrchestration subscriber must not wake on Memories commit")
	assert.False(t, pending(schedCh), "scheduler topics subscriber must not wake on Memories commit")
	assert.False(t, pending(inboxCh), "TopicInbox subscriber must not wake on Memories commit")

	// Commit to Orchestration wakes TopicOrchestration, multi-topic scheduler, and wildcard.
	w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})

	assert.True(t, pending(orchCh), "TopicOrchestration subscriber must wake")
	assert.True(t, pending(schedCh), "scheduler topics subscriber must wake on Orchestration commit")
	assert.True(t, pending(allCh), "wildcard Subscribe subscriber must wake")
	assert.False(t, pending(memCh), "TopicMemories subscriber must not wake on Orchestration commit")
	assert.False(t, pending(inboxCh), "TopicInbox subscriber must not wake on Orchestration commit")

	// Direct publish to TopicProfiles wakes multi-topic scheduler and wildcard only.
	w.s.notify.publish(TopicProfiles)

	assert.True(t, pending(schedCh), "scheduler topics subscriber must wake on Profiles publish")
	assert.True(t, pending(allCh), "wildcard Subscribe subscriber must wake")
	assert.False(t, pending(orchCh), "TopicOrchestration-only subscriber must not wake on Profiles publish")
	assert.False(t, pending(memCh), "TopicMemories subscriber must not wake on Profiles publish")
	assert.False(t, pending(inboxCh), "TopicInbox subscriber must not wake on Profiles publish")

	// Canceling ctx closes channels and removes empty topic buckets.
	cancel()
	for _, ch := range []<-chan struct{}{allCh, orchCh, schedCh, memCh, inboxCh} {
		require.Eventually(t, func() bool {
			_, open := <-ch

			return !open
		}, time.Second, time.Millisecond)
	}

	require.Eventually(t, func() bool {
		w.s.notify.mu.RLock()
		defer w.s.notify.mu.RUnlock()

		return len(w.s.notify.all) == 0 && len(w.s.notify.topics) == 0
	}, time.Second, time.Millisecond)
}

// Schedule and Reap skip s.write (BEGIN IMMEDIATE) when ReadDB shows zero work,
// so idle sweeps complete immediately even while another writer holds the
// single SQLite writer connection open (issue #1920).
func TestScheduleAndReapSkipWriteLockWhenIdle(t *testing.T) {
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

	run, err := svc.CreateRun(t.Context(), NewRun{Objective: "idle pre-check", CreatedBy: "owner"})
	require.NoError(t, err)

	// Hold the single writer connection open inside a BEGIN IMMEDIATE write transaction.
	tx, err := pool.WriteDB().BeginTx(t.Context(), nil)
	require.NoError(t, err)

	_, err = tx.ExecContext(t.Context(), "UPDATE runs SET objective = 'locked' WHERE id = ?", run.ID)
	require.NoError(t, err)

	checkCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	// Both Schedule and Reap must return immediately via ReadDB without blocking on WriteDB.
	scheduled, err := svc.Schedule(checkCtx)
	require.NoError(t, err)
	assert.Empty(t, scheduled.Created)
	assert.Empty(t, scheduled.Escalations)

	reaped, err := svc.Reap(checkCtx)
	require.NoError(t, err)
	assert.Empty(t, reaped.Expired)
	assert.Empty(t, reaped.Unknown)
	assert.Empty(t, reaped.StopUnknown)
	assert.Empty(t, reaped.Escalations)

	require.NoError(t, tx.Commit())
}

// Loop wakes immediately on orchestration work, schedules a ready Task well
// before ScheduleEvery, and Reap still enters s.write when real work is due.
func TestLoopWakesImmediatelyAndReapHandlesRealWork(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	loopCtx, stopLoop := context.WithCancel(t.Context())
	loopDone := make(chan error, 1)

	go func() {
		loopDone <- w.s.Loop(loopCtx)
	}()

	// Creating a ready Task publishes TopicOrchestration and wakes Loop right away.
	task := w.tasks(NewTask{Ref: "fast", Profile: "implementer", Spec: "do work"})[0]

	var dispatchID string

	require.Eventually(t, func() bool {
		d, err := w.s.LatestDispatch(t.Context(), task.ID)
		if err != nil {
			return false
		}

		dispatchID = d.ID

		return d.Status == DispatchQueued
	}, time.Second, 5*time.Millisecond, "Loop must wake and schedule ready task well before ScheduleEvery")

	stopLoop()
	require.NoError(t, <-loopDone)

	// Advance past QueueTimeout: Reap's ReadDB pre-check detects the queued
	// Dispatch, enters s.write, and expires it.
	w.advance(QueueTimeout + time.Second)

	reaped, err := w.s.Reap(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{dispatchID}, reaped.Expired)
}
