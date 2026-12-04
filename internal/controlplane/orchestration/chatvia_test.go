package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChatViaMigrationKeepsOldRowsAndSearch(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	version := migrationVersion(t, "_chat_message_via.sql")
	db, p := databaseAt(t, version-1)
	exec := func(stmt string) {
		t.Helper()

		_, err := db.ExecContext(ctx, stmt)
		require.NoError(t, err)
	}
	exec(`INSERT INTO chats (id, title, bot_id, created_at, updated_at) VALUES ('cht_via', '', 'coordinator', 1, 1)`)
	exec(`INSERT INTO chat_messages (chat_id, role, text, created_at) VALUES ('cht_via', 'owner', 'old tangerine', 2)`)
	exec(`INSERT INTO chat_queue (chat_id, text, created_at) VALUES ('cht_via', 'waiting tangerine', 3)`)

	_, err := p.UpTo(ctx, version)
	require.NoError(t, err)

	checkOldRows := func() {
		t.Helper()

		var text string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT text FROM chat_messages WHERE seq = 1").Scan(&text))
		assert.Equal(t, "old tangerine", text)
		require.NoError(t, db.QueryRowContext(ctx, "SELECT text FROM chat_queue WHERE id = 1").Scan(&text))
		assert.Equal(t, "waiting tangerine", text)
	}
	checkOldRows()
	for _, tc := range []struct {
		table   string
		readVia string
		badVia  string
	}{
		{"chat_messages", "SELECT via FROM chat_messages WHERE chat_id = ?",
			"UPDATE chat_messages SET via = 'other' WHERE chat_id = ?"},
		{"chat_queue", "SELECT via FROM chat_queue WHERE chat_id = ?",
			"UPDATE chat_queue SET via = 'other' WHERE chat_id = ?"},
	} {
		var via *string
		require.NoError(t, db.QueryRowContext(ctx, tc.readVia, "cht_via").Scan(&via))
		assert.Nil(t, via, tc.table)

		_, err := db.ExecContext(ctx, tc.badVia, "cht_via")
		require.ErrorContains(t, err, "CHECK constraint failed")
	}

	ftsMatches := func(query string) []string {
		t.Helper()

		rows, err := db.QueryContext(ctx, `SELECT text FROM chat_messages_fts WHERE chat_messages_fts = ?`, query)
		require.NoError(t, err)
		defer func() { _ = rows.Close() }()

		var found []string
		for rows.Next() {
			var text string
			require.NoError(t, rows.Scan(&text))
			found = append(found, text)
		}

		require.NoError(t, rows.Err())

		return found
	}

	exec(`INSERT INTO chat_messages (chat_id, role, text, created_at, via)
		VALUES ('cht_via', 'owner', 'new tangerine', 4, 'web')`)
	assert.ElementsMatch(t, []string{"old tangerine", "new tangerine"}, ftsMatches(`"tangerine"`))

	_, err = p.DownTo(ctx, version-1)
	require.NoError(t, err)
	checkOldRows()
	assert.ElementsMatch(t, []string{"old tangerine", "new tangerine"}, ftsMatches(`"tangerine"`))

	for _, table := range []string{"chat_messages", "chat_queue"} {
		var columns int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info(?) WHERE name = 'via'", table).
			Scan(&columns))
		assert.Zero(t, columns, table)
	}
}

func TestChatViaIsNullWhenTheSenderPathDoesNotSetIt(t *testing.T) {
	t.Parallel()

	s, db, _ := newTestService(t)
	ctx := t.Context()
	chat, err := s.CreateChat(ctx, "", "")
	require.NoError(t, err)

	for _, role := range []ChatRole{ChatOwner, ChatCoordinator, ChatTool, ChatSystem} {
		m, err := s.AddChatMessage(ctx, chat.ID, role, string(role))
		require.NoError(t, err)
		var via *string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT via FROM chat_messages WHERE seq = ?", m.Seq).Scan(&via))
		assert.Nil(t, via, role)
	}

	_, q, err := s.SendOwnerMessage(ctx, chat.ID, NewChatMessage{Role: ChatOwner, Text: "unknown source"}, true)
	require.NoError(t, err)
	require.NotNil(t, q)
	var via *string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT via FROM chat_queue WHERE id = ?", q.ID).Scan(&via))
	assert.Nil(t, via)
	m, err := s.SendQueuedNow(ctx, chat.ID, q.ID)
	require.NoError(t, err)
	require.NoError(t, db.QueryRowContext(ctx, "SELECT via FROM chat_messages WHERE seq = ?", m.Seq).Scan(&via))
	assert.Nil(t, via)
}
