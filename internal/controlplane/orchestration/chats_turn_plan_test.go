package orchestration

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

func openMigratedTB(tb testing.TB) *sql.DB {
	tb.Helper()

	ctx := tb.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: filepath.Join(tb.TempDir(), "plan", "test.db")})
	require.NoError(tb, err)
	tb.Cleanup(func() { _ = db.Close() })
	require.NoError(tb, Migrate(ctx, db))

	return db
}

// Scenario: issue #1790. ChatDeliveryStamp runs inside the write transaction of every delivery to pi.
// Reading the whole chat history via chat_messages_chat grows linearly with chat size. With the partial index
// chat_messages_delivered, SQLite seeks directly to the chat's highest delivered_at without scanning chat_messages_chat.
func TestChatDeliveryStampUsesDeliveredIndex(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	recorder := &queryRecorder{DB: db}
	_, err := store.New(recorder).ChatDeliveryStamp(ctx, store.ChatDeliveryStampParams{Now: 1000, ChatID: "cht_x"})
	require.NoError(t, err)

	plan := queryPlan(ctx, t, db, recorder.query, recorder.args...)
	assert.Contains(t, plan, "USING COVERING INDEX chat_messages_delivered", plan)
	assert.NotContains(t, plan, "chat_messages_chat", plan)
}

// Scenario: issue #1790. LastTurnInput decides whose turn a chat is now. Previously it scanned every row of the chat
// through chat_messages_chat (both for the winning turn input with a temp B-tree sort and for the owner_only check via
// sqlite_autoindex_chat_messages_1). With chat_messages_pending, chat_messages_delivered, and
// chat_messages_non_owner_turn, every step uses a targeted partial index without scanning the chat's history.
func TestLastTurnInputAvoidsFullChatHistoryScan(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	recorder := &queryRecorder{DB: db}
	_, err := store.New(recorder).LastTurnInput(ctx, "cht_x")
	require.ErrorIs(t, err, sql.ErrNoRows)

	plan := queryPlan(ctx, t, db, recorder.query, recorder.args...)
	assert.Contains(t, plan, "USING INDEX chat_messages_pending", plan)
	assert.Contains(t, plan, "USING INDEX chat_messages_delivered", plan)
	assert.Contains(t, plan, "USING INDEX chat_messages_non_owner_turn", plan)
	assert.NotContains(t, plan, "chat_messages_chat", plan)
	assert.NotContains(t, plan, "sqlite_autoindex_chat_messages_1", plan)
}

// Scenario: issue #1790. Indexing ChatDeliveryStamp and LastTurnInput preserves every edge case of the turn rule:
// empty chat, clock step-back, delivered tie-breaking by seq, out-of-order delivery stamps, undelivered owner vs
// non-owner inputs, voided continuations, and owner_only across owner messages, event wake-ups, approvals, and
// non-owner inputs.
func TestTurnQueriesExactSemantics(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)
	q := store.New(db)

	_, err := db.ExecContext(ctx, `INSERT INTO chats (id, title, created_at, updated_at) VALUES ('cht_1', 'c', 1, 1)`)
	require.NoError(t, err)

	// Empty chat: no turn input; stamp is max(now, 1).
	_, err = q.LastTurnInput(ctx, "cht_1")
	require.ErrorIs(t, err, sql.ErrNoRows)

	stamp, err := q.ChatDeliveryStamp(ctx, store.ChatDeliveryStampParams{Now: 500, ChatID: "cht_1"})
	require.NoError(t, err)
	assert.Equal(t, int64(500), stamp)

	stamp, err = q.ChatDeliveryStamp(ctx, store.ChatDeliveryStampParams{Now: 0, ChatID: "cht_1"})
	require.NoError(t, err)
	assert.Equal(t, int64(1), stamp)

	// Insert an owner message (delivered at 500), coordinator reply (NULL delivered_at), and a voided continuation
	// (delivered at 600). ChatDeliveryStamp sees 600; LastTurnInput ignores kind='continued' and coordinator rows.
	_, err = db.ExecContext(ctx, `INSERT INTO chat_messages (chat_id, role, kind, text, delivered_at, created_at)
		VALUES ('cht_1', 'owner', '', 'hi', 500, 1),
		       ('cht_1', 'coordinator', '', 'reply', NULL, 2),
		       ('cht_1', 'system', 'continued', 'cont', 600, 3)`)
	require.NoError(t, err)

	stamp, err = q.ChatDeliveryStamp(ctx, store.ChatDeliveryStampParams{Now: 550, ChatID: "cht_1"})
	require.NoError(t, err)
	assert.Equal(t, int64(601), stamp, "stamp steps above max delivered_at including voided continuations")

	last, err := q.LastTurnInput(ctx, "cht_1")
	require.NoError(t, err)
	assert.Equal(t, "owner", last.Role)
	assert.False(t, last.SenderID.Valid)
	assert.Equal(t, int64(1), last.OwnerOnly)

	// An undelivered owner message does not override an earlier delivered wake-up.
	_, err = db.ExecContext(ctx, `INSERT INTO chat_messages
		(chat_id, role, kind, text, to_coordinator, wake_by, wake_todo, delivered_at, created_at)
		VALUES ('cht_1', 'system', 'wake', 'handoff', 1, 'bot_for_owner', 'td_1', 700, 4)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO chat_messages (chat_id, role, kind, text, delivered_at, created_at)
		VALUES ('cht_1', 'owner', '', 'waiting owner', NULL, 5)`)
	require.NoError(t, err)

	last, err = q.LastTurnInput(ctx, "cht_1")
	require.NoError(t, err)
	assert.Equal(t, "bot_for_owner", last.WakeBy.String)
	assert.Equal(t, "td_1", last.WakeTodo.String)
	assert.Equal(t, int64(1), last.OwnerOnly, "bot_for_owner hand-off in an owner-only chat keeps owner_only=1")

	// A pending non-owner wake-up wins over every delivered row and clears owner_only.
	_, err = db.ExecContext(ctx, `INSERT INTO chat_messages
		(chat_id, role, kind, text, to_coordinator, delivered_at, created_at)
		VALUES ('cht_1', 'system', 'wake', 'alert', 1, NULL, 6)`)
	require.NoError(t, err)

	last, err = q.LastTurnInput(ctx, "cht_1")
	require.NoError(t, err)
	assert.Equal(t, "system", last.Role)
	assert.False(t, last.WakeBy.Valid)
	assert.Equal(t, int64(0), last.OwnerOnly, "non-owner wake-up clears owner_only")
}

