package controlplane

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// codexIssuer stands in for auth.openai.com for one login that the owner
// completes at once.
func codexIssuer(t *testing.T) string {
	t.Helper()

	claims := base64.RawURLEncoding.EncodeToString([]byte(
		`{"email":"owner@example.com","https://api.openai.com/auth":` +
			`{"chatgpt_account_id":"acct-chatgpt","chatgpt_plan_type":"plus"}}`))

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/accounts/deviceauth/usercode", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"device_auth_id":"dev-1","user_code":"ABCD-1234","interval":5}`)
	})
	mux.HandleFunc("POST /api/accounts/deviceauth/token", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"authorization_code":"the-code","code_verifier":"v","code_challenge":"c"}`)
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"access_token":"access-never-printed","refresh_token":"refresh-never-printed",`+
			`"id_token":"e30.`+claims+`.sig","expires_in":3600}`)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return srv.URL
}

// Scenario: the owner logs a Codex subscription in on the server. The command
// prints a link and a code and never a token; the account is listed as active
// with its plan; its secret cannot be deleted from under it; removing the
// account removes its tokens too.
func TestOwnerLogsACodexSubscriptionInAndRemovesIt(t *testing.T) {
	t.Parallel()

	cfg := vaultConfig(t, sqlitetest.Migrated(t, orchestration.Migrate), "k1", keygen(t, "k1"))
	cfg.CodexIssuer = codexIssuer(t)

	var printed strings.Builder

	run := func(args ...string) (string, error) {
		var out bytes.Buffer

		err := Command(t.Context(), cfg, args, strings.NewReader(""), &out)
		printed.WriteString(out.String())

		return out.String(), err
	}

	out, err := run("accounts", "login", "codex")
	require.NoError(t, err)
	assert.Contains(t, out, cfg.CodexIssuer+"/codex/device")
	assert.Contains(t, out, "ABCD-1234")
	assert.Contains(t, out, "(codex owner@example.com), plan plus; token until ")

	id := regexp.MustCompile(`account (acc_\w+) `).FindStringSubmatch(out)
	require.Len(t, id, 2, out)

	out, err = run("accounts", "list")
	require.NoError(t, err)
	assert.Contains(t, out, id[1]+"\tcodex\towner@example.com\tactive\t\tactive\tplan plus\ttoken until ")
	assert.Regexp(t, `\tadded \d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ\n$`, out, "when it was added, last")

	out, err = run("secrets", "list")
	require.NoError(t, err)
	secret := strings.ReplaceAll("account-"+id[1], "_", "-")
	assert.Contains(t, out, secret+"\toauth_token_set\t")

	_, err = run("secrets", "rm", secret)
	require.ErrorIs(t, err, vault.ErrInUse)
	require.ErrorContains(t, err, "account codex/owner@example.com")

	out, err = run("accounts", "refresh", id[1])
	require.NoError(t, err)
	assert.Contains(t, out, "refreshed; token until ")

	_, err = run("accounts", "models", id[1], "--all")
	require.ErrorIs(t, err, subscription.ErrNoModelList, "only Antigravity shows its whole list")

	_, err = run("accounts", "rm", id[1])
	require.NoError(t, err)

	out, err = run("accounts", "list")
	require.NoError(t, err)
	assert.Empty(t, out)

	out, err = run("secrets", "list")
	require.NoError(t, err)
	assert.Empty(t, out)

	assert.NotContains(t, printed.String(), "never-printed")

	_, err = run("accounts", "login", "grok")
	require.ErrorIs(t, err, subscription.ErrUnknownVendor)

	_, err = run("accounts", "login", "antigravity")
	require.ErrorContains(t, err, "HYPOMNEMA_ANTIGRAVITY_CLIENT_SECRET")

	_, err = run("accounts", "login")
	require.ErrorIs(t, err, ErrUsage)
}

// Scenario: the vault has no root key yet. A login is refused before the
// owner is sent to a browser, since its tokens would have nowhere to go.
func TestALoginNeedsTheVault(t *testing.T) {
	t.Parallel()

	cfg := migratedConfig(t)
	cfg.CodexIssuer = codexIssuer(t)

	out, err := command(t, cfg, "accounts", "login", "codex")
	require.ErrorIs(t, err, vault.ErrNotConfigured)
	assert.Empty(t, out)
}

// Scenario (issue #1763): `accounts list` says when each account was added; an account Anthropic refused for good
// also says since when it is off, why, and how long it lived, from when it was added to when it went off.
func TestAccountsListSaysWhenAnAccountWasAddedAndHowLongItLived(t *testing.T) {
	t.Parallel()

	path := sqlitetest.Migrated(t, orchestration.Migrate)
	cfg := vaultConfig(t, path, "k1", keygen(t, "k1"))

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	added := time.Date(2026, 11, 30, 11, 26, 0, 0, time.UTC)
	off := added.Add(52*time.Hour + 30*time.Second)
	serving := time.Date(2026, 11, 12, 17, 16, 0, 0, time.UTC)

	_, err = db.ExecContext(t.Context(), `INSERT INTO accounts
		(id, runtime, label, status, position, created_at, updated_at, freed_at, off_code, off_reason, off_at)
		VALUES ('acc_off', 'claude', 'dead@example.com', 'disabled', 1, ?, ?, ?, 'account_refused',
		        'permission_error: This organization has been disabled.', ?),
		       ('acc_on', 'claude', 'live@example.com', 'active', 2, ?, ?, ?, NULL, NULL, NULL)`,
		added.UnixMilli(), off.Add(time.Hour).UnixMilli(), added.UnixMilli(), off.UnixMilli(),
		serving.UnixMilli(), off.UnixMilli(), serving.UnixMilli())
	require.NoError(t, err)

	var out bytes.Buffer
	require.NoError(t, Command(t.Context(), cfg, []string{"accounts", "list"}, strings.NewReader(""), &out))

	assert.Equal(t, "acc_off\tclaude\tdead@example.com\tdisabled\toff since 2026-12-02T15:26:30Z "+
		"(account_refused: permission_error: This organization has been disabled.), lived 2d 4h\t"+
		"added 2026-11-30T11:26:00Z\n"+
		"acc_on\tclaude\tlive@example.com\tactive\t\tadded 2026-11-12T17:16:00Z\n", out.String())
}
