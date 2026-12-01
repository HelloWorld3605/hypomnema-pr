package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

// Scenario (issue #1171): a message a Channel took before messages were kept
// pending was handled when it was taken, so after the migration it is done:
// the next start does not handle it again, and a delivery again is still not
// taken. A message kept after it is pending, with what the service sent,
// until it is finished, which the way back and up again keeps as an id taken.
func TestMessagesTakenBeforeTheyWereKeptPendingAreNotHandledAgain(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	own := migrationVersion(t, "_channel_messages_pending.sql")
	db, p := databaseAt(t, versionBefore(t, own))

	for _, stmt := range []string{
		`INSERT INTO bots (id, name, created_at, updated_at) VALUES ('bot_lark', 'lark', 1, 1)`,
		`INSERT INTO channels (name, kind, app_id, secret, bot_id, mode, owner_id, created_at, updated_at)
			VALUES ('lark', 'lark', 'cli_a', 's', 'bot_lark', 'owner', 'ou_owner', 1, 1)`,
		`INSERT INTO channel_messages (message_id, channel, created_at) VALUES ('om_old', 'lark', 1)`,
	} {
		_, err := db.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	upOne(t, p, own)

	s := New(db, &fakeClock{now: t0}, func(prefix string) string { return prefix + "_new" })
	store := s.Channels()

	pending, err := store.PendingChannelMessages(ctx, "lark")
	require.NoError(t, err)
	assert.Empty(t, pending, "a message taken before is not handled again")

	first, err := store.KeepChannelMessage(ctx, "lark", "om_old", []byte(`{"message":{}}`))
	require.NoError(t, err)
	assert.False(t, first, "nor taken again")

	first, err = store.KeepChannelMessage(ctx, "lark", "om_new", []byte(`{"message":{"Text":"hi"}}`))
	require.NoError(t, err)
	require.True(t, first)

	pending, err = store.PendingChannelMessages(ctx, "lark")
	require.NoError(t, err)
	assert.Equal(t, []string{"om_new"}, pending)

	payload, err := store.PendingChannelMessage(ctx, "lark", "om_new")
	require.NoError(t, err)
	assert.JSONEq(t, `{"message":{"Text":"hi"}}`, string(payload))

	_, err = p.DownTo(ctx, versionBefore(t, own))
	require.NoError(t, err)
	upOne(t, p, own)

	pending, err = store.PendingChannelMessages(ctx, "lark")
	require.NoError(t, err)
	assert.Empty(t, pending, "the way back takes a pending message as done")

	first, err = store.KeepChannelMessage(ctx, "lark", "om_new", []byte(`{}`))
	require.NoError(t, err)
	assert.False(t, first, "and keeps its id")
}

// Scenario (issue #1171): a person's message written into a chat from a
// Channel's pending message marks it done in the same write, so it is written
// once: a second write of it, into the chat or its queue, fails and adds
// nothing. A message that is not kept is not written either.
func TestAChannelsMessageIsWrittenIntoItsChatOnce(t *testing.T) {
	t.Parallel()

	w := newSeedWorld(t)
	ctx := t.Context()
	store := w.s.Channels()

	//nolint:gosec // G101: the name of a vault secret, not a credential
	_, err := store.SetChannel(ctx, channelstore.Channel{
		Name: "lark", AppID: "cli_a", Secret: "lark-channel-lark", Bot: DefaultBotID,
		Mode: channelstore.ChannelOwner, OwnerID: "ou_owner", Enabled: true,
	})
	require.NoError(t, err)

	chat, err := w.s.CreateChat(ctx, "", "Lark")
	require.NoError(t, err)

	first, err := store.KeepChannelMessage(ctx, "lark", "om_1", []byte(`{"message":{}}`))
	require.NoError(t, err)
	require.True(t, first)

	from := &ChannelMessageRef{Channel: "lark", MessageID: "om_1"}
	msg := NewChatMessage{Role: ChatOwner, Text: "fix the login page", Via: ChatViaChannel, From: from}

	_, _, err = w.s.SendOwnerMessage(ctx, chat.ID, msg, false)
	require.NoError(t, err)

	pending, err := store.PendingChannelMessages(ctx, "lark")
	require.NoError(t, err)
	assert.Empty(t, pending, "the write marked it done")

	_, _, err = w.s.SendOwnerMessage(ctx, chat.ID, msg, false)
	require.ErrorIs(t, err, ErrChannelMessageDone)
	_, _, err = w.s.SendOwnerMessage(ctx, chat.ID, msg, true)
	require.ErrorIs(t, err, ErrChannelMessageDone)

	msg.From = &ChannelMessageRef{Channel: "lark", MessageID: "om_never_kept"}
	_, _, err = w.s.SendOwnerMessage(ctx, chat.ID, msg, false)
	require.ErrorIs(t, err, ErrChannelMessageDone)

	msgs, err := w.s.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)
	assert.Len(t, msgs, 1)

	queued, err := w.s.ChatQueue(ctx, chat.ID)
	require.NoError(t, err)
	assert.Empty(t, queued)
}
