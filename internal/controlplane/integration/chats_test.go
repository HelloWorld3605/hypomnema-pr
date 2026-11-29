package integration_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration/ststest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/superset/supersettest"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func choice(on bool) *bool { return &on }

// connectKind is one way an account is connected, with the "Use in chats" a new one starts with (issue #1412).
type connectKind struct {
	name        string
	integration string
	start       bool
	// world makes a world that connects this kind; connect connects (or connects again) a label with a choice.
	world func(t *testing.T) (*world, func(label string, chats *bool) (integration.Connection, error))
}

var connectKinds = []connectKind{
	{name: "oauth", integration: integration.GoogleID, start: false, world: func(t *testing.T) (*world,
		func(string, *bool) (integration.Connection, error),
	) {
		w := newWorld(t).withClient()

		return w, func(label string, chats *bool) (integration.Connection, error) {
			started, err := w.svc.Begin(t.Context(), integration.GoogleID, label, []string{"gmail:read"}, chats)
			require.NoError(t, err)

			return w.svc.Complete(t.Context(), integration.GoogleID, started.ID, w.google.consent(started.URL))
		}
	}},
	{name: "app", integration: integration.LarkID, start: false, world: func(t *testing.T) (*world,
		func(string, *bool) (integration.Connection, error),
	) {
		w, _ := larkWorld(t)

		return w, func(label string, chats *bool) (integration.Connection, error) {
			return w.svc.Connect(t.Context(), integration.LarkID, label, integration.App{
				ID: appID, Secret: appSecret, Chats: chats,
			})
		}
	}},
	{name: "sign-in through an app", integration: integration.LarkID, start: true, world: func(t *testing.T) (*world,
		func(string, *bool) (integration.Connection, error),
	) {
		w, _, _, _ := larkUserWorld(t)

		return w, func(label string, chats *bool) (integration.Connection, error) {
			started, err := w.svc.BeginAsUser(t.Context(), integration.LarkID, label, "work", chats)
			require.NoError(t, err)

			return w.svc.Complete(t.Context(), integration.LarkID, started.ID, "")
		}
	}},
	{name: "account", integration: integration.SupersetID, start: false, world: func(t *testing.T) (*world,
		func(string, *bool) (integration.Connection, error),
	) {
		w, s := supersetWorld(t)

		return w, func(label string, chats *bool) (integration.Connection, error) {
			return w.svc.ConnectAccount(t.Context(), integration.SupersetID, label, integration.Account{
				Address: s.URL(), User: supersettest.User, Password: supersettest.Password, Chats: chats,
			})
		}
	}},
	{name: "role", integration: integration.AWSID, start: false, world: func(t *testing.T) (*world,
		func(string, *bool) (integration.Connection, error),
	) {
		w := newWorld(t)
		f := ststest.New(t, map[string]string{readRole: keyID})
		w.svc = integration.New(w.orch, w.vault, w.clock, platform.NewID, integration.AWS()).WithSTS(f.URL)

		return w, func(label string, chats *bool) (integration.Connection, error) {
			return w.svc.ConnectRole(t.Context(), integration.AWSID, label, integration.Role{
				ARN: readRole, Key: "main", AccessKeyID: keyID, SecretAccessKey: "the-secret-access-key", Chats: chats,
			})
		}
	}},
	{name: "device", integration: integration.WhatsAppID, start: true, world: func(t *testing.T) (*world,
		func(string, *bool) (integration.Connection, error),
	) {
		w, p := deviceWorld(t)
		linked := 0

		return w, func(label string, chats *bool) (integration.Connection, error) {
			started, err := w.svc.Begin(t.Context(), integration.WhatsAppID, label, nil, chats)
			require.NoError(t, err)

			linked++
			p.scan(fmt.Sprintf("99966%05d:1@s.whatsapp.net", linked), fmt.Sprintf("+99966%05d", linked))

			return w.svc.Complete(t.Context(), integration.WhatsAppID, started.ID, "")
		}
	}},
}

// listedChats is the "Use in chats" of a label as the Integrations list says it.
func listedChats(t *testing.T, w *world, id, label string) bool {
	t.Helper()

	all, err := w.svc.List(t.Context())
	require.NoError(t, err)

	for _, in := range all {
		for _, c := range in.Connections {
			if in.ID == id && c.Label == label {
				return c.Chats
			}
		}
	}

	t.Fatalf("no connection %s:%s", id, label)

	return false
}

// Scenario: issue #1412. For every kind of account, a new one starts with "Use in chats" on when it is the owner's
// own (a device he links, his sign-in through an app) and off otherwise; a choice the other way is kept; connecting
// a label again with no choice keeps what it has, and with a choice takes it; disconnecting then connecting again is
// a new account, which starts as a new one does.
func TestUseInChatsIsChosenWhileConnecting(t *testing.T) {
	t.Parallel()

	for _, kind := range connectKinds {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()

			w, connect := kind.world(t)

			started, err := connect("main", nil)
			require.NoError(t, err)
			assert.Equal(t, kind.start, started.Chats, "no choice: a new account starts as its kind does")
			assert.Equal(t, kind.start, listedChats(t, w, kind.integration, "main"))

			other, err := connect("other", choice(!kind.start))
			require.NoError(t, err)
			assert.Equal(t, !kind.start, other.Chats, "a choice the other way is kept")

			again, err := connect("main", nil)
			require.NoError(t, err)
			assert.Equal(t, kind.start, again.Chats, "connecting again with no choice keeps the start")

			again, err = connect("other", nil)
			require.NoError(t, err)
			assert.Equal(t, !kind.start, again.Chats, "connecting again with no choice keeps the choice")
			assert.Equal(t, !kind.start, listedChats(t, w, kind.integration, "other"))

			again, err = connect("main", choice(!kind.start))
			require.NoError(t, err)
			assert.Equal(t, !kind.start, again.Chats, "connecting again with a choice takes it")
			assert.Equal(t, !kind.start, listedChats(t, w, kind.integration, "main"))

			_, err = w.svc.Disconnect(t.Context(), kind.integration, "other")
			require.NoError(t, err)

			fresh, err := connect("other", nil)
			require.NoError(t, err)
			assert.Equal(t, kind.start, fresh.Chats, "disconnected, then connected: a new account")
		})
	}
}

