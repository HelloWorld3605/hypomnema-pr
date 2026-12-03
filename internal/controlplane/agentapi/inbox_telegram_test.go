package agentapi_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Scenario: issue #1410. The secretary's reading run adds an item from a chat of the owner's Telegram, as from his
// WhatsApp: the source names its chat and the account it read it with, and the message is a telegram_message. One
// without its account, with another service's message, or of a Telegram account it was not given is refused. The run
// has no telegram_send, and nothing is sent or asked.
func TestAReadingRunAddsAnItemFromTelegramButCannotSend(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	for _, label := range []string{"me", "work"} {
		_, err := w.svc.SaveServiceConnection(ctx, orchestration.Connection{
			Integration: "telegram", Label: label, Secret: "conn-telegram-" + label,
		}, nil)
		require.NoError(t, err)
		_, err = w.svc.SetConnectionChats(ctx, "telegram", label, true)
		require.NoError(t, err)
	}

	bot, err := w.svc.PutBot(ctx, orchestration.Bot{
		Name: "thu-ky", Connections: orchestration.AllowList{Limited: true, Names: []string{"telegram:me"}},
	})
	require.NoError(t, err)

	_, _, err = w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)

	routine, err := w.svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot: bot.ID, Name: "triage", Kind: routinestore.RoutinePrompt, Prompt: "Read new messages.",
		EveryMinutes: 60, Access: routinestore.AccessRead,
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	run, err := w.svc.RunRoutineNow(ctx, routine.ID)
	require.NoError(t, err)

	pi, err := w.svc.AddBotToken(ctx, "pi", run.Run.ChatID, bot.ID)
	require.NoError(t, err)

	listed := toolNames(w.tools(pi))
	assert.Contains(t, listed, agenttool.ToolTelegramMessages)
	assert.NotContains(t, listed, agenttool.ToolTelegramSend)

	_, text, failed := w.use(pi, agenttool.ToolTelegramSend, `{"chat":"user:5550001","text":"Here it is"}`)
	assert.True(t, failed)
	assert.Contains(t, text, agenttool.ReadRunRefusal)
	assert.Empty(t, w.whatsapp.sent, "nothing is sent as the owner")
	assert.Empty(t, w.judge.asked, "nor asked to be sent")

	item := w.inbox(pi, agenttool.ToolInboxAdd, map[string]any{
		"title":  "Send Mira the venue list",
		"source": map[string]any{"kind": inboxstore.FromTelegram, "chat": "user:5550001", "account": "me"},
		"quote":  "Can you send me the venue list?", "why_open": inboxstore.AskedDirectly, "state": inboxstore.Open,
		"message": map[string]any{"kind": inboxstore.LinkTelegramMessage, "ref": "42"},
	})
	assert.Equal(t, inboxstore.Open, item.State)
	assert.Equal(t, inboxstore.FromTelegram, item.Source.Kind)
	assert.Equal(t, "user:5550001", item.Source.ID)
	assert.Equal(t, "me", item.Source.Account)

	for name, args := range map[string]string{
		"without its account": `{"title":"x","source":{"kind":"telegram","chat":"user:5550001"},` +
			`"message":{"kind":"telegram_message","ref":"42"}}`,
		"with a whatsapp message": `{"title":"x","source":{"kind":"telegram","chat":"user:5550001","account":"me"},` +
			`"message":{"kind":"whatsapp_message","ref":"42"}}`,
		"of an account it was not given": `{"title":"x","source":{"kind":"telegram","chat":"user:5550001",` +
			`"account":"work"},"message":{"kind":"telegram_message","ref":"42"}}`,
	} {
		_, text, failed := w.use(pi, agenttool.ToolInboxAdd, args)
		assert.True(t, failed, "%s: %s", name, text)
	}
}

// Scenario: issue #1410, with #1206. A Bot doing an item sends for it in the owner's Telegram, naming the item, as in
// his WhatsApp: the send's Approval carries the item's attempt, and the message sent is recorded on the item, the
// evidence that closes it as the Bot's work.
func TestATelegramSendForAnItemIsRecordedOnIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	_, err := w.svc.SaveServiceConnection(ctx, orchestration.Connection{
		Integration: "telegram", Label: "me", Secret: "conn-telegram-me",
	}, nil)
	require.NoError(t, err)
	_, err = w.svc.SetConnectionChats(ctx, "telegram", "me", true)
	require.NoError(t, err)

	bot, err := w.svc.PutBot(ctx, orchestration.Bot{
		Name: "assistant", Connections: orchestration.AllowList{Limited: true, Names: []string{"telegram:me"}},
	})
	require.NoError(t, err)

	pi, chat := w.inboxPi(bot)
	_, err = w.svc.AddChatMessage(ctx, chat, orchestration.ChatOwner, "tell the events group the list is ready")
	require.NoError(t, err)
	givenToPi(t.Context(), t, w.svc, chat)

	send := toolNamed(t, w.tools(pi), agenttool.ToolTelegramSend)
	assert.Contains(t, string(send.InputSchema), `"todo"`, "telegram_send names the item it is sent for")

	td, err := w.svc.Inbox().Create(ctx, inboxstore.Actor{Kind: inboxstore.Owner}, inboxstore.NewTodo{
		Title: "Tell the events group", State: inboxstore.Open, Source: inboxstore.Source{Kind: inboxstore.ByHand},
		Assignee: inboxstore.Assignee{Kind: inboxstore.ABot, Name: bot.ID},
	})
	require.NoError(t, err)

	started := w.inbox(pi, agenttool.ToolInboxStart, map[string]any{"id": td.ID})
	doing, err := w.svc.Inbox().Get(ctx, started.ID)
	require.NoError(t, err)
	require.NotNil(t, doing.Work)

	w.judge.approved = true
	_, text, failed := w.use(pi, agenttool.ToolTelegramSend,
		`{"chat":"channel:7770001","text":"The venue list is ready","todo":"`+td.ID+`"}`)
	require.False(t, failed, text)
	require.Len(t, w.judge.asked, 1)
	assert.Equal(t, doing.Work.Attempt, w.judge.asked[0].AttemptID)
	assert.Contains(t, text, "recorded on item "+td.ID+" as telegram_message")

	done := w.inbox(pi, agenttool.ToolInboxDone, map[string]any{
		"id": td.ID, "evidence": []map[string]string{{"kind": "telegram_message", "ref": "sent-1", "account": "me",
			"chat": "channel:7770001"}},
	})
	assert.Equal(t, inboxstore.Done, done.State)
}

// toolNamed is the tool of that name among those listed.
func toolNamed(t *testing.T, tools []agenttool.BrowserTool, name string) agenttool.BrowserTool {
	t.Helper()

	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}

	require.Failf(t, "no such tool", "%s is not listed", name)

	return agenttool.BrowserTool{}
}
