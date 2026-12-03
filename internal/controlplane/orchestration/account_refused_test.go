package orchestration

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
)

// A Claude account Anthropic refused for good (issue #1763).

// tokenSet keeps a vault secret named for an account at a version, as the vault's tables hold it (the payload is never
// read here), and returns the token set as a refusal names it.
func tokenSet(t *testing.T, db *sql.DB, account string, version int) RefusedToken {
	t.Helper()

	ctx := t.Context()
	versionID := fmt.Sprintf("secv_%s_%d", account, version)

	if version == 1 {
		_, err := db.ExecContext(ctx, `INSERT INTO secrets (id, name, kind, current_version_id, created_at, updated_at)
			VALUES (?, ?, 'oauth_token_set', ?, 1, 1)`, "sec_"+account, account, versionID)
		require.NoError(t, err)
	}

	_, err := db.ExecContext(ctx, `INSERT INTO secret_versions (id, secret_id, version_number, payload_keys,
			encryption_scheme, key_id, encrypted_dek, encrypted_dek_nonce, nonce, ciphertext, created_at)
		VALUES (?, ?, ?, '[]', 'aes-256-gcm-envelope-v1', 'k1', zeroblob(48), zeroblob(12), zeroblob(12),
			zeroblob(17), 1)`, versionID, "sec_"+account, version)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE secrets SET current_version_id = ? WHERE id = ?`, versionID, "sec_"+account)
	require.NoError(t, err)

	return RefusedToken{Secret: account, Version: version}
}

// Scenario: Anthropic refused a Claude account for good two days and four hours after it was added, with words that
// hold a token. A refusal of a token set the owner has since signed in over records nothing. That one account goes
// off with why and when, and keeps when it was added; another account of the same organization keeps serving. The
// owner gets one Inbox item that names the account and how long it lived. A second refusal an hour later changes
// nothing, the time first recorded included. Turning the account on clears why and when; a refusal after that is a
// new one.
func TestAClaudeAccountRefusedGoesOffAlone(t *testing.T) {
	t.Parallel()

	s, db, clock := newTestService(t)
	ctx := t.Context()

	login := func(email string) Account {
		t.Helper()

		a, err := s.SaveAccountLogin(ctx, AccountLogin{Runtime: "claude", ExternalID: "org-1", Email: email},
			func(id string) string { return "vault:" + id })
		require.NoError(t, err)

		return a
	}

	added := clock.Now()
	refused, sibling := login("a@example.com"), login("b@example.com")

	clock.now = added.Add(52 * time.Hour)
	at := clock.Now()

	stale := tokenSet(t, db, refused.ID, 1)
	current := tokenSet(t, db, refused.ID, 2)
	tokenSet(t, db, sibling.ID, 1)

	late, err := s.TakeAccountOff(ctx, "claude", refused.ID, stale, "authentication_error: OAuth token has been revoked")
	require.NoError(t, err)
	assert.Equal(t, AccountOff{}, late, "a refusal of a token set signed in over records nothing")

	off, err := s.TakeAccountOff(ctx, "claude", refused.ID, current,
		"authentication_error: OAuth access token has been revoked. Authorization: Bearer sk-ant-oat01-abcdef123456")
	require.NoError(t, err)
	assert.True(t, off.Taken)
	assert.True(t, off.Told)

	byID := func() map[string]Account {
		t.Helper()

		all, err := s.ListAccounts(ctx)
		require.NoError(t, err)

		out := map[string]Account{}
		for _, a := range all {
			out[a.ID] = a
		}

		return out
	}

	got := byID()[refused.ID]
	assert.Equal(t, AccountDisabled, got.Status)
	assert.Equal(t, OffAccountRefused, got.OffCode)
	assert.Equal(t, "authentication_error: OAuth access token has been revoked. Authorization: [removed]",
		got.OffReason)
	require.NotNil(t, got.OffAt)
	assert.Equal(t, at.UnixMilli(), got.OffAt.UnixMilli())
	assert.Equal(t, added.UnixMilli(), got.CreatedAt.UnixMilli(), "when it was added")

	other := byID()[sibling.ID]
	assert.Equal(t, AccountActive, other.Status, "another account of the same organization")
	assert.Empty(t, other.OffCode)
	assert.Nil(t, other.OffAt)

	notice, err := s.Inbox().Get(ctx, off.Notice)
	require.NoError(t, err)
	assert.Equal(t, inboxstore.FromAccount, notice.Source.Kind)
	assert.Equal(t, "claude:"+refused.ID, notice.Source.ID)
	assert.Contains(t, notice.Title, "a@example.com")
	assert.Contains(t, notice.Notes, "2d 4h")
	assert.NotContains(t, notice.Notes, "b@example.com")

	for _, text := range []string{notice.Title, notice.Notes, notice.Source.Quote} {
		assert.NotContains(t, text, "sk-ant")
	}

	clock.now = at.Add(time.Hour)

	again, err := s.TakeAccountOff(ctx, "claude", refused.ID, current,
		"permission_error: This organization has been disabled.")
	require.NoError(t, err)
	assert.False(t, again.Taken)
	assert.False(t, again.Told)
	assert.Equal(t, off.Notice, again.Notice)

	got = byID()[refused.ID]
	assert.Equal(t, at.UnixMilli(), got.OffAt.UnixMilli(), "a second refusal keeps the time first recorded")
	assert.Contains(t, got.OffReason, "OAuth access token has been revoked", "and why")

	require.NoError(t, s.EnableAccount(ctx, refused.ID))

	got = byID()[refused.ID]
	assert.Equal(t, AccountActive, got.Status)
	assert.Empty(t, got.OffCode)
	assert.Empty(t, got.OffReason)
	assert.Nil(t, got.OffAt)

	later, err := s.TakeAccountOff(ctx, "claude", refused.ID, current,
		"permission_error: This organization has been disabled.")
	require.NoError(t, err)
	assert.True(t, later.Taken)
	assert.True(t, later.Told, "a refusal after the owner turned it on is told again")
	assert.NotEqual(t, off.Notice, later.Notice)

	_, err = s.TakeAccountOff(ctx, "codex", sibling.ID, RefusedToken{Secret: sibling.ID, Version: 1}, "refused")
	require.ErrorIs(t, err, ErrInvalid, "the runtime named is the account's")
}

// Scenario: the migration goes down with an account refused for good, another off for its workspace and one in use:
// the refused account stays off, without why or when, since the schema before has no code for it; the others stay
// as they were. Up again, an account can be refused again; a code nobody knows is still refused.
func TestTheAccountRefusedMigrationGoesDownAndUp(t *testing.T) {
	t.Parallel()

	s, db, _ := newTestService(t)
	ctx := t.Context()

	login := func(runtime, external, email string) Account {
		t.Helper()

		a, err := s.SaveAccountLogin(ctx, AccountLogin{Runtime: runtime, ExternalID: external, Email: email},
			func(id string) string { return "vault:" + id })
		require.NoError(t, err)

		return a
	}

	refused, workspace, serving := login("claude", "org-1", "a@example.com"), login("codex", "ws-1", "b@example.com"),
		login("claude", "org-2", "c@example.com")

	_, err := s.TakeAccountOff(ctx, "claude", refused.ID, tokenSet(t, db, refused.ID, 1),
		"permission_error: This organization has been disabled.")
	require.NoError(t, err)
	_, err = s.TakeWorkspaceOff(ctx, "codex", workspace.ID, "deactivated_workspace")
	require.NoError(t, err)

	p, err := provider(db)
	require.NoError(t, err)

	_, err = p.DownTo(ctx, migrationBefore(t, "_claude_account_refused.sql"))
	require.NoError(t, err)

	type row struct {
		status            string
		code, reason, at  any
		created, position int64
	}

	read := func(id string) row {
		t.Helper()

		var r row
		require.NoError(t, db.QueryRowContext(ctx,
			`SELECT status, off_code, off_reason, off_at, created_at, position FROM accounts WHERE id = ?`, id).
			Scan(&r.status, &r.code, &r.reason, &r.at, &r.created, &r.position))

		return r
	}

	down := read(refused.ID)
	assert.Equal(t, "disabled", down.status, "it stays off")
	assert.Nil(t, down.code)
	assert.Nil(t, down.reason)
	assert.Nil(t, down.at)
	assert.NotZero(t, down.created)

	kept := read(workspace.ID)
	assert.Equal(t, "workspace_deactivated", kept.code)
	assert.NotNil(t, kept.at)
	assert.Equal(t, "active", read(serving.ID).status)

	_, err = db.ExecContext(ctx, `UPDATE accounts SET off_code = 'account_refused' WHERE id = ?`, serving.ID)
	require.Error(t, err, "the schema before knows no account_refused")

	require.NoError(t, Migrate(ctx, db), "and up again")

	assert.Equal(t, "workspace_deactivated", read(workspace.ID).code)

	_, err = s.TakeAccountOff(ctx, "claude", serving.ID, tokenSet(t, db, serving.ID, 1),
		"permission_error: This organization has been disabled.")
	require.NoError(t, err)
	assert.Equal(t, OffAccountRefused, read(serving.ID).code)

	_, err = db.ExecContext(ctx, `UPDATE accounts SET off_code = 'nope' WHERE id = ?`, refused.ID)
	require.Error(t, err, "a code nobody knows")
}
