package subscription

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// countedAccounts counts the reads of every account; fail makes the next one fail.
type countedAccounts struct {
	*orchestration.Service

	lists atomic.Int64
	fail  atomic.Bool
}

func (c *countedAccounts) ListAccounts(ctx context.Context) ([]orchestration.Account, error) {
	c.lists.Add(1)
	if c.fail.CompareAndSwap(true, false) {
		return nil, errors.New("the database is gone")
	}

	return c.Service.ListAccounts(ctx)
}

type listWorld struct {
	accounts *countedAccounts
	vault    *vault.Service
	subs     *Service
}

// newListWorld has an account in each state List tells apart: active with a token ending, its secret rotated;
// needing a new login; with no secret; with no secret named; disabled; and a Muse account, which List leaves out.
func newListWorld(t *testing.T) listWorld {
	t.Helper()

	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	clock := platform.SystemClock{}
	orch := orchestration.New(db, clock, platform.NewID)
	v := vault.New(db, clock, platform.NewID, keys, orch.AccountsUsingSecretRef)
	w := listWorld{accounts: &countedAccounts{Service: orch}, vault: v}
	w.subs = New(w.accounts, v, clock, slog.New(slog.DiscardHandler))

	add := func(runtime, name string, secret bool) orchestration.Account {
		a, err := orch.SaveAccountLogin(ctx, orchestration.AccountLogin{Runtime: runtime, ExternalID: name, Label: name},
			func(id string) string {
				if name == "unnamed" {
					return ""
				}

				return vault.Ref(secretName(id))
			})
		require.NoError(t, err)

		if secret {
			_, err = v.Create(ctx, vault.NewSecret{
				Name: secretName(a.ID), Kind: vault.KindOAuthTokenSet,
				Payload:              vault.Payload{vault.KeyAccessToken: name, vault.KeyRefreshToken: "renewal"},
				AccessTokenExpiresAt: time.Now().Add(time.Hour).Truncate(time.Millisecond),
			})
			require.NoError(t, err)
		}

		return a
	}

	rotated := add("codex", "rotated", true)
	_, err = v.RotateTokenSet(ctx, secretName(rotated.ID), vault.Refreshed{
		Payload: vault.Payload{vault.KeyAccessToken: "second", vault.KeyRefreshToken: "renewal"},
	})
	require.NoError(t, err)
	add("claude", "active", true)
	relogin := add("codex", "relogin", true)
	require.NoError(t, v.MarkLoginRequired(ctx, secretName(relogin.ID), 1))
	add("codex", "no-secret", false)
	add("codex", "unnamed", false)
	off := add("codex", "disabled", true)
	require.NoError(t, orch.DisableAccount(ctx, off.ID))
	add(orchestration.MuseRuntime, "muse", true)

	return w
}

// listOneByOne is List as it read before issue #1582, each account's secret read on its own: the answer List must
// still give.
func listOneByOne(ctx context.Context, w listWorld) ([]Account, error) {
	accounts, err := w.accounts.Service.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}

	var out []Account
	for _, a := range accounts {
		if a.Runtime == orchestration.MuseRuntime {
			continue
		}

		name, ok := vault.NameFromRef(a.SecretRef)
		if !ok {
			out = append(out, Account{Account: a})

			continue
		}

		sec, err := w.vault.Get(ctx, name)
		switch {
		case errors.Is(err, vault.ErrNotFound):
			out = append(out, Account{Account: a, State: StateNoTokens})

			continue
		case err != nil:
			return nil, fmt.Errorf("reading the tokens of account %s: %w", a.ID, err)
		}

		state := StateActive
		if sec.LoginRequired {
			state = StateLoginRequired
		}
		out = append(out, Account{Account: a, State: state, AccessTokenExpiresAt: sec.AccessTokenExpiresAt,
			secretVersion: sec.Version, secretKind: sec.Kind})
	}

	return out, nil
}

// Scenario: the accounts are listed with their secrets read in one batch (issue #1582). Every account, in every
// state, is given as reading each one's secret on its own gives it, and so is it within a request that reads the
// accounts once.
func TestListGivesWhatReadingEachSecretGives(t *testing.T) {
	t.Parallel()

	w := newListWorld(t)
	ctx := t.Context()

	want, err := listOneByOne(ctx, w)
	require.NoError(t, err)
	require.Len(t, want, 6, "every account but Muse's")

	states := map[string]State{}
	for _, a := range want {
		states[a.Label] = a.State
	}
	assert.Equal(t, map[string]State{
		"rotated": StateActive, "active": StateActive, "relogin": StateLoginRequired, "no-secret": StateNoTokens,
		"unnamed": "", "disabled": StateActive,
	}, states, "the world has each state")

	got, err := w.subs.List(ctx)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	once, err := w.subs.List(WithAccountsRead(ctx))
	require.NoError(t, err)
	assert.Equal(t, want, once)
}

// Scenario: a request that asks about each of a hundred models reads the accounts once (issue #1582). Every List
// of it, and every read built on List, gives what its first List read; a request without it, or work that outlives
// the request, reads them again; a failed read is not kept.
func TestARequestThatReadsTheAccountsOnceReadsThemOnce(t *testing.T) {
	t.Parallel()

	w := newListWorld(t)
	ctx := WithAccountsRead(t.Context())
	assert.Equal(t, ctx, WithAccountsRead(ctx), "a request that reads them once already keeps its read")

	first, err := w.subs.List(ctx)
	require.NoError(t, err)

	first[0].Label = "changed by a caller"
	for range 100 {
		again, err := w.subs.List(ctx)
		require.NoError(t, err)
		assert.NotEqual(t, "changed by a caller", again[0].Label, "each caller has its own slice")

		_, err = w.subs.Get(ctx, again[1].ID)
		require.NoError(t, err)
	}
	assert.EqualValues(t, 1, w.accounts.lists.Load())

	// A list of models read meanwhile may have changed an account (issue #1595): the next List reads them again, once.
	w.subs.listsRead.Add(1)
	for range 10 {
		_, err = w.subs.List(ctx)
		require.NoError(t, err)
	}
	assert.EqualValues(t, 2, w.accounts.lists.Load(), "a list of models read since is read again once")

	_, err = w.subs.List(t.Context())
	require.NoError(t, err)
	_, err = w.subs.List(withoutAccountsRead(ctx))
	require.NoError(t, err)
	assert.EqualValues(t, 4, w.accounts.lists.Load(), "outside the request the accounts are read again")

	failing := WithAccountsRead(t.Context())
	w.accounts.fail.Store(true)
	_, err = w.subs.List(failing)
	require.Error(t, err)
	_, err = w.subs.List(failing)
	require.NoError(t, err)
	assert.EqualValues(t, 6, w.accounts.lists.Load(), "a failed read is read again")
}
