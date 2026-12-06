package orchestration

import (
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requestWorld is a Bot whose Connections list is limited to google:work, in its main chat, beside the Connections
// it may and may not ask for (issue #471, part D).
type requestWorld struct {
	*world
	bot  Bot
	main Chat
}

func newRequestWorld(t *testing.T) requestWorld {
	t.Helper()

	w := newWorld(t)
	ctx := t.Context()

	for _, c := range []Connection{
		{Integration: "google", Label: "work", Secret: "s-work"},
		{Integration: "google", Label: "team", Secret: "s-team"},
		{Integration: "google", Label: "off", Secret: "s-off"},
		{Integration: "whatsapp", Label: "me", Secret: "s-me"},
		{Integration: "telegram", Label: "me", Secret: "s-tg"},
		{Integration: "zalo", Label: "me", Secret: "s-zl"},
		{Integration: "lark", Label: "me", Secret: "s-lark-me", AppLabel: "app"},
	} {
		_, err := w.s.SaveServiceConnection(ctx, c, nil)
		require.NoError(t, err)

		if c.Label != "off" {
			_, err = w.s.SetConnectionChats(ctx, c.Integration, c.Label, true)
			require.NoError(t, err)
		}
	}

	bot, err := w.s.PutBot(ctx, Bot{
		Name:        "hr",
		Connections: AllowList{Limited: true, Names: []string{"google:work"}},
		AgentSpec:   AgentSpec{Instructions: "people"},
	})
	require.NoError(t, err)

	main, _, err := w.s.OpenMainChat(ctx, bot.ID, "", "", ChatModel{})
	require.NoError(t, err)

	return requestWorld{world: w, bot: bot, main: main}
}

func (w requestWorld) request(t *testing.T, use string) ConnectionRequest {
	t.Helper()

	r, err := w.s.RequestConnection(t.Context(), w.bot.ID, w.main.ID, use, "to read the team's calendar")
	require.NoError(t, err)

	return r
}

func (w requestWorld) requests(t *testing.T) []ConnectionRequest {
	t.Helper()

	all, err := w.s.ListConnectionRequests(t.Context(), ConnectionRequestFilter{})
	require.NoError(t, err)

	return all
}

// wakes are the lines pi is given that it has not had yet, which marks them given.
func (w requestWorld) wakes(t *testing.T) []string {
	t.Helper()

	got, err := w.s.Undelivered(t.Context(), w.main.ID)
	require.NoError(t, err)

	var out []string

	for _, m := range got {
		out = append(out, m.Text)
		require.NoError(t, w.s.MarkDelivered(t.Context(), w.main.ID, m.Seq))
	}

	return out
}

// Scenario: what a Bot may ask for is each Connection that exists, is on for chats, is not an app sign-in
// (issue #2230 unlocks personal messaging accounts telegram, whatsapp, zalo) and is outside its limited list;
// a Bot whose list is not limited asks for none.
func TestABotMayAskOnlyForGrantableConnections(t *testing.T) {
	t.Parallel()

	w := newRequestWorld(t)
	ctx := t.Context()

	got, err := w.s.GrantableConnections(ctx, w.bot)
	require.NoError(t, err)

	uses := make([]string, 0, len(got))
	for _, c := range got {
		uses = append(uses, Use(c.Integration, c.Label))
	}

	assert.ElementsMatch(t, []string{"google:team", "whatsapp:me", "telegram:me", "zalo:me"}, uses)

	for _, use := range []string{"google:work", "google:off", "lark:me", "google:none"} {
		_, err := w.s.RequestConnection(ctx, w.bot.ID, w.main.ID, use, "")
		require.Error(t, err, use)
	}

	assert.Empty(t, w.requests(t), "a Connection that cannot be granted makes no card")

	every, err := w.s.PutBot(ctx, Bot{Name: "every", AgentSpec: AgentSpec{Instructions: "p"}})
	require.NoError(t, err)

	got, err = w.s.GrantableConnections(ctx, every)
	require.NoError(t, err)
	assert.Empty(t, got)
}

// Scenario (issue #2230): granting a personal messaging account wakes pi on the owner's turn (wake_by = 'owner')
// so own-account messaging tools work immediately, while declining keeps wake_by NULL so declined turns cannot
// re-ask or pass OwnerTurn.
func TestPersonalAccountGrantWakesOnOwnersTurnAndDeclineDoesNot(t *testing.T) {
	t.Parallel()

	w := newRequestWorld(t)
	ctx := t.Context()

	asked := w.request(t, "telegram:me")
	decided, err := w.s.DecideConnectionRequest(ctx, asked.ID, true)
	require.NoError(t, err)
	assert.Equal(t, RequestGranted, decided.State)

	wakes := w.wakes(t)
	require.Len(t, wakes, 1)
	assert.Contains(t, wakes[0], "telegram:me")

	own, err := w.s.OwnerTurn(ctx, w.main.ID)
	require.NoError(t, err)
	assert.True(t, own, "a granted Connection wakes pi on the owner's turn")

	// Declining leaves wake_by NULL so OwnerTurn is false on the wake-up turn.
	declinedReq := w.request(t, "whatsapp:me")
	declined, err := w.s.DecideConnectionRequest(ctx, declinedReq.ID, false)
	require.NoError(t, err)
	assert.Equal(t, RequestDeclined, declined.State)

	wakes = w.wakes(t)
	require.Len(t, wakes, 1)
	assert.Contains(t, wakes[0], "Connection declined:")

	own, err = w.s.OwnerTurn(ctx, w.main.ID)
	require.NoError(t, err)
	assert.False(t, own, "a declined Connection does not wake pi on the owner's turn")
}

// Scenario: a Connection is asked for only from the Bot's main chat: another chat of the Bot, a Routine's chat, a
// Lark chat, another Bot's main chat and a Bot that is not there are refused, and make no card.
func TestAConnectionIsAskedForOnlyFromTheBotsMainChat(t *testing.T) {
	t.Parallel()

	w := newRequestWorld(t)
	ctx := t.Context()

	other, err := w.s.CreateChatWithID(ctx, "", w.bot.ID, "another chat", ChatModel{})
	require.NoError(t, err)

	mainBot, _, err := w.s.OpenMainChat(ctx, "", "", "", ChatModel{})
	require.NoError(t, err)

	for _, c := range []struct{ name, bot, chat string }{
		{"another chat", w.bot.ID, other.ID},
		{"another Bot's main chat", w.bot.ID, mainBot.ID},
		{"a Bot that is not there", "bot_none", w.main.ID},
		{"no chat", w.bot.ID, ""},
	} {
		_, err := w.s.RequestConnection(ctx, c.bot, c.chat, "google:team", "")
		require.ErrorIs(t, err, ErrForbidden, c.name)
	}

	// The main chat marked as a Lark group's after it was made main is refused as well.
	_, err = w.db.ExecContext(ctx, `UPDATE chats SET channel_group = 1 WHERE id = ?`, w.main.ID)
	require.NoError(t, err)

	_, err = w.s.RequestConnection(ctx, w.bot.ID, w.main.ID, "google:team", "")
	require.ErrorIs(t, err, ErrForbidden, "a Lark chat")

	main, err := w.s.IsMainChat(ctx, w.bot.ID, w.main.ID)
	require.NoError(t, err)
	assert.False(t, main)

	assert.Empty(t, w.requests(t))
}

// Scenario: two concurrent asks and a repeated one for the same Connection make one pending request, and each is
// answered with it.
func TestRepeatedAndConcurrentAsksMakeOneCard(t *testing.T) {
	t.Parallel()

	w := newRequestWorld(t)

	const asks = 8

	got := make([]ConnectionRequest, asks)

	var wg sync.WaitGroup

	for i := range asks {
		wg.Go(func() { got[i] = w.request(t, "google:team") })
	}

	wg.Wait()

	for _, r := range got {
		assert.Equal(t, got[0].ID, r.ID)
		assert.Equal(t, RequestPending, r.State)
	}

	again := w.request(t, "google:team")
	assert.Equal(t, got[0].ID, again.ID)

	all := w.requests(t)
	require.Len(t, all, 1)
	assert.Equal(t, "to read the team's calendar", all[0].Reason)
	assert.Equal(t, w.bot.ID, all[0].Bot)
	assert.Equal(t, w.main.ID, all[0].Chat)
}

// Scenario: the owner declines. The Bot's settings stay as they were; the chat has a line, which pi is given once;
// the same answer again is the same request and Always after it a conflict. Woken by that line, pi asking again gets
// "declined" and makes no card (coordinator, 2026-11-21); after the owner writes again, a new turn asks with a new
// card.
func TestADeclinedRequestLeavesTheBotAsItWasAndWakesPiOnce(t *testing.T) {
	t.Parallel()

	w := newRequestWorld(t)
	ctx := t.Context()

	_, err := w.s.AddChatMessage(ctx, w.main.ID, ChatOwner, "check the team's calendar")
	require.NoError(t, err)
	require.NoError(t, w.s.MarkChatTurn(ctx, w.main.ID, "pi-1"))
	w.wakes(t)

	asked := w.request(t, "google:team")

	decided, err := w.s.DecideConnectionRequest(ctx, asked.ID, false)
	require.NoError(t, err)
	assert.Equal(t, RequestDeclined, decided.State)
	assert.False(t, decided.DecidedAt.IsZero())

	bot, err := w.s.GetBot(ctx, w.bot.ID)
	require.NoError(t, err)
	assert.Equal(t, w.bot.Connections, bot.Connections)

	wakes := w.wakes(t)
	require.Len(t, wakes, 1)
	assert.True(t, strings.HasPrefix(wakes[0], "Connection declined: "), wakes[0])
	assert.Contains(t, wakes[0], "google:team")
	assert.Empty(t, w.wakes(t), "given once")

	same, err := w.s.DecideConnectionRequest(ctx, asked.ID, false)
	require.NoError(t, err)
	assert.Equal(t, decided, same)

	_, err = w.s.DecideConnectionRequest(ctx, asked.ID, true)
	require.ErrorIs(t, err, ErrConflict)

	// The line wakes pi: a turn the owner did not start.
	require.NoError(t, w.s.SettleChatTurn(ctx, w.main.ID, "pi-1"))
	require.NoError(t, w.s.MarkChatTurn(ctx, w.main.ID, "pi-2"))

	woken := w.request(t, "google:team")
	assert.Equal(t, asked.ID, woken.ID)
	assert.Equal(t, RequestDeclined, woken.State)
	assert.Len(t, w.requests(t), 1, "the turn the answer wakes makes no second card")

	// The owner writes again: his turn asks anew.
	require.NoError(t, w.s.SettleChatTurn(ctx, w.main.ID, "pi-2"))
	_, err = w.s.AddChatMessage(ctx, w.main.ID, ChatOwner, "try again, I'll allow it")
	require.NoError(t, err)
	givenToPi(t.Context(), t, w.s, w.main.ID)
	require.NoError(t, w.s.MarkChatTurn(ctx, w.main.ID, "pi-3"))

	fresh := w.request(t, "google:team")
	assert.NotEqual(t, asked.ID, fresh.ID)
	assert.Equal(t, RequestPending, fresh.State)
}

// Scenario: the owner answers Always. Exactly that use is appended to the Bot's list, once, and no other setting
// changes; the chat has a line pi is given once; the Bot may use the Connection, and its ask now is answered
// granted. Taken back on the Bot's page, the next use is refused.
func TestAlwaysAppendsExactlyThatUseAndARevokeTakesItBack(t *testing.T) {
	t.Parallel()

	w := newRequestWorld(t)
	ctx := t.Context()

	asked := w.request(t, "google:team")

	decided, err := w.s.DecideConnectionRequest(ctx, asked.ID, true)
	require.NoError(t, err)
	assert.Equal(t, RequestGranted, decided.State)

	bot, err := w.s.GetBot(ctx, w.bot.ID)
	require.NoError(t, err)
	assert.Equal(t, AllowList{Limited: true, Names: []string{"google:work", "google:team"}}, bot.Connections)

	before, after := w.bot, bot
	before.Connections, after.Connections = AllowList{}, AllowList{}
	before.UpdatedAt, after.UpdatedAt = after.UpdatedAt, before.UpdatedAt
	before.MainChat = w.main.ID
	assert.Equal(t, before, after, "no other setting changes")

	team, err := w.s.ConnectionOf(ctx, "google", "team")
	require.NoError(t, err)
	assert.True(t, bot.MayUse(team))

	wakes := w.wakes(t)
	require.Len(t, wakes, 1)
	assert.True(t, strings.HasPrefix(wakes[0], "Connection granted: "), wakes[0])

	same, err := w.s.DecideConnectionRequest(ctx, asked.ID, true)
	require.NoError(t, err)
	assert.Equal(t, decided, same)

	_, err = w.s.DecideConnectionRequest(ctx, asked.ID, false)
	require.ErrorIs(t, err, ErrConflict)

	again := w.request(t, "google:team")
	assert.Equal(t, asked.ID, again.ID)
	assert.Equal(t, RequestGranted, again.State)

	bot, err = w.s.GetBot(ctx, w.bot.ID)
	require.NoError(t, err)
	assert.Len(t, bot.Connections.Names, 2, "asked and answered again, the use is there once")

	bot.Connections = AllowList{Limited: true, Names: []string{"google:work"}}
	bot, err = w.s.PutBot(ctx, bot)
	require.NoError(t, err)
	assert.False(t, bot.MayUse(team), "the Bot's page takes it back")
}

// Scenario: what changed between the ask and Always makes the request stale and grants nothing: the Connection
// switched off for chats or removed, the Bot's list made unlimited, the main chat moved. The chat is told; Decline
// on a stale request returns it as it is.
func TestAlwaysGrantsNothingWhenTheAskNoLongerHolds(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name   string
		change func(t *testing.T, w requestWorld)
		why    string
	}{
		{"chats switched off", func(t *testing.T, w requestWorld) {
			_, err := w.s.SetConnectionChats(t.Context(), "google", "team", false)
			require.NoError(t, err)
		}, "switched off for chats"},
		{"connection removed", func(t *testing.T, w requestWorld) {
			_, err := w.s.RemoveConnection(t.Context(), "google", "team")
			require.NoError(t, err)
		}, "was removed"},
		{"list made unlimited", func(t *testing.T, w requestWorld) {
			b := w.bot
			b.Connections = AllowList{}
			_, err := w.s.PutBot(t.Context(), b)
			require.NoError(t, err)
		}, "every connection already"},
		{"main chat moved", func(t *testing.T, w requestWorld) {
			next, err := w.s.CreateChatWithID(t.Context(), "", w.bot.ID, "", ChatModel{})
			require.NoError(t, err)
			_, err = w.s.SetMainChat(t.Context(), w.bot.ID, next.ID)
			require.NoError(t, err)
		}, "no longer the bot's main chat"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			w := newRequestWorld(t)
			ctx := t.Context()

			asked := w.request(t, "google:team")
			c.change(t, w)

			before, err := w.s.GetBot(ctx, w.bot.ID)
			require.NoError(t, err)

			decided, err := w.s.DecideConnectionRequest(ctx, asked.ID, true)
			require.NoError(t, err)
			assert.Equal(t, RequestStale, decided.State)
			assert.Contains(t, decided.Why, c.why)

			after, err := w.s.GetBot(ctx, w.bot.ID)
			require.NoError(t, err)
			assert.Equal(t, before.Connections, after.Connections, "nothing granted")

			wakes := w.wakes(t)
			require.Len(t, wakes, 1)
			assert.True(t, strings.HasPrefix(wakes[0], "Connection not granted: "), wakes[0])

			declined, err := w.s.DecideConnectionRequest(ctx, asked.ID, false)
			require.NoError(t, err)
			assert.Equal(t, RequestStale, declined.State)

			pending, err := w.s.ListConnectionRequests(ctx, ConnectionRequestFilter{State: RequestPending})
			require.NoError(t, err)
			assert.Empty(t, pending)
		})
	}
}

