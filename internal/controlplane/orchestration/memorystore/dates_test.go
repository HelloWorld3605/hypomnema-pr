package memorystore_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario (issue #2176): each entry of a memory records when it was last written. An entry kept before dates were
// kept stays undated, whatever is written beside it; an entry an agent adds or replaces, through the CLI's change or
// the memory tool, and one the owner adds by hand, is dated by that write; an entry no write touched keeps its date.
// A Bot's MEMORY.md is dated the same way.
func TestEachMemoryEntryRecordsWhenItWasLastWritten(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	n := 0
	ids := func(prefix string) string {
		n++

		return fmt.Sprintf("%s_%04d", prefix, n)
	}

	day := func(d int) time.Time { return time.Date(2026, 12, d, 9, 0, 0, 0, time.UTC) }
	clock := &fakeClock{now: day(1)}
	svc := orchestration.New(db, clock, ids)
	s := svc.Memories()
	ctx := t.Context()

	// The memory about the owner as an earlier release kept it: entries and no dates.
	_, err = db.ExecContext(ctx, `INSERT INTO memories (kind, name, memory, updated_at) VALUES ('owner', '', ?, ?)`,
		"Writes in Vietnamese.", day(1).UnixMilli())
	require.NoError(t, err)

	m, err := s.OwnerMemory(ctx)
	require.NoError(t, err)
	assert.Equal(t, []memorystore.Entry{{Text: "Writes in Vietnamese."}}, m.Entries, "undated, not the memory's day")

	clock.now = day(2)
	_, err = s.ChangeOwnerMemory(ctx, memorystore.Op{Kind: memorystore.Add, Text: "Works in Hanoi time."})
	require.NoError(t, err)

	clock.now = day(3)
	_, err = s.Run(ctx, memorystore.OwnerDir(), memorystore.Command{
		Command: memorystore.StrReplace, Path: "/memories/USER.md", OldStr: new("Hanoi time"), NewStr: new("UTC+7"),
	})
	require.NoError(t, err)

	clock.now = day(4)
	_, err = s.SetOwnerMemory(ctx, "Writes in Vietnamese.\nWorks in UTC+7.\nReviews on Fridays.")
	require.NoError(t, err)

	m, err = s.OwnerMemory(ctx)
	require.NoError(t, err)
	assert.Equal(t, []memorystore.Entry{
		{Text: "Writes in Vietnamese."},
		{Text: "Works in UTC+7.", UpdatedAt: day(3)},
		{Text: "Reviews on Fridays.", UpdatedAt: day(4)},
	}, m.Entries)

	// A Bot's MEMORY.md, written with the memory tool and read back with the Bot.
	clock.now = day(5)
	_, err = s.Run(ctx, memorystore.BotDir(orchestration.DefaultBotID), memorystore.Command{
		Command: memorystore.Insert, Path: "/memories/MEMORY.md", InsertLine: new(0), InsertText: new("Kim runs QA."),
	})
	require.NoError(t, err)

	clock.now = day(6)
	_, err = svc.ChangeBotMemory(ctx, orchestration.DefaultBotID,
		orchestration.MemoryOp{Kind: memorystore.Add, Text: "Deploys go out on Tuesdays."})
	require.NoError(t, err)

	b, err := svc.GetBot(ctx, orchestration.DefaultBotID)
	require.NoError(t, err)
	assert.Equal(t, []memorystore.Entry{
		{Text: "Kim runs QA.", UpdatedAt: day(5)}, {Text: "Deploys go out on Tuesdays.", UpdatedAt: day(6)},
	}, b.MemoryEntries)
}

// Scenario (issue #2176 review): an entry replaced with the text of another entry is dated by that write, and the
// other keeps its own date. Two entries with the same text are two entries, each with its date.
func TestAnEntryReplacedWithAnotherEntrysTextIsDatedByThatWrite(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	day := func(d int) time.Time { return time.Date(2026, 12, d, 9, 0, 0, 0, time.UTC) }
	clock := &fakeClock{now: day(4)}
	svc := orchestration.New(db, clock, func(prefix string) string { return prefix + "_1" })
	s := svc.Memories()
	ctx := t.Context()

	_, err = s.SetOwnerMemory(ctx, "Reviews on Fridays.\nWorks in UTC+7.")
	require.NoError(t, err)
	_, err = svc.SetBotMemory(ctx, orchestration.DefaultBotID, "Deploys on Tuesdays.\nKim runs QA.")
	require.NoError(t, err)

	clock.now = day(6)
	_, err = s.ChangeOwnerMemory(ctx,
		memorystore.Op{Kind: memorystore.Replace, Match: "UTC+7", Text: "Reviews on Fridays."})
	require.NoError(t, err)
	_, err = svc.ChangeBotMemory(ctx, orchestration.DefaultBotID,
		orchestration.MemoryOp{Kind: memorystore.Replace, Match: "Kim", Text: "Deploys on Tuesdays."})
	require.NoError(t, err)

	m, err := s.OwnerMemory(ctx)
	require.NoError(t, err)
	assert.Equal(t, []memorystore.Entry{
		{Text: "Reviews on Fridays.", UpdatedAt: day(4)}, {Text: "Reviews on Fridays.", UpdatedAt: day(6)},
	}, m.Entries)

	b, err := svc.GetBot(ctx, orchestration.DefaultBotID)
	require.NoError(t, err)
	assert.Equal(t, []memorystore.Entry{
		{Text: "Deploys on Tuesdays.", UpdatedAt: day(4)}, {Text: "Deploys on Tuesdays.", UpdatedAt: day(6)},
	}, b.MemoryEntries)

	// Removing one of the two leaves the other its date.
	clock.now = day(7)
	_, err = s.SetOwnerMemory(ctx, "Reviews on Fridays.")
	require.NoError(t, err)

	m, err = s.OwnerMemory(ctx)
	require.NoError(t, err)
	assert.Equal(t, []memorystore.Entry{{Text: "Reviews on Fridays.", UpdatedAt: day(4)}}, m.Entries)
}

// Scenario (issue #2176 review, the reverse): the first of two entries is replaced with the text of the second. The
// first, which the write changed, is dated by it; the second, which it did not touch, keeps its date.
func TestAnEntryReplacedWithTheTextOfALaterEntryIsDatedByThatWrite(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	day := func(d int) time.Time { return time.Date(2026, 12, d, 9, 0, 0, 0, time.UTC) }
	clock := &fakeClock{now: day(4)}
	svc := orchestration.New(db, clock, func(prefix string) string { return prefix + "_1" })
	s := svc.Memories()
	ctx := t.Context()

	_, err = s.SetOwnerMemory(ctx, "Works in UTC+7.\nReviews on Fridays.")
	require.NoError(t, err)
	_, err = svc.SetBotMemory(ctx, orchestration.DefaultBotID, "Kim runs QA.\nDeploys on Tuesdays.")
	require.NoError(t, err)

	clock.now = day(6)
	_, err = s.ChangeOwnerMemory(ctx,
		memorystore.Op{Kind: memorystore.Replace, Match: "UTC+7", Text: "Reviews on Fridays."})
	require.NoError(t, err)
	_, err = svc.ChangeBotMemory(ctx, orchestration.DefaultBotID,
		orchestration.MemoryOp{Kind: memorystore.Replace, Match: "Kim", Text: "Deploys on Tuesdays."})
	require.NoError(t, err)

	m, err := s.OwnerMemory(ctx)
	require.NoError(t, err)
	assert.Equal(t, []memorystore.Entry{
		{Text: "Reviews on Fridays.", UpdatedAt: day(6)}, {Text: "Reviews on Fridays.", UpdatedAt: day(4)},
	}, m.Entries)

	b, err := svc.GetBot(ctx, orchestration.DefaultBotID)
	require.NoError(t, err)
	assert.Equal(t, []memorystore.Entry{
		{Text: "Deploys on Tuesdays.", UpdatedAt: day(6)}, {Text: "Deploys on Tuesdays.", UpdatedAt: day(4)},
	}, b.MemoryEntries)
}
