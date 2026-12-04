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

// Scenario (review of #1645): the owner answers a question by replying to its
// card through a Channel. The answer marks his reply done in the same write,
// so it is acted on once: the reply handled again is refused and changes
// nothing. An answer the question refuses marks nothing, so the reply is
// still pending, and so does an answer from a reply that is not kept.
func TestAChannelsAnswerToAQuestionMarksItsMessageDoneInTheSameWrite(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	store := w.s.Channels()

	//nolint:gosec // G101: the name of a vault secret, not a credential
	_, err := store.SetChannel(ctx, channelstore.Channel{
		Name: "lark", AppID: "cli_a", Secret: "lark-channel-lark", Bot: DefaultBotID,
		Mode: channelstore.ChannelOwner, OwnerID: "ou_owner", Enabled: true,
	})
	require.NoError(t, err)

	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	_, c := w.start(task.ID)
	id := w.ask(c, libraryChoice(AddressOwner))

	for _, m := range []string{"om_refused", "om_reply"} {
		first, err := store.KeepChannelMessage(ctx, "lark", m, []byte(`{"message":{}}`))
		require.NoError(t, err)
		require.True(t, first)
	}

	_, err = w.s.AnswerQuestionFrom(ctx, id, AddressOwner, Answer{Text: "goth"}, &ChannelMessageRef{
		Channel: "lark", MessageID: "om_refused",
	})
	require.ErrorIs(t, err, ErrInvalid, "a question with options takes one of them")

	pending, err := store.PendingChannelMessages(ctx, "lark")
	require.NoError(t, err)
	assert.Equal(t, []string{"om_refused", "om_reply"}, pending, "an answer refused marks nothing")

	reply := &ChannelMessageRef{Channel: "lark", MessageID: "om_reply"}
	_, err = w.s.AnswerQuestionFrom(ctx, id, AddressOwner, Answer{Option: choice(0)}, reply)
	require.NoError(t, err)
	assert.Equal(t, QuestionAnswered, w.question(id).Status)

	pending, err = store.PendingChannelMessages(ctx, "lark")
	require.NoError(t, err)
	assert.Equal(t, []string{"om_refused"}, pending, "the answer marked its reply done")

	_, err = w.s.AnswerQuestionFrom(ctx, id, AddressOwner, Answer{Option: choice(0)}, reply)
	require.ErrorIs(t, err, ErrChannelMessageDone, "the reply handled again is refused")

	_, err = w.s.AnswerQuestionFrom(ctx, id, AddressOwner, Answer{Option: choice(0)}, &ChannelMessageRef{
		Channel: "lark", MessageID: "om_never_kept",
	})
	require.ErrorIs(t, err, ErrChannelMessageDone)
}

// Scenario (review of #1645): the owner's /new through a Channel starts his
// chat over and is marked done in the same write, so it starts it over once:
// handled again it is refused and his chat stays the one it made. A group
// that is idle starts over with no message marked.
func TestNewThroughAChannelIsMarkedDoneInTheWriteThatStartsTheChatOver(t *testing.T) {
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

	_, err = w.s.ChannelChatFor(ctx, "lark", "oc_dm", "ou_owner", "")
	require.NoError(t, err)

	first, err := store.KeepChannelMessage(ctx, "lark", "om_new", []byte(`{"message":{}}`))
	require.NoError(t, err)
	require.True(t, first)

	from := &ChannelMessageRef{Channel: "lark", MessageID: "om_new"}
	started, err := w.s.ResetChannelChat(ctx, "lark", "oc_dm", "", from)
	require.NoError(t, err)

	pending, err := store.PendingChannelMessages(ctx, "lark")
	require.NoError(t, err)
	assert.Empty(t, pending, "the /new is done")

	_, err = w.s.ResetChannelChat(ctx, "lark", "oc_dm", "", from)
	require.ErrorIs(t, err, ErrChannelMessageDone)

	now, err := store.ChannelChat(ctx, "lark", "oc_dm")
	require.NoError(t, err)
	assert.Equal(t, started.ChatID, now.ChatID, "the chat is started over once")

	idle, err := w.s.ResetChannelChat(ctx, "lark", "oc_dm", "", nil)
	require.NoError(t, err)
	assert.NotEqual(t, started.ChatID, idle.ChatID)
}

// Scenario (issue #1745): a mention in an unlisted group adds the group and
// marks the pending message done in the same write, so replaying the message
// after the group is removed is refused and does not re-add the group.
func TestUnlistedGroupMentionIsMarkedDoneInTheWriteThatAddsTheGroup(t *testing.T) {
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

	first, err := store.KeepChannelMessage(ctx, "lark", "om_unlisted", []byte(`{"message":{}}`))
	require.NoError(t, err)
	require.True(t, first)

	require.NoError(t, store.JoinChannelGroupFrom(ctx, "lark", "oc_unlisted", "", "om_unlisted"))

	pending, err := store.PendingChannelMessages(ctx, "lark")
	require.NoError(t, err)
	assert.Empty(t, pending, "the message is done")

	groups, err := store.ChannelGroups(ctx, "lark")
	require.NoError(t, err)
	require.Len(t, groups, 1)
	assert.Equal(t, "oc_unlisted", groups[0].ChatID)

	require.NoError(t, store.LeaveChannelGroup(ctx, "lark", "oc_unlisted"))

	err = store.JoinChannelGroupFrom(ctx, "lark", "oc_unlisted", "", "om_unlisted")
	require.ErrorIs(t, err, ErrChannelMessageDone)

	err = store.JoinChannelGroupFrom(ctx, "lark", "oc_never", "", "om_never_kept")
	require.ErrorIs(t, err, ErrChannelMessageDone)

	groups, err = store.ChannelGroups(ctx, "lark")
	require.NoError(t, err)
	assert.Empty(t, groups, "replaying a done or unknown message does not add a group")
}