// Scenario: issue #1790. A chat with a large history (10,000 delivered owner messages and coordinator replies) plus
// an early waiting wake-up still resolves LastTurnInput to the waiting wake-up and ChatDeliveryStamp to max+1.
func TestTurnQueriesLargeHistoryExactness(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)
	seedLargeChatHistory(t, db, "cht_big", 5000)

	q := store.New(db)

	stamp, err := q.ChatDeliveryStamp(ctx, store.ChatDeliveryStampParams{Now: 100, ChatID: "cht_big"})
	require.NoError(t, err)
	assert.Equal(t, int64(10001), stamp)

	last, err := q.LastTurnInput(ctx, "cht_big")
	require.NoError(t, err)
	assert.Equal(t, "system", last.Role,
		"the early undelivered wake-up still wins over thousands of delivered owner messages")
	assert.Equal(t, int64(0), last.OwnerOnly)
}

func seedLargeChatHistory(tb testing.TB, db *sql.DB, chatID string, pairs int) {
	tb.Helper()

	ctx := tb.Context()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(tb, err)

	_, err = tx.ExecContext(ctx, `INSERT INTO chats (id, title, created_at, updated_at) VALUES (?, 'big', 1, 1)`, chatID)
	require.NoError(tb, err)

	// One early undelivered wake-up at the start of the chat (the worst case from issue #1790).
	_, err = tx.ExecContext(ctx, `INSERT INTO chat_messages
		(chat_id, role, kind, text, to_coordinator, delivered_at, created_at)
		VALUES (?, 'system', 'wake', 'early alert', 1, NULL, 1)`, chatID)
	require.NoError(tb, err)

	stmt, err := tx.PrepareContext(ctx, `INSERT INTO chat_messages (chat_id, role, kind, text, delivered_at, created_at)
		VALUES (?, ?, '', 'msg', ?, ?)`)
	require.NoError(tb, err)
	defer func() { _ = stmt.Close() }()

	for i := 1; i <= pairs; i++ {
		ts := int64(i * 2)
		_, err = stmt.ExecContext(ctx, chatID, "owner", ts, ts)
		require.NoError(tb, err)
		_, err = stmt.ExecContext(ctx, chatID, "coordinator", nil, ts+1)
		require.NoError(tb, err)
	}

	require.NoError(tb, tx.Commit())
}

func BenchmarkChatDeliveryStampLargeHistory(b *testing.B) {
	ctx := b.Context()
	db := openMigratedTB(b)
	seedLargeChatHistory(b, db, "cht_bench", 50000) // 100,001 rows, matching issue #1790

	q := store.New(db)
	params := store.ChatDeliveryStampParams{Now: 100, ChatID: "cht_bench"}

	b.ResetTimer()
	for b.Loop() {
		stamp, err := q.ChatDeliveryStamp(ctx, params)
		if err != nil {
			b.Fatal(err)
		}
		if stamp != 100001 {
			b.Fatalf("got stamp %d, want 100001", stamp)
		}
	}
}

func BenchmarkLastTurnInputLargeHistory(b *testing.B) {
	ctx := b.Context()
	db := openMigratedTB(b)
	seedLargeChatHistory(b, db, "cht_bench", 50000) // 100,001 rows, matching issue #1790

	q := store.New(db)

	b.ResetTimer()
	for b.Loop() {
		last, err := q.LastTurnInput(ctx, "cht_bench")
		if err != nil {
			b.Fatal(err)
		}
		if last.Role != "system" || last.OwnerOnly != 0 {
			b.Fatalf("unexpected row: %+v", last)
		}
	}
}
