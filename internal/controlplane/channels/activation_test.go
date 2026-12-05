package channels_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

// Scenario (issue #2153): in a group that is on, a reply to the bot's own message asks it as a mention does
// (OpenClaw docs/channels/whatsapp.md:316 and 322, Hermes whatsapp_common.py:224-226); a reply to another member's
// message does not, and is kept as context for the next question.
func TestAReplyToTheBotIsAMention(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.lark.groups = []channels.Group{{ChatID: team, Name: "Maps team"}}
	w.setUp(channelstore.ChannelOwner)
	w.waitGroups(t, team+" (Maps team): off")

	_, err := w.svc.SetGroup(t.Context(), main, team, true)
	require.NoError(t, err)

	toMember := inGroup("om_1", ownerID, "agreed")
	toMember.ReplyTo, toMember.ReplyToSender = "om_members", linhID
	w.lark.say(toMember)
	w.quiet(0, 0)

	toBot := inGroup("om_2", ownerID, "and the second tile?")
	toBot.ReplyTo, toBot.ReplyToSender = "om_bots", botID
	w.lark.say(toBot)

	chat := w.chatOf(team)
	require.Eventually(t, func() bool { return len(w.texts(chat)) == 1 }, eventual, tick)
	assert.Equal(t, []string{"owner: [Chat messages since your last reply - for context]\n[ou_owner]: agreed\n\n" +
		"[Current message - respond to this]\n[ou_owner]: and the second tile?"}, w.texts(chat),
		"the reply to the bot is answered, the reply to another member is only context")
}

// Scenario (issue #2153): the owner sets a group to answer every message (OpenClaw's /activation always,
// docs/channels/groups.md:671-676): a message without a mention is answered there. Set back to mentions, a message
// without one is kept as context only.
func TestAGroupSetToAlwaysAnswersWithoutAMention(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.lark.groups = []channels.Group{{ChatID: team, Name: "Maps team"}}
	w.setUp(channelstore.ChannelOwner)
	w.waitGroups(t, team+" (Maps team): off")

	_, err := w.svc.SetGroup(t.Context(), main, team, true)
	require.NoError(t, err)

	g, err := w.svc.SetGroupAlways(t.Context(), main, team, true)
	require.NoError(t, err)
	assert.True(t, g.Always)

	w.lark.say(inGroup("om_1", ownerID, "status?"))

	chat := w.chatOf(team)
	require.Eventually(t, func() bool { return len(w.texts(chat)) == 1 }, eventual, tick)
	assert.Equal(t, []string{"owner: [ou_owner]: status?"}, w.texts(chat), "answered without a mention")

	g, err = w.svc.SetGroupAlways(t.Context(), main, team, false)
	require.NoError(t, err)
	assert.False(t, g.Always)

	w.lark.say(inGroup("om_2", ownerID, "and now?"))
	w.quiet(0, 1)
	assert.Len(t, w.texts(chat), 1, "back to mentions, a message without one is not answered")

	w.lark.say(inGroup("om_3", ownerID, "@_user_1 well?", mentionOfBot))
	require.Eventually(t, func() bool { return len(w.texts(chat)) == 2 }, eventual, tick)
	assert.Equal(t, "owner: [Chat messages since your last reply - for context]\n[ou_owner]: and now?\n\n"+
		"[Current message - respond to this]\n[ou_owner]: well?", w.texts(chat)[1])
}