// Scenario: Decline needs no check: a request whose Connection went is still cleared.
func TestDeclineClearsARequestThatNoLongerHolds(t *testing.T) {
	t.Parallel()

	w := newRequestWorld(t)
	ctx := t.Context()

	asked := w.request(t, "google:team")
	_, err := w.s.RemoveConnection(ctx, "google", "team")
	require.NoError(t, err)

	decided, err := w.s.DecideConnectionRequest(ctx, asked.ID, false)
	require.NoError(t, err)
	assert.Equal(t, RequestDeclined, decided.State)
}

// Scenario: a request goes with its chat, and so with a Bot removed with its chats: nothing is left to grant.
func TestARequestGoesWithItsChatAndItsBot(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	w := newRequestWorld(t)
	asked := w.request(t, "google:team")

	_, err := w.s.DeleteChat(ctx, w.main.ID)
	require.NoError(t, err)

	_, err = w.s.DecideConnectionRequest(ctx, asked.ID, true)
	require.ErrorIs(t, err, ErrNotFound)

	w = newRequestWorld(t)
	asked = w.request(t, "google:team")

	_, err = w.s.ForceDeleteBot(ctx, w.bot.ID)
	require.NoError(t, err)

	_, err = w.s.GetConnectionRequest(ctx, asked.ID)
	require.ErrorIs(t, err, ErrNotFound)
}

