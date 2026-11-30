package orchestration

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario: issue #1410. The rebuild of todos for Telegram keeps an item of every source kind there was before, with
// its columns in their order, its not_passed, its events, the review limit that names it and every index, and keeps
// the chats' departments; a Telegram item and a Telegram chat's department are then accepted, keyed by account. The
// way back drops the Telegram items, with their events and an item marked their duplicate, and Telegram's
// departments, keeps the rest, and the migration before it can still go back past it.
func TestMigrationMakesTelegramASourceOfItems(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	own := migrationVersion(t, "_inbox_telegram_source.sql")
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

	// One item of each kind before, each with an event; the made-up ids and chats are no one's.
	kinds := map[string]string{
		"tdo_owner":   `'owner', '', '', NULL`,
		"tdo_chat":    `'chat', 'cht_1', '', NULL`,
		"tdo_routine": `'routine', 'rrn_1', '', NULL`,
		"tdo_lark":    `'lark', 'oc_1', 'me', '{"kind":"lark_message","ref":"om_1"}'`,
		"tdo_zalo":    `'zalo', 'g_1', 'main', '{"kind":"zalo_message","ref":"1"}'`,
		"tdo_wa":      `'whatsapp', '1@g.us', 'main', '{"kind":"whatsapp_message","ref":"3EB0"}'`,
		"tdo_gmail":   `'gmail', 'th_1', 'work', '{"kind":"mail","ref":"m_1"}'`,
		"tdo_meeting": `'meeting', 'mtg_1', '', NULL`,
		"tdo_github":  `'github', 'example/repo#1', '', '{"kind":"url","ref":"https://github.com/example/repo/pull/1"}'`,
		"tdo_account": `'account', 'codex:ws_example', '', NULL`,
	}
	exec(`INSERT INTO departments (id, name, position, created_at) VALUES ('dep_a', 'Events', 0, 1)`,
		`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at)
		 VALUES ('run_a', 'o', 'open', 'owner', 1, 1)`)

	for id, source := range kinds {
		exec(`INSERT INTO todos (id, title, state, source_kind, source_id, source_account, source_ref,
				created_by_kind, project_id, not_passed, created_at, updated_at)
			 VALUES ('`+id+`', 'An item', 'open', `+source+`, 'owner', 'dep_a', 'no project Bot fits', 1, 1)`,
			`INSERT INTO todo_events (todo_id, at, revision, actor_kind, actor, kind, before, after)
			 VALUES ('`+id+`', 1, 1, 'owner', '', 'created', '{}', '{}')`)
	}

	exec(`INSERT INTO review_stall_todos (run_id, head_sha, pull_request, todo_id, long_report)
		 VALUES ('run_a', 'abc123', 'https://github.com/example/repo/pull/1', 'tdo_owner', 'the long report')`,
		`INSERT INTO todo_chat_departments (source_kind, source_account, source_id, department_id, todo_id, updated_at)
		 VALUES ('whatsapp', 'main', '1@g.us', 'dep_a', 'tdo_wa', 1)`)

	telegramItem := `INSERT INTO todos (id, title, state, source_kind, source_id, source_account, source_ref,
			created_by_kind, created_at, updated_at)
		 VALUES ('tdo_tg', 'Send the venue list', 'open', 'telegram', 'channel:7770001', 'main',
			'{"kind":"telegram_message","ref":"42"}', 'bot', 2, 2)`
	telegramDepartment := `INSERT INTO todo_chat_departments (source_kind, source_account, source_id, department_id,
			todo_id, updated_at) VALUES ('telegram', 'main', 'channel:7770001', 'dep_a', 'tdo_tg', 2)`

	_, err := db.ExecContext(ctx, telegramItem)
	require.Error(t, err, "no Telegram item before")

	_, err = p.UpTo(ctx, own)
	require.NoError(t, err)

	assert.Equal(t, columns, todoColumns(t, db), "every column, in its order")
	assert.Len(t, ids(t, db, `SELECT id FROM todos WHERE not_passed = 'no project Bot fits'
		AND project_id = 'dep_a'`), len(kinds), "every item, with its project and not_passed")
	assert.Len(t, ids(t, db, `SELECT todo_id FROM todo_events`), len(kinds), "every event")
	assert.Equal(t, []string{"tdo_owner"}, ids(t, db, `SELECT todo_id FROM review_stall_todos`))
	assert.Equal(t, []string{"whatsapp"}, ids(t, db, `SELECT source_kind FROM todo_chat_departments`))

	for _, index := range []string{
		"todos_idempotency", "todos_state_due", "todos_duplicate_of", "todos_approval", "todos_attempt", "todos_work",
		"todos_chat", "todos_project", "todo_events_todo",
	} {
		var n int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'index'
			AND name = ?`, index).Scan(&n))
		assert.Equal(t, 1, n, index)
	}

	for name, stmt := range map[string]string{
		"without its account": `INSERT INTO todos (id, title, state, source_kind, source_id, source_ref,
			created_by_kind, created_at, updated_at) VALUES ('tdo_x', 'x', 'open', 'telegram', 'user:5550001',
			'{"kind":"telegram_message","ref":"1"}', 'bot', 2, 2)`,
		"without its message": `INSERT INTO todos (id, title, state, source_kind, source_id, source_account,
			created_by_kind, created_at, updated_at) VALUES ('tdo_x', 'x', 'open', 'telegram', 'user:5550001',
			'main', 'bot', 2, 2)`,
	} {
		_, err := db.ExecContext(ctx, stmt)
		require.Error(t, err, name)
	}

	exec(telegramItem, telegramDepartment,
		`INSERT INTO todo_events (todo_id, at, revision, actor_kind, actor, kind, before, after)
		 VALUES ('tdo_tg', 2, 1, 'bot', 'bot_kai', 'created', '{}', '{}')`,
		`INSERT INTO todos (id, title, state, source_kind, created_by_kind, duplicate_of, closed_at, created_at,
			updated_at) VALUES ('tdo_dup', 'Same', 'duplicate', 'owner', 'owner', 'tdo_tg', 3, 3, 3)`)

	_, err = p.DownTo(ctx, before)
	require.NoError(t, err)

	assert.Len(t, ids(t, db, `SELECT id FROM todos`), len(kinds), "the Telegram item and its duplicate go")
	assert.Empty(t, ids(t, db, `SELECT id FROM todos WHERE id IN ('tdo_tg', 'tdo_dup')`))
	assert.Len(t, ids(t, db, `SELECT todo_id FROM todo_events`), len(kinds))
	assert.Equal(t, []string{"tdo_owner"}, ids(t, db, `SELECT todo_id FROM review_stall_todos`))
	assert.Equal(t, []string{"whatsapp"}, ids(t, db, `SELECT source_kind FROM todo_chat_departments`),
		"Telegram's departments go")

	_, err = p.DownTo(ctx, versionBefore(t, before))
	require.NoError(t, err, "the migration before goes back past the rebuilt tables")
}

// ids are the first column of a query's rows.
func ids(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()

	rows, err := db.QueryContext(t.Context(), query)
	require.NoError(t, err)

	defer func() { _ = rows.Close() }()

	var out []string

	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		out = append(out, id)
	}

	require.NoError(t, rows.Err())

	return out
}

// Review of PR #1482, round 1: a database holding an item of every source kind the migrations before it made, an
// account item of a deactivated workspace (issue #1414) included, goes through this migration's Up, Down and Up again
// with every row and event kept: the rebuilt tables keep every kind of main besides Telegram's.
func TestMigrationTelegramKeepsTheAccountItemsUpDownUp(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	own := migrationVersion(t, "_inbox_telegram_source.sql")
	before := versionBefore(t, own)
	db, p := databaseAt(t, before)

	for _, stmt := range []string{
		`INSERT INTO todos (id, title, state, source_kind, source_id, created_by_kind, created_by, created_at,
			updated_at) VALUES ('tdo_ws', 'A ChatGPT workspace was deactivated', 'open', 'account',
			'codex:ws_example', 'system', 'accounts', 1, 1)`,
		`INSERT INTO todo_events (todo_id, at, revision, actor_kind, actor, kind, before, after)
		 VALUES ('tdo_ws', 1, 1, 'system', 'accounts', 'created', '{}', '{}')`,
		`INSERT INTO todos (id, title, state, source_kind, created_by_kind, created_at, updated_at)
		 VALUES ('tdo_mine', 'Call the bank', 'open', 'owner', 'owner', 1, 1)`,
	} {
		_, err := db.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	kept := func(step string) {
		t.Helper()

		assert.Equal(t, []string{"tdo_mine|owner", "tdo_ws|account"},
			ids(t, db, `SELECT id || '|' || source_kind FROM todos ORDER BY id`), step)
		assert.Equal(t, []string{"tdo_ws"}, ids(t, db, `SELECT todo_id FROM todo_events`), step)
	}

	_, err := p.UpTo(ctx, own)
	require.NoError(t, err, "Up")
	kept("after Up")

	_, err = p.DownTo(ctx, before)
	require.NoError(t, err, "Down")
	kept("after Down")

	_, err = p.UpTo(ctx, own)
	require.NoError(t, err, "Up again")
	kept("after Up again")
}
