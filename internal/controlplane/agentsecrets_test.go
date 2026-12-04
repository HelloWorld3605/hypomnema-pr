package controlplane

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging/telegram"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// Made-up values only: none is a real credential.
const (
	fakeNonprodKey = "sk-fake-nonprod-key-0123456789"
	fakeSudo       = "fake-sudo-password"
)

// Scenario (issue #1785): a Bot and a worker read secrets from a real vault through the control plane's wiring, the
// sudo password included. Each read is recorded before the value is returned, and the value is masked from then on:
// in the log too. The owner lists the reads on the client API, which a coordinator's token may not; Telegram's
// credentials are readable like the rest. A control plane that starts again masks every value agents read before.
func TestAgentsReadTheVaultRecordedAndMasked(t *testing.T) {
	t.Parallel()

	a := newVaultAPI(t)
	ctx := t.Context()

	for name, value := range map[string]string{"vmap-llm-nonprod": fakeNonprodKey, "sudo-zm": fakeSudo} {
		_, err := a.tokens.vault.Create(ctx, vault.NewSecret{Name: name, Kind: vault.KindGeneric,
			Payload: vault.Payload{vault.KeyValue: value}})
		require.NoError(t, err)
	}

	_, err := a.tokens.vault.Create(ctx, vault.NewSecret{Name: telegram.APIHashSecret, Kind: vault.KindGeneric,
		Payload: vault.Payload{vault.KeyValue: "fake-telegram-hash"}})
	require.NoError(t, err)

	var logs bytes.Buffer

	mask := secretmask.New()
	logger := slog.New(mask.Handler(slog.NewTextHandler(&logs, nil)))
	secrets := agentSecrets{vault: a.tokens.vault, svc: a.svc, mask: mask}

	names, err := secrets.Names(ctx)
	require.NoError(t, err)
	assert.Len(t, names, 3, "every secret is named, the sudo password's too")

	values, err := secrets.Read(ctx, "vmap-llm-nonprod", orchestration.SecretReadBy{ //nolint:gosec // G101: no credential
		TokenID: "bot vmap in chat cht_1", Actor: orchestration.SecretReadByBot, Tool: true, Bot: "bot_vmap",
		ChatID: "cht_1",
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{vault.KeyValue: fakeNonprodKey}, values)

	worker := orchestration.SecretReadBy{ //nolint:gosec // G101: a reader's name, no credential
		TokenID: "dispatch dsp_1", Actor: orchestration.SecretReadByDispatch, Tool: true, DispatchID: "dsp_1",
	}

	_, err = secrets.Read(ctx, "sudo-zm", worker)
	require.NoError(t, err)

	// Telegram's credentials are readable by agents like every other secret (owner, 2026-12-03).
	botRead := orchestration.SecretReadBy{ //nolint:gosec // G101: a reader's name, no credential
		TokenID: "bot vmap in chat cht_1", Actor: orchestration.SecretReadByBot, Tool: true, Bot: "bot_vmap",
		ChatID: "cht_1",
	}

	for _, by := range []orchestration.SecretReadBy{botRead, worker} {
		got, err := secrets.Read(ctx, telegram.APIHashSecret, by)
		require.NoError(t, err)
		assert.Equal(t, map[string]string{vault.KeyValue: "fake-telegram-hash"}, got)
	}

	logger.Info("telegram said fake-telegram-hash")
	assert.NotContains(t, logs.String(), "fake-telegram-hash")

	logger.Info("worker said " + fakeSudo + " and " + fakeNonprodKey)
	assert.NotContains(t, logs.String(), fakeSudo)
	assert.NotContains(t, logs.String(), fakeNonprodKey)
	assert.Contains(t, logs.String(), "worker said *** and ***")

	status, body, raw, _ := a.call(a.owner, http.MethodGet, "/secret-reads", nil)
	require.Equal(t, http.StatusOK, status, raw)
	assert.NotContains(t, raw, fakeSudo)
	assert.NotContains(t, raw, fakeNonprodKey)

	reads, _ := body["data"].([]any)
	require.Len(t, reads, 4, "each read is a row, the Telegram ones too")
	newest, _ := reads[0].(map[string]any)
	assert.Equal(t, telegram.APIHashSecret, newest["secret"])
	assert.Equal(t, "dispatch", newest["actor"])
	assert.Equal(t, "dsp_1", newest["dispatch_id"])
	assert.Equal(t, true, newest["tool"])

	status, body, _, _ = a.call(a.owner, http.MethodGet, "/secret-reads?secret=vmap-llm-nonprod", nil)
	require.Equal(t, http.StatusOK, status)
	reads, _ = body["data"].([]any)
	require.Len(t, reads, 1)
	bot, _ := reads[0].(map[string]any)
	assert.Equal(t, "bot", bot["actor"])
	assert.Equal(t, "bot_vmap", bot["bot"])
	assert.Equal(t, "cht_1", bot["chat_id"])

	status, _, _, _ = a.call(a.coordinator, http.MethodGet, "/secret-reads", nil)
	assert.Equal(t, http.StatusForbidden, status, "only the owner lists the reads")

	again := secretmask.New()
	maskReadSecrets(ctx, a.svc, a.tokens.vault, again, slog.New(slog.DiscardHandler))
	assert.Equal(t, "*** ***", again.String(fakeNonprodKey+" "+fakeSudo), "a restart masks what agents read before")
}

// Scenario (review round 1 of PR #1789): a Bot reads a secret, the owner rotates it, and the control plane starts
// again. The value the Bot read, the old one, is still masked: the record names the version read, and the vault
// keeps a rotated secret's earlier versions. No value is written anywhere new.
func TestARotatedSecretsReadValueIsStillMaskedAfterARestart(t *testing.T) {
	t.Parallel()

	a := newVaultAPI(t)
	ctx := t.Context()

	_, err := a.tokens.vault.Create(ctx, vault.NewSecret{Name: "rotating-key", Kind: vault.KindGeneric,
		Payload: vault.Payload{vault.KeyValue: "sk-fake-old-0123456789"}})
	require.NoError(t, err)

	secrets := agentSecrets{vault: a.tokens.vault, svc: a.svc, mask: secretmask.New()}
	_, err = secrets.Read(ctx, "rotating-key", orchestration.SecretReadBy{ //nolint:gosec // G101: no credential
		TokenID: "bot b in chat c", Actor: orchestration.SecretReadByBot, Tool: true, Bot: "b", ChatID: "c",
	})
	require.NoError(t, err)

	_, err = a.tokens.vault.Rotate(ctx, "rotating-key", vault.Payload{vault.KeyValue: "sk-fake-new-0123456789"})
	require.NoError(t, err)

	restarted := secretmask.New()
	maskReadSecrets(ctx, a.svc, a.tokens.vault, restarted, slog.New(slog.DiscardHandler))
	assert.Equal(t, "***", restarted.String("sk-fake-old-0123456789"), "the value read is masked")
}

// A deleted or refresh-pruned version still masks a chat's output after a restart.
func TestRetiredVaultVersionsMaskUntilTheLastChatIsGone(t *testing.T) {
	t.Parallel()

	for _, refresh := range []bool{false, true} {
		name := "deleted"
		if refresh {
			name = "refreshed"
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			a := newVaultAPI(t)
			ctx := t.Context()
			v := a.tokens.vault
			const old = "synthetic-retired-access-139"
			const secretName = "retirement-test"

			kind := vault.KindGeneric
			payload := vault.Payload{vault.KeyValue: old}
			if refresh {
				kind = vault.KindOAuthTokenSet
				payload = vault.Payload{vault.KeyAccessToken: old, vault.KeyRefreshToken: "synthetic-refresh-1"}
			}

			_, err := v.Create(ctx, vault.NewSecret{Name: secretName, Kind: kind, Payload: payload})
			require.NoError(t, err)

			reader := agentSecrets{vault: v, svc: a.svc, mask: secretmask.New()}
			var chats []orchestration.Chat
			for range 2 {
				chat, err := a.svc.CreateChat(ctx, "", "")
				require.NoError(t, err)
				chats = append(chats, chat)
				_, err = reader.Read(ctx, secretName, orchestration.SecretReadBy{
					Actor: orchestration.SecretReadByBot, ChatID: chat.ID, Bot: chat.Bot, Tool: true,
				})
				require.NoError(t, err)
			}

			if refresh {
				for n := 1; n <= 2; n++ {
					_, err := v.Refresh(ctx, secretName, n, func(context.Context, vault.Payload) (vault.Refreshed, error) {
						return vault.Refreshed{Payload: vault.Payload{
							vault.KeyAccessToken: "synthetic-access-next", vault.KeyRefreshToken: "synthetic-refresh-next",
						}}, nil
					})
					require.NoError(t, err)
				}

				current, err := v.Open(ctx, secretName)
				require.NoError(t, err)
				assert.Equal(t, 3, current.Version)
			} else {
				status, _, raw, _ := a.call(a.owner, http.MethodDelete, "/secrets/"+secretName, nil)
				require.Equal(t, http.StatusNoContent, status, raw)
				_, err := v.Open(ctx, secretName)
				require.ErrorIs(t, err, vault.ErrNotFound)
				_, err = v.Create(ctx, vault.NewSecret{Name: secretName, Kind: kind,
					Payload: vault.Payload{vault.KeyValue: "synthetic-replacement"}})
				require.NoError(t, err, "a replacement can reuse the deleted name")
			}

			assertMask := func(want string) {
				t.Helper()
				restarted := secretmask.New()
				maskReadSecrets(ctx, a.svc, v, restarted, slog.New(slog.DiscardHandler))
				assert.Equal(t, want, restarted.String(old))
			}
			assertMask("***")
			for i, chat := range chats {
				_, err := a.svc.DeleteChat(ctx, chat.ID)
				require.NoError(t, err)
				_, err = a.svc.Reap(ctx)
				require.NoError(t, err)
				if i == 0 {
					assertMask("***")
				}
			}

			assertMask(old)
			reads, err := a.svc.SecretReads(ctx, secretName, 10)
			require.NoError(t, err)
			assert.Len(t, reads, 2, "destroying a version keeps the audit")
		})
	}
}
