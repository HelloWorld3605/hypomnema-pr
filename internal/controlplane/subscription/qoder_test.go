package subscription_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/qoder/qodertest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario: issue #1736. A Qoder PAT is an account kept as an OpenCode Go key is, against a stand-in for Qoder. Its
// models are its own list, read signed with the job token the PAT is exchanged for, with Sonus and Cantus; the hourly
// refresh makes the seeded provider's list that one, as Go's is made Go's (rosterRuntimes), so 9router-go's rows that
// the account does not have leave it. Its limits on the Models page are its credits, used and when they end. A PAT
// Qoder refuses gives the limits' refusal, and there is no sign-in to begin.
func TestAQoderPATIsAnAccountWithItsModelsAndCredits(t *testing.T) {
	t.Parallel()

	stand := qodertest.New(t)

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	clock := &fakeClock{now: time.Now()}
	orch := orchestration.New(db, clock, platform.NewID)
	secrets := vault.New(db, clock, platform.NewID, keys, orch.AccountsUsingSecretRef)
	vendor := subscription.NewQoder(stand.Endpoints(), clock)
	subs := subscription.New(orch, secrets, clock, slog.New(slog.DiscardHandler), vendor)

	add := func(label, pat string) orchestration.Account {
		name := func(id string) string { return "account-" + strings.ReplaceAll(strings.ToLower(id), "_", "-") }

		a, err := orch.AddTokenAccount(t.Context(), orchestration.QoderRuntime, label,
			func(id string) string { return vault.Ref(name(id)) })
		require.NoError(t, err)

		_, err = secrets.Create(t.Context(), vault.NewSecret{
			Name: name(a.ID), Kind: vault.KindGeneric, Payload: vault.Payload{vault.KeyValue: pat},
		})
		require.NoError(t, err)

		return a
	}

	a := add("pro", stand.PAT)

	models, err := subs.Models(t.Context(), a.ID)
	require.NoError(t, err)

	names := make([]string, 0, len(models))
	for _, m := range models {
		names = append(names, m.Name)
	}

	assert.Equal(t, []string{"cmodel", "dfmodel", "qmodel_latest", "smodel"}, names)
	assert.Equal(t, subscription.ServedModel{
		Name: "dfmodel", Remaining: -1, Window: 128000, Output: 32768, DisplayName: "DeepSeek-V4-Flash",
	}, models[1])

	listed, _, ok := waitServed(t, subs)
	require.True(t, ok)
	assert.Equal(t, names, listed)

	// Each model's full name is the one the list gives it (issue #1750): Sonus and Cantus have theirs too.
	for model, want := range map[string]string{"dfmodel": "DeepSeek-V4-Flash", "cmodel": "Cantus", "smodel": "Sonus"} {
		got, ok := subs.ServedDisplayName(t.Context(), orchestration.QoderRuntime, model)
		assert.True(t, ok, model)
		assert.Equal(t, want, got, model)
	}

	subscription.NewVendorModels(subs, orch.Profiles(), slog.New(slog.DiscardHandler)).Update(t.Context())

	p, err := orch.Profiles().GetProvider(t.Context(), "qoder")
	require.NoError(t, err)
	assert.ElementsMatch(t, names, p.Models, "the provider's list is the account's")

	limits, err := subs.Limits(t.Context(), a.ID, true)
	require.NoError(t, err)
	require.Len(t, limits.Windows, 1)
	assert.Equal(t, "credits", limits.Windows[0].Name)
	assert.InDelta(t, 25, limits.Windows[0].UsedPercent, 0)
	assert.Equal(t, time.UnixMilli(1767225600000).UTC(), limits.Windows[0].ResetsAt)

	refused := add("revoked", "pt-revoked")

	_, err = subs.Limits(t.Context(), refused.ID, true)
	require.ErrorIs(t, err, subscription.ErrLimitsRefused)
	assert.NotContains(t, err.Error(), "pt-revoked")

	_, err = vendor.Begin(t.Context())
	require.ErrorContains(t, err, "accounts add qoder")
}

// waitServed reads what the qoder runtime's accounts are served, once the list being read is in.
func waitServed(t *testing.T, subs *subscription.Service) ([]string, time.Time, bool) {
	t.Helper()

	var (
		names []string
		read  time.Time
		ok    bool
	)

	require.Eventually(t, func() bool {
		names, read, ok = subs.ServedList(t.Context(), orchestration.QoderRuntime)

		return ok
	}, 5*time.Second, 10*time.Millisecond)

	return names, read, ok
}

