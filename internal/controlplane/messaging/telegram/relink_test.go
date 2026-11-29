package telegram

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// relinkDevice is this Service as the Integrations link it, with the linking played by the test: a QR link's steps
// come from the test, as Telegram's answers would, and a link by phone asks for the number.
type relinkDevice struct {
	svc *Service

	mu    sync.Mutex
	qr    chan messaging.LinkStep
	qrCtx context.Context //nolint:containedctx // The test reads whether the QR link was given up.
}

func (d *relinkDevice) Link(ctx context.Context) (<-chan messaging.LinkStep, error) {
	steps := make(chan messaging.LinkStep, 2)
	steps <- messaging.LinkStep{Code: "tg://login?token=dGVzdA==", Expires: time.Now().Add(30 * time.Second)}

	d.mu.Lock()
	d.qr, d.qrCtx = steps, ctx
	d.mu.Unlock()

	return steps, nil
}

func (d *relinkDevice) LinkByPhone(context.Context) (<-chan messaging.LinkStep, error) {
	steps := make(chan messaging.LinkStep, 1)
	steps <- messaging.LinkStep{Ask: &messaging.Ask{
		Field: messaging.AskPhone, Answer: func(context.Context, string) error { return nil },
	}}

	return steps, nil
}

func (d *relinkDevice) Open(ctx context.Context, id string) (messaging.Account, error) {
	return d.svc.Open(ctx, id)
}

// accept is the phone accepting the QR code shown: Telegram authorizes a new session of the owner's account, which
// replaces the one kept under his user id, and the link answers it, connected to fake.
func (d *relinkDevice) accept(t *testing.T, fake *fakeTelegram, session string) *Account {
	t.Helper()

	acc, err := d.svc.linked(t.Context(), owner, []byte(session))
	require.NoError(t, err)
	acc.setClient(fake)

	d.mu.Lock()
	defer d.mu.Unlock()

	d.qr <- messaging.LinkStep{Account: acc}
	close(d.qr)

	return acc
}

// relinkWorld is the Integrations over a real orchestration store and vault, with this package's Service on a real
// telegram.db as Telegram's device.
func relinkWorld(t *testing.T) (*integration.Service, *relinkDevice, *orchestration.Service) {
	t.Helper()

	path := sqlitetest.Migrated(t, orchestration.Migrate)
	db, err := sqlite.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	clock := platform.SystemClock{}
	orch := orchestration.New(db, clock, platform.NewID)
	secrets := vault.New(db, clock, platform.NewID, keys, func(ctx context.Context, ref string) ([]string, error) {
		name, _ := vault.NameFromRef(ref)

		return orch.ConnectionsUsingSecret(ctx, name)
	})

	dev := &relinkDevice{svc: openService(t, "", fakeSecrets{})}
	svc := integration.New(orch, secrets, clock, platform.NewID, integration.Telegram()).
		WithDevices(integration.TelegramID, dev)

	return svc, dev, orch
}

// Review of PR #1419 (issue #1360): the owner links his Telegram again by QR, then presses "Use phone number" just
// as his phone accepts the QR code. Telegram has already replaced the session kept under his user id when the link
// answers, so the account the abandoned link brings is the one his Connection uses: it is not logged out, and the
// session and the chats kept of it stay, as does the Connection.
func TestALinkAgainGivenUpAfterTheQRWasAcceptedKeepsTheConnection(t *testing.T) {
	t.Parallel()

	svc, dev, _ := relinkWorld(t)
	ctx := t.Context()

	first, err := svc.Begin(ctx, integration.TelegramID, "main", nil, nil)
	require.NoError(t, err)
	dev.accept(t, newFakeTelegram(), `{"Version":1}`)
	_, err = svc.Complete(ctx, integration.TelegramID, first.ID, "")
	require.NoError(t, err)

	require.NoError(t, dev.svc.store.keepChat(ctx, "42",
		chatInfo{id: "user:7", kind: kindDirect, name: "Mai", listed: true}))

	again, err := svc.Begin(ctx, integration.TelegramID, "main", nil, nil)
	require.NoError(t, err)

	byPhone, err := svc.LinkByPhone(ctx, integration.TelegramID, "main", nil)
	require.NoError(t, err)
	require.NotNil(t, byPhone.Ask)

	dev.mu.Lock()
	given := dev.qrCtx
	dev.mu.Unlock()
	require.Error(t, given.Err(), "the link by phone ended the QR link")

	fake := newFakeTelegram()
	dev.accept(t, fake, `{"Version":2}`)

	_, err = svc.Complete(ctx, integration.TelegramID, again.ID, "")
	require.ErrorIs(t, err, integration.ErrSignInFailed, "the QR link was given up")

	assert.False(t, fake.loggedOut, "the session his Connection uses is not logged out")

	data, _, err := dev.svc.store.session(ctx, "42")
	require.NoError(t, err, "the session is still kept")
	assert.JSONEq(t, `{"Version":2}`, string(data))

	chats, err := svc.Chats(ctx, integration.TelegramID, "main", 10)
	require.NoError(t, err, "the Connection still reads its account")
	require.Len(t, chats, 1, "the chats kept stay")
	assert.Equal(t, "Mai", chats[0].Name)

	all, err := svc.List(ctx)
	require.NoError(t, err)
	require.Len(t, all[0].Connections, 1)
	assert.Equal(t, "main", all[0].Connections[0].Label)
}
