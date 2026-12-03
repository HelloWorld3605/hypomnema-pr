package agentapi_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// inboxChatsAnswer is what inbox_chats answers.
type inboxChatsAnswer struct {
	Defaults struct {
		Direct, Group, Bot bool
		BotPatterns        []string `json:"bot_patterns"`
		Sources            map[string]struct {
			Direct, Group, Bot bool
		} `json:"sources"`
	} `json:"defaults"`
	Chats []struct {
		Account, Chat string
		Reads         bool
	} `json:"chats"`
}

// Scenario: issue #1270. The owner switched a Zalo chat off for the secretary and a bot's chat on. The check of the
// Thư ký Bot's read Routine reads his choices with its own token (inbox_chats), of the accounts the Bot may read
// only, with the default of every other chat; the chat switched off is still read when he asks his Bot in a chat:
// nothing walls it off. A worker has no inbox_chats.
func TestTheCheckReadsWhichChatsTheOwnerSwitchedOffAndABotStillReadsThem(t *testing.T) {
	t.Parallel()

	sw := newSecretaryWorld(t)
	ctx := t.Context()

	_, err := sw.svc.Inbox().SetChatRead(ctx, "zalo", "me", "g_pmo", false)
	require.NoError(t, err)
	_, err = sw.svc.Inbox().SetChatRead(ctx, "lark", "me", "oc_bot", true)
	require.NoError(t, err)
	_, err = sw.svc.Inbox().SetChatRead(ctx, "whatsapp", "other", "8490000002@s.whatsapp.net", false)
	require.NoError(t, err)

	script, _ := sw.check()
	assert.Contains(t, toolNames(sw.tools(script)), agenttool.ToolInboxChats)

	_, text, failed := sw.use(script, agenttool.ToolInboxChats, `{}`)
	require.False(t, failed, text)

	var got inboxChatsAnswer
	require.NoError(t, json.Unmarshal([]byte(text), &got), text)
	assert.True(t, got.Defaults.Direct)
	assert.True(t, got.Defaults.Group)
	assert.False(t, got.Defaults.Bot)
	assert.Contains(t, got.Defaults.BotPatterns, `\bOA\b`)
	assert.Equal(t, map[string]struct{ Direct, Group, Bot bool }{
		"zalo":     {Direct: true, Group: true},
		"whatsapp": {Direct: true, Group: true},
		"lark":     {Direct: true, Group: true},
		"telegram": {},
	}, got.Defaults.Sources,
		"issue #1532: a Telegram chat he never set is skipped, whatever its kind")
	assert.ElementsMatch(t, []struct {
		Account, Chat string
		Reads         bool
	}{
		{Account: "zalo:me", Chat: "g_pmo", Reads: false},
		{Account: "lark:me", Chat: "oc_bot", Reads: true},
	}, got.Chats, "not whatsapp:other, which the Bot may not read")

	// The owner asks his Bot in a chat: the chat switched off is read as any other.
	chat, err := sw.svc.CreateChat(ctx, sw.bot.ID, "")
	require.NoError(t, err)
	pi, err := sw.svc.AddBotToken(ctx, "pi", chat.ID, sw.bot.ID)
	require.NoError(t, err)
	_, err = sw.svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "what did the PMO group say?")
	require.NoError(t, err)
	givenToPi(t.Context(), t, sw.svc, chat.ID)

	_, text, failed = sw.use(pi, agenttool.ToolZaloMessages, `{"chat":"g_pmo"}`)
	require.False(t, failed, text)
	assert.Contains(t, sw.whatsapp.asked, "zalo:me:g_pmo")

	worker, err := sw.svc.AddAgentSession(ctx, "dsp_1", []string{"zalo:me"})
	require.NoError(t, err)
	assert.NotContains(t, toolNames(sw.tools(worker)), agenttool.ToolInboxChats)
}

// Issue #1532: the check installed before it (deploy/thu-ky/new-messages.mjs of an older release) keeps running until
// setup.sh is run again, and reads inbox_chats' answer as defaults.bot_patterns ?? defaults.dropChats, defaults.bot
// === true, and each chat's account, chat and reads. Those fields stay, with what they said before.
func TestTheInstalledCheckStillReadsTheChoicesAnswer(t *testing.T) {
	t.Parallel()

	sw := newSecretaryWorldOf(t, "zalo:me", "telegram:main")
	_, err := sw.svc.Inbox().SetChatRead(t.Context(), "telegram", "main", "user:5001", true)
	require.NoError(t, err)

	script, _ := sw.check()
	_, text, failed := sw.use(script, agenttool.ToolInboxChats, `{}`)
	require.False(t, failed, text)

	var raw struct {
		Defaults map[string]json.RawMessage   `json:"defaults"`
		Chats    []map[string]json.RawMessage `json:"chats"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &raw), text)
	assert.JSONEq(t, `true`, string(raw.Defaults["direct"]))
	assert.JSONEq(t, `true`, string(raw.Defaults["group"]))
	assert.JSONEq(t, `false`, string(raw.Defaults["bot"]), "the old check reads no bot by default")
	assert.JSONEq(t, `["^Zalo ","\\bOA\\b","official account","quảng cáo","newsletter","@broadcast$"]`,
		string(raw.Defaults["bot_patterns"]))
	require.Len(t, raw.Chats, 1)
	assert.JSONEq(t, `"telegram:main"`, string(raw.Chats[0]["account"]))
	assert.JSONEq(t, `"user:5001"`, string(raw.Chats[0]["chat"]))
	assert.JSONEq(t, `true`, string(raw.Chats[0]["reads"]))
}
