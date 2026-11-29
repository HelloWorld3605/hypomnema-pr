package clientapi

import (
	"bytes"
	"log/slog"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging/telegram"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func TestTelegramClientSetup(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	w.srv.logger = logger
	device, err := telegram.Open(ctx, filepath.Join(t.TempDir(), "telegram.db"), w.secrets, logger)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, device.Close()) })
	account := integration.New(w.svc, w.secrets, platform.SystemClock{}, platform.NewID, integration.Telegram())
	w.srv.WithIntegrations(account.WithDevices(integration.TelegramID, device.Device()))
	owner, _ := w.token("owner", bearertoken.Owner)
	coordinator, _ := w.token("coordinator", bearertoken.Coordinator)

	const fakeID, fakeHash = "12345678", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const nextID, nextHash = "87654321", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	checkRedacted := func(body []byte) {
		t.Helper()

		for _, value := range []string{fakeID, fakeHash, nextID, nextHash, "fake-invalid-hash"} {
			assert.NotContains(t, string(body), value)
		}
	}
	put := func(client *openapi.ClientWithResponses, id, hash string, status int) {
		t.Helper()

		res, err := client.PutIntegrationClientWithResponse(ctx, integration.TelegramID,
			openapi.NewIntegrationClient{ClientId: id, ClientSecret: &hash})
		require.NoError(t, err)
		checkRedacted(res.Body)
		require.Equal(t, status, res.StatusCode(), string(res.Body))
		if status == http.StatusOK {
			assert.Nil(t, res.JSON200.Unready)
		}
	}
	ready := func(want bool) {
		t.Helper()

		res, err := owner.ListIntegrationsWithResponse(ctx)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, res.StatusCode())
		checkRedacted(res.Body)
		require.Len(t, res.JSON200.Data, 1)
		assert.Equal(t, want, res.JSON200.Data[0].Unready == nil)
	}
	value := func(name, want string, version int) {
		t.Helper()

		secret, err := w.secrets.Open(ctx, name)
		require.NoError(t, err)
		assert.Equal(t, want, secret.Payload[vault.KeyValue])
		assert.Equal(t, version, secret.Version)
	}

	ready(false)
	put(coordinator, fakeID, fakeHash, http.StatusForbidden)
	put(owner, "0", fakeHash, http.StatusBadRequest)
	put(owner, "2147483648", fakeHash, http.StatusBadRequest)
	put(owner, fakeID, "fake-invalid-hash", http.StatusBadRequest)
	ready(false)

	// SQLite rejects the second secret's write. This exercises the production transaction
	// during both first setup and replacement, without calling Telegram.
	w.exec(`CREATE TRIGGER refuse_hash BEFORE INSERT ON secret_versions
		WHEN (SELECT name FROM secrets WHERE id = NEW.secret_id) = 'telegram-api-hash'
		BEGIN SELECT RAISE(ABORT, 'test refused the hash write'); END`)
	put(owner, fakeID, fakeHash, http.StatusInternalServerError)
	_, err = w.secrets.Get(ctx, telegram.APIIDSecret)
	require.ErrorIs(t, err, vault.ErrNotFound)
	ready(false)
	w.exec("DROP TRIGGER refuse_hash")

	put(owner, fakeID, fakeHash, http.StatusOK)
	value(telegram.APIIDSecret, fakeID, 1)
	value(telegram.APIHashSecret, fakeHash, 1)
	ready(true)

	w.exec(`CREATE TRIGGER refuse_hash BEFORE INSERT ON secret_versions
		WHEN (SELECT name FROM secrets WHERE id = NEW.secret_id) = 'telegram-api-hash'
		BEGIN SELECT RAISE(ABORT, 'test refused the hash write'); END`)
	put(owner, nextID, nextHash, http.StatusInternalServerError)
	value(telegram.APIIDSecret, fakeID, 1)
	value(telegram.APIHashSecret, fakeHash, 1)
	ready(true)
	w.exec("DROP TRIGGER refuse_hash")

	// A generic value entered in the Vault still works, and the card can replace it.
	_, err = w.secrets.Rotate(ctx, telegram.APIIDSecret, vault.Payload{vault.KeyValue: " 11111111\n"})
	require.NoError(t, err)
	_, err = w.secrets.Rotate(ctx, telegram.APIHashSecret, vault.Payload{vault.KeyValue: "legacy-fake-value"})
	require.NoError(t, err)
	ready(true)
	put(owner, nextID, nextHash, http.StatusOK)
	value(telegram.APIIDSecret, nextID, 3)
	value(telegram.APIHashSecret, nextHash, 3)
	assert.Contains(t, logs.String(), "test refused the hash write")
	checkRedacted(logs.Bytes())
}
