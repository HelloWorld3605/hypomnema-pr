package agentapi_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/skillpack"
)

func requestArgs(t *testing.T, use string) string {
	t.Helper()

	raw, err := json.Marshal(agenttool.RequestConnectionCall{Use: use, Reason: "to read the team's calendar"})
	require.NoError(t, err)

	return string(raw)
}

// Scenario (issue #471, part D): only a Bot's pi in its Bot's main chat sees request_connection, with exactly the
// Connections it may ask for: on for chats, not the owner's own account, outside its list. Its other chats, a worker
// of a Run from the main chat, the coordinator token and its Routine's script neither see it nor may call it. An ask
// is answered at once as pending, the same request when repeated; what it may not ask for is refused and makes no
// card. Granted, the account is the pi's at its next call and the tool goes, there being nothing left to ask for;
// taken back on the Bot's page, the next call is refused.
func TestOnlyTheMainChatsPiAsksForAConnection(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	_, coordinator, err := w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)

	for _, c := range []orchestration.Connection{
		{Integration: "notion", Label: "work", Secret: "s-work"},
		{Integration: "notion", Label: "team", Secret: "s-team"},
		{Integration: "notion", Label: "off", Secret: "s-off"},
		{Integration: "whatsapp", Label: "me", Secret: "s-me"},
		{Integration: "lark", Label: "me", Secret: "s-lark-me", AppLabel: "app"},
	} {
		_, err := w.svc.SaveServiceConnection(ctx, c, nil)
		require.NoError(t, err)

		if c.Label != "off" {
			_, err = w.svc.SetConnectionChats(ctx, c.Integration, c.Label, true)
			require.NoError(t, err)
		}
	}

	bot, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "hr",
		Connections: orchestration.AllowList{Limited: true, Names: []string{"notion:work"}}})
	require.NoError(t, err)

	main, _, err := w.svc.OpenMainChat(ctx, bot.ID, "", "", orchestration.ChatModel{})
	require.NoError(t, err)

	other, err := w.svc.CreateChatWithID(ctx, "", bot.ID, "another", orchestration.ChatModel{})
	require.NoError(t, err)

	pi, err := w.svc.AddBotToken(ctx, "pi", main.ID, bot.ID)
	require.NoError(t, err)

	elsewhere, err := w.svc.AddBotToken(ctx, "pi", other.ID, bot.ID)
	require.NoError(t, err)

	routine, err := w.svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot: bot.ID, Name: "sync", Kind: routinestore.RoutineScript, Script: "sync.sh", ScriptText: "#!/bin/sh\n",
		EveryMinutes: 60,
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	_, err = w.svc.RunRoutineNow(ctx, routine.ID) // a script's token is its live run's (#1023)
	require.NoError(t, err)
	script, err := w.svc.AddRoutineToken(ctx, "pi", routine.ID)
	require.NoError(t, err)

	worker := w.workerOf("node_a", main.ID)

	tools := w.tools(pi)
	at := slices.IndexFunc(tools, func(t agenttool.BrowserTool) bool { return t.Name == agenttool.ToolRequestConnection })
	require.GreaterOrEqual(t, at, 0, "the main chat's pi sees it")

	var schema struct {
		Properties struct {
			Use struct {
				Enum []string `json:"enum"`
			} `json:"use"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(tools[at].InputSchema, &schema))
	assert.ElementsMatch(t, []string{"notion:team", "whatsapp:me"}, schema.Properties.Use.Enum)
	assert.Contains(t, tools[at].Description, "notion:team")
	assert.Contains(t, tools[at].Description, "whatsapp:me")
	assert.NotContains(t, tools[at].Description, "lark:me", "an app sign-in is never named")

	for name, key := range map[string]string{"another chat": elsewhere, "a worker": worker} {
		assert.NotContains(t, toolNames(w.tools(key)), agenttool.ToolRequestConnection, name)

		status, _, _ := w.use(key, agenttool.ToolRequestConnection, requestArgs(t, "notion:team"))
		assert.Equal(t, http.StatusNotFound, status, name)
	}

	for name, key := range map[string]string{"the coordinator token": coordinator, "a Routine's script": script} {
		status, _, _ := w.use(key, agenttool.ToolRequestConnection, requestArgs(t, "notion:team"))
		assert.Equal(t, http.StatusNotFound, status, name)
	}

	for _, use := range []string{"notion:off", "lark:me", "notion:none"} {
		_, text, isError := w.use(pi, agenttool.ToolRequestConnection, requestArgs(t, use))
		assert.True(t, isError, use)
		assert.Contains(t, text, "none of the accounts", use)
	}

	_, text, isError := w.use(pi, agenttool.ToolRequestConnection, requestArgs(t, "notion:work"))
	assert.False(t, isError, text)
	assert.Contains(t, text, "already", "what it was given needs no card")

	_, text, isError = w.use(pi, agenttool.ToolRequestConnection, requestArgs(t, "notion:team"))
	require.False(t, isError, text)
	assert.True(t, strings.HasPrefix(text, "pending: "), text)
	assert.Contains(t, text, "End your turn")

	_, again, _ := w.use(pi, agenttool.ToolRequestConnection, requestArgs(t, "notion:team"))
	assert.Equal(t, text, again, "the same request")

	pending, err := w.svc.ListConnectionRequests(ctx, orchestration.ConnectionRequestFilter{})
	require.NoError(t, err)
	require.Len(t, pending, 1)

	_, labels := w.get(pi, "notion")
	assert.Equal(t, []string{"work"}, labels)

	_, err = w.svc.DecideConnectionRequest(ctx, pending[0].ID, true)
	require.NoError(t, err)

	_, labels = w.get(pi, "notion")
	assert.ElementsMatch(t, []string{"work", "team"}, labels, "granted at the next call")
	assert.Contains(t, toolNames(w.tools(pi)), agenttool.ToolRequestConnection, "whatsapp:me is still grantable")

	// Granting whatsapp:me leaves nothing left to ask for.
	_, text, isError = w.use(pi, agenttool.ToolRequestConnection, requestArgs(t, "whatsapp:me"))
	require.False(t, isError, text)
	waPending, err := w.svc.ListConnectionRequests(ctx, orchestration.ConnectionRequestFilter{
		State: orchestration.RequestPending,
	})
	require.NoError(t, err)
	require.Len(t, waPending, 1)
	_, err = w.svc.DecideConnectionRequest(ctx, waPending[0].ID, true)
	require.NoError(t, err)
	assert.NotContains(t, toolNames(w.tools(pi)), agenttool.ToolRequestConnection, "nothing left to ask for")

	bot, err = w.svc.GetBot(ctx, bot.ID)
	require.NoError(t, err)

	bot.Connections = orchestration.AllowList{Limited: true, Names: []string{"notion:work"}}
	_, err = w.svc.PutBot(ctx, bot)
	require.NoError(t, err)

	_, labels = w.get(pi, "notion")
	assert.Equal(t, []string{"work"}, labels, "taken back on the Bot's page")

	status, _ := w.token(pi, "team")
	assert.Equal(t, http.StatusForbidden, status)
}

// Scenario (issue #2230): a Bot asks for the owner's personal Telegram account from its main chat. Once the owner
// grants it, the wake-up notice is marked with wake_by = 'owner', so on the wake-up turn pi sees telegram_chats and
// can read Telegram immediately without hitting the off-turn guard.
func TestGrantedTelegramAccountWorksImmediatelyOnWakeUpTurn(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	_, err := w.svc.SaveServiceConnection(ctx, orchestration.Connection{
		Integration: "telegram", Label: "me", Account: "+999 66 1 2345", Secret: "conn-telegram-me",
	}, nil)
	require.NoError(t, err)
	_, err = w.svc.SetConnectionChats(ctx, "telegram", "me", true)
	require.NoError(t, err)

	bot, err := w.svc.PutBot(ctx, orchestration.Bot{
		Name:        "assistant",
		Connections: orchestration.AllowList{Limited: true, Names: []string{"notion:work"}},
	})
	require.NoError(t, err)

	main, _, err := w.svc.OpenMainChat(ctx, bot.ID, "", "", orchestration.ChatModel{})
	require.NoError(t, err)
	_, _, err = w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)
	pi, err := w.svc.AddBotToken(ctx, "pi", main.ID, bot.ID)
	require.NoError(t, err)

	_, err = w.svc.AddChatMessage(ctx, main.ID, orchestration.ChatOwner, "check my Telegram chats")
	require.NoError(t, err)
	givenToPi(ctx, t, w.svc, main.ID)

	assert.NotContains(t, toolNames(w.tools(pi)), agenttool.ToolTelegramChats, "not granted yet")

	_, text, isError := w.use(pi, agenttool.ToolRequestConnection, requestArgs(t, "telegram:me"))
	require.False(t, isError, text)
	assert.True(t, strings.HasPrefix(text, "pending: "), text)

	pending, err := w.svc.ListConnectionRequests(ctx, orchestration.ConnectionRequestFilter{
		State: orchestration.RequestPending,
		Chat:  main.ID,
	})
	require.NoError(t, err)
	require.Len(t, pending, 1)

	decided, err := w.svc.DecideConnectionRequest(ctx, pending[0].ID, true)
	require.NoError(t, err)
	assert.Equal(t, orchestration.RequestGranted, decided.State)

	// Deliver the grant wake-up notice so the chat is now on the wake-up turn.
	givenToPi(ctx, t, w.svc, main.ID)

	assert.Contains(t, toolNames(w.tools(pi)), agenttool.ToolTelegramChats, "granted telegram tools appear")

	_, text, isError = w.use(pi, agenttool.ToolTelegramChats, `{}`)
	require.False(t, isError, text)
	assert.Contains(t, text, "PMO", "telegram_chats runs immediately on the grant wake-up turn")
}

// Scenario: the "Tools" block `hypomnema bots prompt` writes names request_connection for a Bot that has a
// Connection to ask for, as its main chat's tools/list does, and not for a Bot whose list is not limited.
func TestTheGuideNamesRequestConnectionWhenThereIsOneToAskFor(t *testing.T) {
	t.Parallel()

	w, _, _ := gatewayWorld(t, false, map[string]string{})
	ctx := t.Context()

	for _, label := range []string{"work", "team"} {
		_, err := w.svc.SaveServiceConnection(ctx, orchestration.Connection{
			Integration: "notion", Label: label, Secret: "s-" + label,
		}, nil)
		require.NoError(t, err)
		_, err = w.svc.SetConnectionChats(ctx, "notion", label, true)
		require.NoError(t, err)
	}

	limited, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "hr",
		Connections: orchestration.AllowList{Limited: true, Names: []string{"notion:work"}}})
	require.NoError(t, err)

	every, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "every"})
	require.NoError(t, err)

	assert.Contains(t, w.api.BotTools(ctx, limited), agenttool.ToolRequestConnection)
	assert.NotContains(t, w.api.BotTools(ctx, every), agenttool.ToolRequestConnection)
	assert.Contains(t, agenttool.ToolGuide(w.api.BotTools(ctx, limited)), "in your main chat only")
}

func makeTestSkill(t *testing.T, name string) skillpack.Skill {
	t.Helper()

	manifest := "---\nname: " + name + "\ndescription: Test skill " + name + ".\n---\nbody\n"
	archive, err := skillpack.Skill{Files: []skillpack.File{{Path: "SKILL.md", Data: []byte(manifest)}}}.Archive()
	require.NoError(t, err)

	sk, err := skillpack.FromArchive(archive)
	require.NoError(t, err)

	return sk
}

// Scenario (issue #2230): request_skill and request_repo are listed only in a Bot's main chat when grantable targets
// exist; request_repo is never listed or callable for the main Bot.
func TestRequestSkillAndRequestRepoTools(t *testing.T) {
	t.Parallel()

	w, _, _ := gatewayWorld(t, false, map[string]string{})
	ctx := t.Context()

	_, _, err := w.svc.AddSkill(
		ctx, makeTestSkill(t, "sql-audit"), orchestration.SkillSource{Source: orchestration.SkillUpload},
	)
	require.NoError(t, err)
	_, err = w.svc.AddRepo(ctx, "backend", "acme/backend", "main", "", "", "")
	require.NoError(t, err)

	bot, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "coder"})
	require.NoError(t, err)

	main, _, err := w.svc.OpenMainChat(ctx, bot.ID, "", "", orchestration.ChatModel{})
	require.NoError(t, err)
	side, err := w.svc.CreateChatWithID(ctx, "", bot.ID, "side", orchestration.ChatModel{})
	require.NoError(t, err)

	mainBotChat, _, err := w.svc.OpenMainChat(ctx, orchestration.DefaultBotID, "", "", orchestration.ChatModel{})
	require.NoError(t, err)

	_, _, err = w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)
	pi, err := w.svc.AddBotToken(ctx, "pi", main.ID, bot.ID)
	require.NoError(t, err)
	sidePi, err := w.svc.AddBotToken(ctx, "pi", side.ID, bot.ID)
	require.NoError(t, err)
	mainBotPi, err := w.svc.AddBotToken(ctx, "pi", mainBotChat.ID, orchestration.DefaultBotID)
	require.NoError(t, err)

	// Main chat of non-main Bot sees both request_skill and request_repo.
	assert.Contains(t, toolNames(w.tools(pi)), agenttool.ToolRequestSkill)
	assert.Contains(t, toolNames(w.tools(pi)), agenttool.ToolRequestRepo)
	assert.Contains(t, w.api.BotTools(ctx, bot), agenttool.ToolRequestSkill)
	assert.Contains(t, w.api.BotTools(ctx, bot), agenttool.ToolRequestRepo)

	// Side chat sees neither.
	assert.NotContains(t, toolNames(w.tools(sidePi)), agenttool.ToolRequestSkill)
	assert.NotContains(t, toolNames(w.tools(sidePi)), agenttool.ToolRequestRepo)

	// Main Bot sees request_skill, never request_repo.
	assert.Contains(t, toolNames(w.tools(mainBotPi)), agenttool.ToolRequestSkill)
	assert.NotContains(t, toolNames(w.tools(mainBotPi)), agenttool.ToolRequestRepo)
	mainBot, err := w.svc.GetBot(ctx, orchestration.DefaultBotID)
	require.NoError(t, err)
	assert.NotContains(t, w.api.BotTools(ctx, mainBot), agenttool.ToolRequestRepo)

	status, _, _ := w.use(mainBotPi, agenttool.ToolRequestRepo, `{"repo":"backend","reason":"need it"}`)
	assert.Equal(t, http.StatusNotFound, status, "main bot cannot call request_repo")

	// Calling request_skill and request_repo from main chat creates pending requests.
	_, text, isError := w.use(pi, agenttool.ToolRequestSkill, `{"skill":"sql-audit","reason":"audit queries"}`)
	require.False(t, isError, text)
	assert.Contains(t, text, "pending:")
	assert.Contains(t, text, "request_skill")

	_, text, isError = w.use(pi, agenttool.ToolRequestRepo, `{"repo":"backend","reason":"fix api"}`)
	require.False(t, isError, text)
	assert.Contains(t, text, "pending:")
	assert.Contains(t, text, "request_repo")

	// Grant both and confirm tools disappear once nothing grantable remains.
	pending, err := w.svc.ListConnectionRequests(ctx, orchestration.ConnectionRequestFilter{
		State: orchestration.RequestPending,
	})
	require.NoError(t, err)
	require.Len(t, pending, 2)
	for _, r := range pending {
		_, err = w.svc.DecideConnectionRequest(ctx, r.ID, true)
		require.NoError(t, err)
	}

	assert.NotContains(t, toolNames(w.tools(pi)), agenttool.ToolRequestSkill)
	assert.NotContains(t, toolNames(w.tools(pi)), agenttool.ToolRequestRepo)
}
