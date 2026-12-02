package subscription_test

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario: the owner adds an OpenRouter API key as an account (issue #1216), as an OpenCode Go key is added: the
// gateway is given the key for the runtime openrouter, there is no sign-in to begin, and nothing to refresh
// (9Router providers/registry/openrouter.js authType apikey).
func TestAnOpenRouterKeyIsAnAccount(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	clock := &fakeClock{now: t0}
	orch := orchestration.New(db, clock, platform.NewID)
	secrets := vault.New(db, clock, platform.NewID, keys, orch.AccountsUsingSecretRef)
	vendor := subscription.NewOpenRouter()
	subs := subscription.New(orch, secrets, clock, slog.New(slog.DiscardHandler), vendor)

	name := func(id string) string { return "account-" + strings.ReplaceAll(strings.ToLower(id), "_", "-") }

	a, err := orch.AddTokenAccount(t.Context(), orchestration.OpenRouterRuntime, "main",
		func(id string) string { return vault.Ref(name(id)) })
	require.NoError(t, err)

	_, err = secrets.Create(t.Context(), vault.NewSecret{
		Name: name(a.ID), Kind: vault.KindGeneric, Payload: vault.Payload{vault.KeyValue: "sk-or-v1-test"},
	})
	require.NoError(t, err)

	token, err := subs.Token(t.Context(), subscription.OpenRouterRuntime, "")
	require.NoError(t, err)
	assert.Equal(t, "sk-or-v1-test", token.AccessToken)
	assert.Equal(t, a.ID, token.AccountID)

	_, err = vendor.Begin(t.Context())
	require.ErrorContains(t, err, "accounts add openrouter")
}