// Scenario: a pending request's chat is on the first page of chats, so the sidebar's row of its Bot says Needs you,
// whatever the chat's age.
func TestAChatARequestWaitsInIsListed(t *testing.T) {
	t.Parallel()

	w := newRequestWorld(t)
	ctx := t.Context()

	asked := w.request(t, "google:team")

	// The main chat moves: the request's chat is an older one now.
	next, err := w.s.CreateChatWithID(ctx, "", w.bot.ID, "", ChatModel{})
	require.NoError(t, err)
	_, err = w.s.SetMainChat(ctx, w.bot.ID, next.ID)
	require.NoError(t, err)

	for range 3 {
		_, err := w.s.CreateChatWithID(ctx, "", "", "newer", ChatModel{})
		require.NoError(t, err)
	}

	chats, err := w.s.ListChats(ctx, "", 1, 0)
	require.NoError(t, err)

	ids := make([]string, 0, len(chats))
	for _, c := range chats {
		ids = append(ids, c.ID)
	}

	assert.Contains(t, ids, asked.Chat)
}

// Scenario (issue #2230): a Bot asks for a library skill not yet enabled on it. Granting enables the skill, records a
// BotVersionSave audit, marks the wake-up notice with wake_by = 'owner', and emits a Web Push notice. Declining keeps
// wake_by = NULL so the Bot cannot re-ask in the same or non-owner turn. Deleting or enabling the skill before Decide
// fails closed to stale.
func TestSkillGrantDeclineAndStaleFlows(t *testing.T) {
	t.Parallel()

	w := newRequestWorld(t)
	ctx := t.Context()

	for _, name := range []string{"sql-audit", "global-on", "global-off", "already-on"} {
		_, _, err := w.s.AddSkill(ctx, namedSkill(t, name, "body"), SkillSource{Source: SkillUpload})
		require.NoError(t, err)
	}
	_, err := w.s.SetSkillEveryone(ctx, "global-on", true)
	require.NoError(t, err)
	_, err = w.s.SetSkillEveryone(ctx, "global-off", true)
	require.NoError(t, err)

	bot, err := w.s.PutBot(ctx, Bot{
		ID: w.bot.ID, Name: w.bot.Name, Connections: w.bot.Connections,
		AgentSpec: AgentSpec{
			Instructions: "people",
			Skills:       []string{"already-on"},
			SkillsOff:    []string{"global-off"},
		},
	})
	require.NoError(t, err)

	grantable, err := w.s.GrantableSkills(ctx, bot)
	require.NoError(t, err)
	var names []string
	for _, sk := range grantable {
		names = append(names, sk.Name)
	}
	assert.ElementsMatch(t, []string{"sql-audit", "global-off"}, names)

	// Non-main chat is refused.
	other, err := w.s.CreateChatWithID(ctx, "", bot.ID, "side", ChatModel{})
	require.NoError(t, err)
	_, err = w.s.RequestSkill(ctx, bot.ID, other.ID, "sql-audit", "need it")
	require.ErrorIs(t, err, ErrForbidden)

	// Already enabled or unknown skill is rejected.
	_, err = w.s.RequestSkill(ctx, bot.ID, w.main.ID, "already-on", "need it")
	require.ErrorIs(t, err, ErrConflict)
	_, err = w.s.RequestSkill(ctx, bot.ID, w.main.ID, "global-on", "need it")
	require.ErrorIs(t, err, ErrConflict)
	_, err = w.s.RequestSkill(ctx, bot.ID, w.main.ID, "no-such-skill", "need it")
	require.ErrorIs(t, err, ErrNotFound)

	// Owner starts a turn and Bot asks for sql-audit.
	_, err = w.s.AddChatMessage(ctx, w.main.ID, ChatOwner, "audit this query")
	require.NoError(t, err)
	w.wakes(t)

	asked, err := w.s.RequestSkill(ctx, bot.ID, w.main.ID, "sql-audit", "audit SQL")
	require.NoError(t, err)
	assert.Equal(t, GrantSkill, asked.Kind)
	assert.Equal(t, "sql-audit", asked.Target)
	assert.Equal(t, RequestPending, asked.State)

	// Idempotent repeat returns the same pending request.
	again, err := w.s.RequestSkill(ctx, bot.ID, w.main.ID, "sql-audit", "audit SQL again")
	require.NoError(t, err)
	assert.Equal(t, asked.ID, again.ID)

	// Web Push notice is queued with skill title.
	pushes := queuedPushes(t, w.s)
	require.NotEmpty(t, pushes)
	assert.Equal(t, "hr asks for a skill", pushes[len(pushes)-1].Title)
	assert.Contains(t, pushes[len(pushes)-1].Body, "sql-audit: audit SQL")

	versionsBefore, err := w.s.ListBotVersions(ctx, bot.ID)
	require.NoError(t, err)

	// Grant enables sql-audit, creates BotVersionSave, and wakes with wake_by = 'owner'.
	decided, err := w.s.DecideConnectionRequest(ctx, asked.ID, true)
	require.NoError(t, err)
	assert.Equal(t, RequestGranted, decided.State)

	updated, err := w.s.GetBot(ctx, bot.ID)
	require.NoError(t, err)
	assert.Contains(t, updated.Skills, "sql-audit")

	versionsAfter, err := w.s.ListBotVersions(ctx, bot.ID)
	require.NoError(t, err)
	assert.Greater(t, len(versionsAfter), len(versionsBefore), "skill grant records BotVersionSave")

	w.wakes(t)
	turn, err := w.s.OwnerTurn(ctx, w.main.ID)
	require.NoError(t, err)
	assert.True(t, turn, "skill grant wake-up has wake_by = 'owner'")

	// Granting an everyone-skill that was turned off removes it from SkillsOff.
	askedGlobal, err := w.s.RequestSkill(ctx, bot.ID, w.main.ID, "global-off", "need global")
	require.NoError(t, err)
	decidedGlobal, err := w.s.DecideConnectionRequest(ctx, askedGlobal.ID, true)
	require.NoError(t, err)
	assert.Equal(t, RequestGranted, decidedGlobal.State)

	updated, err = w.s.GetBot(ctx, bot.ID)
	require.NoError(t, err)
	assert.NotContains(t, updated.SkillsOff, "global-off")

	// Decline keeps wake_by = NULL so the Bot cannot re-ask without a new owner turn.
	_, _, err = w.s.AddSkill(ctx, namedSkill(t, "declined-sk", "body"), SkillSource{Source: SkillUpload})
	require.NoError(t, err)
	_, err = w.s.AddChatMessage(ctx, w.main.ID, ChatOwner, "try declined-sk")
	require.NoError(t, err)
	w.wakes(t)

	reqDecline, err := w.s.RequestSkill(ctx, bot.ID, w.main.ID, "declined-sk", "please")
	require.NoError(t, err)
	declined, err := w.s.DecideConnectionRequest(ctx, reqDecline.ID, false)
	require.NoError(t, err)
	assert.Equal(t, RequestDeclined, declined.State)

	w.wakes(t)
	turn, err = w.s.OwnerTurn(ctx, w.main.ID)
	require.NoError(t, err)
	assert.False(t, turn, "declined skill wake-up keeps wake_by = NULL")

	reask, err := w.s.RequestSkill(ctx, bot.ID, w.main.ID, "declined-sk", "please again")
	require.NoError(t, err)
	assert.Equal(t, RequestDeclined, reask.State, "cannot re-ask after decline on non-owner turn")

	// Stale if skill was deleted before Decide.
	_, _, err = w.s.AddSkill(ctx, namedSkill(t, "ephemeral-sk", "body"), SkillSource{Source: SkillUpload})
	require.NoError(t, err)
	_, err = w.s.AddChatMessage(ctx, w.main.ID, ChatOwner, "try ephemeral")
	require.NoError(t, err)
	w.wakes(t)

	reqDel, err := w.s.RequestSkill(ctx, bot.ID, w.main.ID, "ephemeral-sk", "need it")
	require.NoError(t, err)
	require.NoError(t, w.s.DeleteSkill(ctx, "ephemeral-sk"))

	staleDel, err := w.s.DecideConnectionRequest(ctx, reqDel.ID, true)
	require.NoError(t, err)
	assert.Equal(t, RequestStale, staleDel.State)
	assert.Contains(t, staleDel.Why, "removed")

	// Stale if skill was already enabled before Decide.
	_, _, err = w.s.AddSkill(ctx, namedSkill(t, "raced-sk", "body"), SkillSource{Source: SkillUpload})
	require.NoError(t, err)
	reqRace, err := w.s.RequestSkill(ctx, bot.ID, w.main.ID, "raced-sk", "need it")
	require.NoError(t, err)

	updated, err = w.s.GetBot(ctx, bot.ID)
	require.NoError(t, err)
	updated.Skills = append(updated.Skills, "raced-sk")
	_, err = w.s.PutBot(ctx, updated)
	require.NoError(t, err)

	staleRace, err := w.s.DecideConnectionRequest(ctx, reqRace.ID, true)
	require.NoError(t, err)
	assert.Equal(t, RequestStale, staleRace.State)
	assert.Contains(t, staleRace.Why, "already enabled")
}