// An app checked again with its own app, with no new App ID or secret, takes a choice too, and keeps its own
// without one.
func TestAnAppCheckedAgainTakesAChoice(t *testing.T) {
	t.Parallel()

	w, _ := larkWorld(t)
	ctx := t.Context()

	_, err := w.svc.Connect(ctx, integration.LarkID, "work", integration.App{ID: appID, Secret: appSecret})
	require.NoError(t, err)

	checked, err := w.svc.Connect(ctx, integration.LarkID, "work", integration.App{Chats: choice(true)})
	require.NoError(t, err)
	assert.True(t, checked.Chats)

	checked, err = w.svc.Connect(ctx, integration.LarkID, "work", integration.App{})
	require.NoError(t, err)
	assert.True(t, checked.Chats, "no choice keeps it")
}

// A sign-in that fails keeps nothing, its choice included: the next sign-in of the label without a choice starts
// as a new account does. Two sign-ins begun for one label each keep their own choice until they complete.
func TestTwoSignInsOfOneLabelKeepTheirOwnChoice(t *testing.T) {
	t.Parallel()

	w := newWorld(t).withClient()
	ctx := t.Context()

	failed, err := w.svc.Begin(ctx, integration.GoogleID, "work", []string{"gmail:read"}, choice(true))
	require.NoError(t, err)
	_, err = w.svc.Complete(ctx, integration.GoogleID, failed.ID, "http://localhost:1/?state=another&code=x")
	require.ErrorIs(t, err, integration.ErrSignInFailed)
	assert.Empty(t, w.theGoogle().Connections, "a failed sign-in keeps nothing")

	on, err := w.svc.Begin(ctx, integration.GoogleID, "work", []string{"gmail:read"}, choice(true))
	require.NoError(t, err)
	unsaid, err := w.svc.Begin(ctx, integration.GoogleID, "work", []string{"gmail:read"}, nil)
	require.NoError(t, err)

	conn, err := w.svc.Complete(ctx, integration.GoogleID, unsaid.ID, w.google.consent(unsaid.URL))
	require.NoError(t, err)
	assert.False(t, conn.Chats, "the sign-in begun without a choice does not take the other's")

	conn, err = w.svc.Complete(ctx, integration.GoogleID, on.ID, w.google.consent(on.URL))
	require.NoError(t, err)
	assert.True(t, conn.Chats, "the sign-in begun with a choice takes its own")
}

// A Lark sign-in as the owner that is refused keeps nothing of its choice either.
func TestARefusedSignInAsTheOwnerKeepsNoChoice(t *testing.T) {
	t.Parallel()

	w, _, accounts, _ := larkUserWorld(t)
	ctx := t.Context()

	accounts.mu.Lock()
	accounts.denied = true
	accounts.mu.Unlock()

	started, err := w.svc.BeginAsUser(ctx, integration.LarkID, "me", "work", choice(false))
	require.NoError(t, err)
	_, err = w.svc.Complete(ctx, integration.LarkID, started.ID, "")
	require.ErrorIs(t, err, integration.ErrSignInFailed)

	accounts.mu.Lock()
	accounts.denied = false
	accounts.mu.Unlock()

	conn, err := w.signInAsOwner("me")
	require.NoError(t, err)
	assert.True(t, conn.Chats, "the refused sign-in's choice is not kept")
}

// A linking that ended without a scan, and one a new linking of its label replaced, keep nothing of their choice:
// the linking that brings the account saves its own (issue #1412, beside #1360's given-up link).
func TestAGivenUpLinkKeepsNoChoice(t *testing.T) {
	t.Parallel()

	w, p := deviceWorld(t)
	ctx := t.Context()

	ended, err := w.svc.Begin(ctx, integration.WhatsAppID, "main", nil, choice(false))
	require.NoError(t, err)

	p.mu.Lock()
	p.linking <- messaging.LinkStep{Err: errors.New("no code was scanned in time")}
	close(p.linking)
	p.mu.Unlock()

	_, err = w.svc.Complete(ctx, integration.WhatsAppID, ended.ID, "")
	require.ErrorIs(t, err, integration.ErrSignInFailed)

	_, err = w.svc.Begin(ctx, integration.WhatsAppID, "main", nil, choice(false))
	require.NoError(t, err)
	kept, err := w.svc.Begin(ctx, integration.WhatsAppID, "main", nil, nil)
	require.NoError(t, err)

	p.scan("9996612345:11@s.whatsapp.net", "+9996612345")

	conn, err := w.svc.Complete(ctx, integration.WhatsAppID, kept.ID, "")
	require.NoError(t, err)
	assert.True(t, conn.Chats, "neither the ended nor the replaced linking's choice is kept")
}
