package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario: issue #1811. The rebuild of todos for Look around keeps an item of every source kind there was before,
// with its columns in their order, its events and the review limit that names it, and every index; a look item is
// then accepted. The way back drops the look items, with their events and an item marked their duplicate, and the
// Look around tables, keeps the rest, and goes Up again.
func TestMigrationMakesALookASourceOfItems(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	own := migrationVersion(t, "_look_around.sql")
	before := versionBefore(t, own)
	db, p := databaseAt(t, before)

	columns := todoColumns(t, db)

	exec := func(stmts ...string) {
		t.Helper()

		for _, stmt := range stmts {
			_, err := db.ExecContext(ctx, stmt)
			require.NoError(t, err, stmt)
		}
	}

	kinds := map[string]string{
		"tdo_owner":    `'owner', '', '', NULL`,
		"tdo_chat":     `'chat', 'cht_1', '', NULL`,
		"tdo_routine":  `'routine', 'rrn_1', '', NULL`,
		"tdo_lark":     `'lark', 'oc_1', 'me', '{"kind":"lark_message","ref":"om_1"}'`,
		"tdo_zalo":     `'zalo', 'g_1', 'main', '{"kind":"zalo_message","ref":"1"}'`,
		"tdo_wa":       `'whatsapp', '1@g.us', 'main', '{"kind":"whatsapp_message","ref":"3EB0"}'`,
		"tdo_telegram": `'telegram', 'channel:7770001', 'main', '{"kind":"telegram_message","ref":"42"}'`,
		"tdo_gmail":    `'gmail', 'th_1', 'work', '{"kind":"mail","ref":"m_1"}'`,
		"tdo_meeting":  `'meeting', 'mtg_1', '', NULL`,
		"tdo_github":   `'github', 'example/repo#1', '', '{"kind":"url","ref":"https://github.com/example/repo/pull/1"}'`,
		"tdo_account":  `'account', 'codex:ws_example', '', NULL`,
	}
	exec(`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at)
		 VALUES ('run_a', 'o', 'open', 'owner', 1, 1)`)

	for id, source := range kinds {
		exec(`INSERT INTO todos (id, title, state, source_kind, source_id, source_account, source_ref,
				created_by_kind, created_at, updated_at)
			 VALUES ('`+id+`', 'An item', 'open', `+source+`, 'owner', 1, 1)`,
			`INSERT INTO todo_events (todo_id, at, revision, actor_kind, actor, kind, before, after)
			 VALUES ('`+id+`', 1, 1, 'owner', '', 'created', '{}', '{}')`)
	}

	exec(`INSERT INTO review_stall_todos (run_id, head_sha, pull_request, todo_id, long_report)
		 VALUES ('run_a', 'abc123', 'https://github.com/example/repo/pull/1', 'tdo_owner', 'the long report')`)

	lookItem := `INSERT INTO todos (id, title, state, source_kind, source_id, created_by_kind, created_by, created_at,
			updated_at) VALUES ('tdo_look', 'Review PR #12', 'proposed', 'look', 'lka_1', 'bot', '` + DefaultBotID +
		`', 2, 2)`

	_, err := db.ExecContext(ctx, lookItem)
	require.Error(t, err, "no look item before")

	for range 2 {
		_, err = p.UpTo(ctx, own)
		require.NoError(t, err)

		assert.Equal(t, columns, todoColumns(t, db), "every column, in its order")
		assert.Len(t, ids(t, db, `SELECT id FROM todos`), len(kinds), "every item")
		assert.Len(t, ids(t, db, `SELECT todo_id FROM todo_events`), len(kinds), "every event")
		assert.Equal(t, []string{"tdo_owner"}, ids(t, db, `SELECT todo_id FROM review_stall_todos`))

		for _, index := range []string{
			"todos_idempotency", "todos_state_due", "todos_duplicate_of", "todos_approval", "todos_attempt",
			"todos_work", "todos_chat", "todos_project", "todos_open_due", "todo_events_todo", "look_runs_bot",
			"look_runs_running",
		} {
			var n int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'index'
				AND name = ?`, index).Scan(&n))
			assert.Equal(t, 1, n, index)
		}

		exec(lookItem,
			`INSERT INTO todo_events (todo_id, at, revision, actor_kind, actor, kind, before, after)
			 VALUES ('tdo_look', 2, 1, 'bot', '`+DefaultBotID+`', 'created', '{}', '{}')`,
			`INSERT INTO todos (id, title, state, source_kind, created_by_kind, duplicate_of, closed_at, created_at,
				updated_at) VALUES ('tdo_dup', 'Same', 'duplicate', 'owner', 'owner', 'tdo_look', 3, 3, 3)`,
			`INSERT INTO bot_look_around (bot_id, enabled, every_hours, since, updated_at)
			 VALUES ('`+DefaultBotID+`', 1, 2, 0, 1)`,
			`INSERT INTO look_runs (id, bot_id, started_by, state, started_at)
			 VALUES ('lka_1', '`+DefaultBotID+`', 'manual', 'running', 1)`)

		_, err = db.ExecContext(ctx, `INSERT INTO look_runs (id, bot_id, started_by, state, started_at)
			VALUES ('lka_2', '`+DefaultBotID+`', 'manual', 'running', 2)`)
		require.Error(t, err, "one look of a Bot runs at a time")

		_, err = p.DownTo(ctx, before)
		require.NoError(t, err)

		assert.Len(t, ids(t, db, `SELECT id FROM todos`), len(kinds), "the look item and its duplicate go")
		assert.Len(t, ids(t, db, `SELECT todo_id FROM todo_events`), len(kinds))
		assert.Equal(t, []string{"tdo_owner"}, ids(t, db, `SELECT todo_id FROM review_stall_todos`))
		assert.Empty(t, ids(t, db, `SELECT name FROM sqlite_master WHERE name IN ('bot_look_around', 'look_runs')`))
	}
}