// Scenario (issue #2230): a non-main Bot asks for an unowned registered repository. The main Bot is always rejected.
// Owned repositories are never offered or stolen. Granting assigns the repo and wakes with wake_by = 'owner'; deleting
// or claiming the repo for another Bot before Decide fails closed to stale.
func TestRepoGrantDeclineStaleAndNeverSteals(t *testing.T) {
	t.Parallel()

	w := newRequestWorld(t)
	ctx := t.Context()

	_, err := w.s.AddRepo(ctx, "free-app", "acme/free-app", "main", "", "", "")
	require.NoError(t, err)
	_, err = w.s.AddRepo(ctx, "taken-app", "acme/taken-app", "main", "", "", "")
	require.NoError(t, err)
	_, err = w.s.AddRepo(ctx, "race-app", "acme/race-app", "main", "", "", "")
	require.NoError(t, err)
	_, err = w.s.AddRepo(ctx, "gone-app", "acme/gone-app", "main", "", "", "")
	require.NoError(t, err)

	rival, err := w.s.PutBot(ctx, Bot{Name: "rival", AgentSpec: AgentSpec{Instructions: "code"}})
	require.NoError(t, err)
	_, err = w.s.SetBotRepos(ctx, rival.ID, []string{"taken-app"})
	require.NoError(t, err)

	// Main Bot gets no grantable repos and RequestRepo is refused.
	mainBot, err := w.s.GetBot(ctx, DefaultBotID)
	require.NoError(t, err)
	mainRepos, err := w.s.GrantableRepos(ctx, mainBot)
	require.NoError(t, err)
	assert.Empty(t, mainRepos)

	mainBotChat, _, err := w.s.OpenMainChat(ctx, DefaultBotID, "", "", ChatModel{})
	require.NoError(t, err)
	_, err = w.s.RequestRepo(ctx, DefaultBotID, mainBotChat.ID, "free-app", "want it")
	require.ErrorIs(t, err, ErrForbidden)

	// Non-main Bot sees only unowned registered repos.
	grantable, err := w.s.GrantableRepos(ctx, w.bot)
	require.NoError(t, err)
	var repoNames []string
	for _, r := range grantable {
		repoNames = append(repoNames, r.Name)
	}
	assert.ElementsMatch(t, []string{"free-app", "race-app", "gone-app"}, repoNames)

	// Asking for a repo owned by another Bot is rejected (never steals or reveals).
	_, err = w.s.RequestRepo(ctx, w.bot.ID, w.main.ID, "taken-app", "steal it")
	require.ErrorIs(t, err, ErrNotFound)

	// Grant free-app.
	_, err = w.s.AddChatMessage(ctx, w.main.ID, ChatOwner, "work on free-app")
	require.NoError(t, err)
	w.wakes(t)

	asked, err := w.s.RequestRepo(ctx, w.bot.ID, w.main.ID, "free-app", "fix bug")
	require.NoError(t, err)
	assert.Equal(t, GrantRepo, asked.Kind)
	assert.Equal(t, "free-app", asked.Target)
	assert.Equal(t, "acme/free-app", asked.DisplayLabel)

	pushes := queuedPushes(t, w.s)
	require.NotEmpty(t, pushes)
	assert.Equal(t, "hr asks for a repository", pushes[len(pushes)-1].Title)
	assert.Contains(t, pushes[len(pushes)-1].Body, "acme/free-app: fix bug")

	decided, err := w.s.DecideConnectionRequest(ctx, asked.ID, true)
	require.NoError(t, err)
	assert.Equal(t, RequestGranted, decided.State)

	updated, err := w.s.GetBot(ctx, w.bot.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"acme/free-app"}, updated.Repos)

	w.wakes(t)
	turn, err := w.s.OwnerTurn(ctx, w.main.ID)
	require.NoError(t, err)
	assert.True(t, turn, "repo grant wake-up has wake_by = 'owner'")

	// Stale if claimed by another Bot before Decide (never steals!).
	reqRace, err := w.s.RequestRepo(ctx, w.bot.ID, w.main.ID, "race-app", "need race-app")
	require.NoError(t, err)
	_, err = w.s.SetBotRepos(ctx, rival.ID, []string{"taken-app", "race-app"})
	require.NoError(t, err)

	staleClaimed, err := w.s.DecideConnectionRequest(ctx, reqRace.ID, true)
	require.NoError(t, err)
	assert.Equal(t, RequestStale, staleClaimed.State)
	assert.Contains(t, staleClaimed.Why, "another bot")

	rivalAfter, err := w.s.GetBot(ctx, rival.ID)
	require.NoError(t, err)
	assert.Contains(t, rivalAfter.Repos, "acme/race-app", "rival keeps ownership")

	// Stale if repo deleted before Decide.
	reqGone, err := w.s.RequestRepo(ctx, w.bot.ID, w.main.ID, "gone-app", "need gone-app")
	require.NoError(t, err)
	require.NoError(t, w.s.RemoveRepo(ctx, "gone-app"))

	staleGone, err := w.s.DecideConnectionRequest(ctx, reqGone.ID, true)
	require.NoError(t, err)
	assert.Equal(t, RequestStale, staleGone.State)
	assert.Contains(t, staleGone.Why, "removed")
}
