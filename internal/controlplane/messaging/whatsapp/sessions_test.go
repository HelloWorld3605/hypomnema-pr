package whatsapp

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
)

// putDevice saves a linked device in a sessions file, as a pairing saves it. Its number is a fake one.
func putDevice(t *testing.T, container *sqlstore.Container, number string) string {
	t.Helper()

	device := container.NewDevice()
	me := types.NewADJID(number, 0, 7)
	device.ID = &me
	device.Account = &waAdv.ADVSignedDeviceIdentity{
		Details: []byte{0}, AccountSignature: make([]byte, 64), AccountSignatureKey: make([]byte, 32),
		DeviceSignature: make([]byte, 64),
	}
	require.NoError(t, container.PutDevice(t.Context(), device))

	return me.String()
}

// Scenario (issue #2153): the owner's WhatsApp session, whatsapp:main, is in whatsapp.db beside the Channels'
// own file. The Channels' sessions never open that file, and a Channel naming the owner's device finds nothing to
// open or forget: the owner's session stays as it was. A device linked for a Channel, in the Channels' file, is
// opened.
func TestAChannelNeverOpensTheOwnersSession(t *testing.T) {
	t.Parallel()

	dir, logger := t.TempDir(), slog.New(slog.DiscardHandler)

	owner, err := Open(t.Context(), filepath.Join(dir, OwnerSessionsFile), logger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close() })

	ownerDevice := putDevice(t, owner.container, "15550100001")

	_, err = OpenSessions(t.Context(), filepath.Join(dir, OwnerSessionsFile), logger)
	require.Error(t, err, "the owner's file is never the Channels'")

	sessions, err := OpenSessions(t.Context(), filepath.Join(dir, ChannelSessionsFile), logger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sessions.Close() })

	sessions.connect = func(context.Context, *whatsmeow.Client) error {
		t.Error("nothing reaches WhatsApp")

		return context.Canceled
	}

	_, err = sessions.Client(t.Context(), ownerDevice)
	require.ErrorIs(t, err, ErrNotLinked, "a Channel naming the owner's device opens nothing")
	require.NoError(t, sessions.Forget(t.Context(), ownerDevice))

	jid, err := types.ParseJID(ownerDevice)
	require.NoError(t, err)
	kept, err := owner.container.GetDevice(t.Context(), jid)
	require.NoError(t, err)
	assert.NotNil(t, kept, "forgetting it as a Channel's leaves the owner's session")

	botDevice := putDevice(t, sessions.container, "15550100000")
	client, err := sessions.Client(t.Context(), botDevice)
	require.NoError(t, err, "the Channel's own device is opened")
	assert.Equal(t, botDevice, client.Store.ID.String())
}

// Scenario (issue #2153, review of PR #2184): the Channels' sessions file is a hard link to the owner's whatsapp.db,
// as an operator could make it in the data directory. Its name is the Channels', but it is the owner's file: it is
// refused, as a symlink to it is, and the owner's device is not read through it.
func TestAHardLinkToTheOwnersSessionIsNotTheChannels(t *testing.T) {
	t.Parallel()

	dir, logger := t.TempDir(), slog.New(slog.DiscardHandler)

	owner, err := Open(t.Context(), filepath.Join(dir, OwnerSessionsFile), logger)
	require.NoError(t, err)
	putDevice(t, owner.container, "15550100001")
	require.NoError(t, owner.Close())

	require.NoError(t, os.Link(filepath.Join(dir, OwnerSessionsFile), filepath.Join(dir, ChannelSessionsFile)))

	sessions, err := OpenSessions(t.Context(), filepath.Join(dir, ChannelSessionsFile), logger)
	if err == nil {
		_ = sessions.Close()
	}

	require.Error(t, err, "a hard link to the owner's file is never the Channels'")
}