// Scenario: issue #1752. A Qoder account holds a PAT, which has nothing to refresh: Refresh refuses it as such, not
// as a token set it is not. Reread reads it again at once: its list, each model with its full name and its window
// (the list's own, else 9router-go's table's, else the default), becomes the runtime's list without waiting for the
// hourly reading, and UpdateRuntime makes it the seeded provider's, lite gone, asking no other vendor. Its credits
// are read too.
func TestRereadingAQoderAccountReplacesTheSeed(t *testing.T) {
	t.Parallel()

	stand := qodertest.New(t)
	stand.Models = append(stand.Models,
		map[string]any{"key": "kmodel", "display_name": "Kimi-K2.7", "source": "system", "enable": true},
		map[string]any{"key": "zmodel", "display_name": "Z", "source": "system", "enable": true})

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	clock := &fakeClock{now: time.Now()}
	orch := orchestration.New(db, clock, platform.NewID)
	secrets := vault.New(db, clock, platform.NewID, keys, orch.AccountsUsingSecretRef)
	subs := subscription.New(orch, secrets, clock, slog.New(slog.DiscardHandler),
		subscription.NewQoder(stand.Endpoints(), clock))

	seed, err := orch.Profiles().GetProvider(t.Context(), "qoder")
	require.NoError(t, err)
	require.Contains(t, seed.Models, "lite", "the migration's seed")

	name := "account-qoder-pro"
	a, err := orch.AddTokenAccount(t.Context(), orchestration.QoderRuntime, "pro",
		func(string) string { return vault.Ref(name) })
	require.NoError(t, err)
	_, err = secrets.Create(t.Context(), vault.NewSecret{
		Name: name, Kind: vault.KindGeneric, Payload: vault.Payload{vault.KeyValue: stand.PAT},
	})
	require.NoError(t, err)

	_, err = subs.Refresh(t.Context(), a.ID)
	require.ErrorIs(t, err, subscription.ErrNothingToRefresh)
	assert.NotContains(t, err.Error(), "token set")

	got, err := subs.Reread(t.Context(), a.ID)
	require.NoError(t, err)
	require.NoError(t, got.ModelsErr)
	require.NoError(t, got.LimitsErr)
	assert.True(t, got.ListsModels)
	assert.True(t, got.ReadsLimits)
	assert.Equal(t, orchestration.QoderRuntime, got.Runtime)
	assert.Equal(t, []subscription.ServedModel{
		{Name: "cmodel", Remaining: -1, Window: 180000, Output: 65536, DisplayName: "Cantus"},
		{Name: "dfmodel", Remaining: -1, Window: 128000, Output: 32768, DisplayName: "DeepSeek-V4-Flash"},
		{Name: "kmodel", Remaining: -1, Window: 200000, Output: 65536, DisplayName: "Kimi-K2.7"},
		{Name: "qmodel_latest", Remaining: -1, Window: 180000, Output: 65536, DisplayName: "Qwen3.7-Max"},
		{Name: "smodel", Remaining: -1, Window: 180000, Output: 65536, DisplayName: "Sonus"},
		{Name: "zmodel", Remaining: -1, Window: 131072, DisplayName: "Z"},
	}, got.Models)
	require.Len(t, got.Limits.Windows, 1)

	window, output, ok := subs.ServedLimits(t.Context(), orchestration.QoderRuntime, "kmodel")
	require.True(t, ok)
	assert.Equal(t, [2]int64{200000, 65536}, [2]int64{window, output})

	vendorModels := subscription.NewVendorModels(subs, orch.Profiles(), slog.New(slog.DiscardHandler)).
		WithFreeModels(func(context.Context) ([]subscription.ServedModel, error) {
			t.Error("another vendor was asked")

			return nil, nil
		})
	vendorModels.UpdateRuntime(t.Context(), orchestration.QoderRuntime)

	p, err := orch.Profiles().GetProvider(t.Context(), "qoder")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"cmodel", "dfmodel", "kmodel", "qmodel_latest", "smodel", "zmodel"}, p.Models)
	assert.NotContains(t, p.Models, "lite")
	assert.Equal(t, 1, stand.Count(qodertest.ModelList), "read once, by Reread")

	_, err = subs.Reread(t.Context(), "acc_nobody")
	require.ErrorIs(t, err, orchestration.ErrNotFound)
}
