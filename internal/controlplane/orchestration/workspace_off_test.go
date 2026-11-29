package orchestration

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
)

// A deactivated ChatGPT workspace (issue #1414).

// Scenario: ChatGPT refused an account because its workspace was deactivated, with a message that holds a token.
// Both accounts of that workspace go off with why, the account of another workspace keeps serving, and the owner gets
// one Inbox item naming the accounts and the keys that used them in the last week, the key used before that left out.
// Neither the account nor the item keeps the token.
func TestADeactivatedWorkspaceGoesOffWithOneNotice(t *testing.T) {
	t.Parallel()

	s, db, clock := newTestService(t)
	ctx := t.Context()

	login := func(workspace, email string) Account {
		t.Helper()

		a, err := s.SaveAccountLogin(ctx, AccountLogin{Runtime: "codex", ExternalID: workspace, Email: email},
			func(id string) string { return "vault:" + id })
		require.NoError(t, err)

		return a
	}

	first, second, other := login("ws-1", "a@example.com"), login("ws-1", "b@example.com"),
		login("ws-2", "c@example.com")

	now := clock.Now()
	for i, row := range []struct {
		key, account string
		at           time.Time
	}{
		{"recent", first.ID, now.Add(-24 * time.Hour)},
		{"old", second.ID, now.Add(-8 * 24 * time.Hour)},
		{"elsewhere", other.ID, now.Add(-time.Hour)},
	} {
		_, err := db.ExecContext(ctx, fmt.Sprintf(`INSERT INTO gateway_keys (id, name, key_hash, models, created_at)
			VALUES ('gwk_%d', %q, 'h%d', '["*"]', 1)`, i, row.key, i))
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, fmt.Sprintf(`INSERT INTO gateway_usage (id, key_id, model, provider,
			upstream_model, stream, attempts, outcome, status, duration_ms, created_at, account_id)
			VALUES ('gwu_%d', 'gwk_%d', 'sol', 'codex-subscription', 'gpt', 1, 1, 'ok', 200, 5, %d, %q)`,
			i, i, row.at.UnixMilli(), row.account))
		require.NoError(t, err)
	}

	off, err := s.TakeWorkspaceOff(ctx, "codex", first.ID,
		"deactivated_workspace: Workspace off. Authorization: Bearer eyJhbGciOi.eyJzdWIiOiIx.c2lnbmF0dXJl "+
			"sk-proj-abcdef123456")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{first.ID, second.ID}, off.Taken)
	assert.Equal(t, []string{"recent"}, off.Keys, "the keys of the last 7 days that used the workspace")
	assert.True(t, off.Told)

	accounts, err := s.ListAccounts(ctx)
	require.NoError(t, err)

	for _, a := range accounts {
		if a.ID == other.ID {
			assert.Equal(t, AccountActive, a.Status, "another workspace")
			assert.Empty(t, a.OffCode)

			continue
		}

		assert.Equal(t, AccountDisabled, a.Status)
		assert.Equal(t, OffWorkspaceDeactivated, a.OffCode)
		require.NotNil(t, a.OffAt)
		assert.Equal(t, now.UnixMilli(), a.OffAt.UnixMilli())
		assert.Contains(t, a.OffReason, "deactivated_workspace: Workspace off.")
		assert.NotContains(t, a.OffReason, "eyJ")
		assert.NotContains(t, a.OffReason, "sk-proj")
	}

	notice, err := s.Inbox().Get(ctx, off.Notice)
	require.NoError(t, err)
	assert.Equal(t, inboxstore.FromAccount, notice.Source.Kind)
	assert.Equal(t, "codex:ws-1", notice.Source.ID)
	assert.Equal(t, inboxstore.Open, notice.State)
	assert.Equal(t, inboxstore.Me, notice.Assignee.Kind)
	assert.Contains(t, notice.Notes, "a@example.com")
	assert.Contains(t, notice.Notes, "b@example.com")
	assert.NotContains(t, notice.Notes, "c@example.com")
	assert.Contains(t, notice.Notes, "recent")
	assert.NotContains(t, notice.Notes, "old")

	for _, text := range []string{notice.Title, notice.Notes, notice.Source.Quote} {
		assert.NotContains(t, text, "eyJ")
		assert.NotContains(t, text, "sk-proj")
	}

	// The second account's refusal at the same deactivation takes nothing more and adds no notice.
	again, err := s.TakeWorkspaceOff(ctx, "codex", second.ID, "deactivated_workspace")
	require.NoError(t, err)
	assert.Empty(t, again.Taken)
	assert.False(t, again.Told)
	assert.Equal(t, off.Notice, again.Notice)
}

// Scenario: the migration goes down with an item about accounts in the Inbox: that item goes, the others stay.
func TestTheWorkspaceMigrationGoesDown(t *testing.T) {
	t.Parallel()

	s, db, _ := newTestService(t)
	ctx := t.Context()

	a, err := s.SaveAccountLogin(ctx, AccountLogin{Runtime: "codex", ExternalID: "ws-1", Email: "a@example.com"},
		func(id string) string { return "vault:" + id })
	require.NoError(t, err)

	_, err = s.TakeWorkspaceOff(ctx, "codex", a.ID, "deactivated_workspace")
	require.NoError(t, err)

	_, err = s.Inbox().Create(ctx, inboxstore.Actor{Kind: inboxstore.Owner}, inboxstore.NewTodo{
		Title: "by hand", State: inboxstore.Open, Source: inboxstore.Source{Kind: inboxstore.ByHand},
		Assignee: inboxstore.Assignee{Kind: inboxstore.Me}, Due: inboxstore.Due{Kind: inboxstore.DueNone},
	})
	require.NoError(t, err)

	p, err := provider(db)
	require.NoError(t, err)

	_, err = p.DownTo(ctx, migrationBefore(t, "_workspace_deactivated.sql"))
	require.NoError(t, err)

	var kinds []string

	rows, err := db.QueryContext(ctx, `SELECT source_kind FROM todos`)
	require.NoError(t, err)

	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var kind string
		require.NoError(t, rows.Scan(&kind))
		kinds = append(kinds, kind)
	}

	require.NoError(t, rows.Err())
	assert.Equal(t, []string{"owner"}, kinds)

	require.NoError(t, Migrate(ctx, db), "and up again")
}
