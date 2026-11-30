package orchestration

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

func openMigrated(t *testing.T) *sql.DB {
	t.Helper()

	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "plan", "test.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, Migrate(ctx, db))

	return db
}

// queryPlan returns the details of EXPLAIN QUERY PLAN for a query and its arguments, one line a step.
func queryPlan(ctx context.Context, t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()

	rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
	require.NoError(t, err)

	defer func() { _ = rows.Close() }()

	var plan []string

	for rows.Next() {
		var (
			id, parent, unused int
			detail             string
		)

		require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
		plan = append(plan, detail)
	}

	require.NoError(t, rows.Err())

	return strings.Join(plan, "\n")
}

// Scenario: issue #1521. The coordinator asks which chats have something for pi on every wake. Reading the whole of
// chat_messages for that read about 72 MB a time on the server. The query reads only the partial index of the
// messages that wait, whose condition must stay the query's own: a condition changed in only one place stops the
// index being used, and this fails.
func TestChatsWithUndeliveredReadOnlyTheWaitingMessages(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	recorder := &queryRecorder{DB: db}
	_, err := store.New(recorder).ChatsWithUndelivered(ctx)
	require.NoError(t, err)

	plan := queryPlan(ctx, t, db, recorder.query, recorder.args...)
	// The good plan also says SCAN, over the index: name the index, do not refuse the word.
	assert.Contains(t, plan, "USING INDEX chat_messages_pending", plan)
	assert.NotContains(t, plan, "USING INDEX chat_messages_chat", plan)
}

// Scenario: issue #1521. The index changes how the chats that wait for pi are found, not which: an owner message,
// a wake-up for an event and a message to the coordinator that wait are found; delivered ones and pi's own replies,
// which are never delivered, are not.
func TestChatsWithUndeliveredFindsTheChatsThatWait(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	chats := []string{"cht_owner", "cht_event", "cht_to_pi", "cht_delivered", "cht_replies"}
	for _, id := range chats {
		_, err := db.ExecContext(ctx, `INSERT INTO chats (id, title, created_at, updated_at) VALUES (?, 'c', 1, 1)`, id)
		require.NoError(t, err)
	}

	messages := []struct {
		chat, role    string
		event         any
		toCoordinator int
		delivered     any
	}{
		{chat: "cht_owner", role: "owner"},
		{chat: "cht_event", role: "system", event: 7},
		{chat: "cht_to_pi", role: "system", toCoordinator: 1},
		{chat: "cht_delivered", role: "owner", delivered: 5},
		{chat: "cht_delivered", role: "system", event: 8, delivered: 5},
		{chat: "cht_delivered", role: "system", toCoordinator: 1, delivered: 5},
		{chat: "cht_replies", role: "coordinator"},
		{chat: "cht_replies", role: "tool"},
		{chat: "cht_replies", role: "system"},
	}
	for _, m := range messages {
		_, err := db.ExecContext(ctx, `INSERT INTO chat_messages (chat_id, role, text, event_seq, to_coordinator,
			delivered_at, created_at) VALUES (?, ?, 'x', ?, ?, ?, 1)`, m.chat, m.role, m.event, m.toCoordinator, m.delivered)
		require.NoError(t, err)
	}

	found, err := store.New(db).ChatsWithUndelivered(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"cht_owner", "cht_event", "cht_to_pi"}, found)

	// Delivering the waiting messages takes their chats off the list, as the coordinator does after a turn.
	q := store.New(db)
	for _, id := range found {
		require.NoError(t, q.MarkChatMessagesDelivered(ctx, store.MarkChatMessagesDeliveredParams{
			Now: sql.NullInt64{Int64: 9, Valid: true}, ChatID: id, Upto: 1 << 40,
		}))
	}

	found, err = q.ChatsWithUndelivered(ctx)
	require.NoError(t, err)
	assert.Empty(t, found)
}

// Scenario: issue #1586. The scheduler reads a ready Task's latest Conversation on every pass, for each ready Task.
// Without an index of a Task's Conversations by time, each read went through all of conversations and sorted them.
func TestLatestConversationOfTaskReadsItsTasksConversations(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	recorder := &queryRecorder{DB: db}
	_, err := store.New(recorder).LatestConversationOfTask(ctx, "tsk_x")
	require.ErrorIs(t, err, sql.ErrNoRows)

	plan := queryPlan(ctx, t, db, recorder.query, recorder.args...)
	assert.Equal(t, "SEARCH conversations USING INDEX conversations_task_created (task_id=?)", plan)
}

// Scenario: issue #1586, review of PR #1589. The scheduler reads the recent expiries of all its ready Tasks at once.
// The read goes through each Task's Dispatches, as the read of one Task did, not through every expired Dispatch
// there ever was.
func TestNodesWithRecentExpiriesOfTasksReadsTheirTasksDispatches(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	recorder := &queryRecorder{DB: db}
	_, err := store.New(recorder).NodesWithRecentExpiriesOfTasks(ctx, store.NodesWithRecentExpiriesOfTasksParams{
		TaskIds: []string{"tsk_a", "tsk_b"}, Since: 1,
	})
	require.NoError(t, err)

	plan := queryPlan(ctx, t, db, recorder.query, recorder.args...)
	assert.Equal(t, "SEARCH dispatches USING INDEX dispatches_task_created (task_id=?)", plan)
}
