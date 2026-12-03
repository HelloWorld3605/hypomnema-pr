package agentapi_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// wake starts a run of the triage Routine, has its check wake the Bot, and gives the token of the run's pi, as the
// coordinator makes it for the run's chat.
func (sw *secretaryWorld) wake() string {
	sw.t.Helper()

	pi, _ := sw.wakeIn()

	return pi
}

// wakeIn is wake with the run's chat.
func (sw *secretaryWorld) wakeIn() (pi, chat string) {
	sw.t.Helper()

	_, runID := sw.check()
	woke, err := sw.svc.WakeRoutineRun(sw.t.Context(), runID, "- Lark chat ThanhTV: 1 new\n")
	require.NoError(sw.t, err)

	pi, err = sw.svc.AddBotToken(sw.t.Context(), "pi", woke.Run.ChatID, sw.bot.ID)
	require.NoError(sw.t, err)

	return pi, woke.Run.ChatID
}

func memoryArgs(t *testing.T, args map[string]any) string {
	t.Helper()

	raw, err := json.Marshal(args)
	require.NoError(t, err)

	return string(raw)
}

// Scenario: issue #1119, items 2 and 6, and #1468 step 3: the triage Routine's read run learns. At its end the Bot
// writes what it learned, each entry with where it was read, into its notes of the owner's context: the core
// /memories/context/owner.md, which every prompt run of its Routines begins with, and the topic notes directly beside
// it. Nobody watches the run, so it may only add to them, as Hermes lets an unattended background review only add
// (tools/memory_tool.py, _background_delete_gate; issue 105921): it creates a note or inserts lines, and every
// str_replace, delete and rename is refused with a message that says so and changes nothing. MEMORY.md, which is in
// every chat's prompt, USER.md and the other notes stay as they are. A note keeps a note's limit: a change past it is
// refused and changes nothing. The Bot's own chats, which the owner watches, keep every command.
func TestAReadRunOnlyAddsToTheOwnersContext(t *testing.T) {
	t.Parallel()

	sw := newSecretaryWorld(t)
	ctx := t.Context()
	pi, triage := sw.wakeIn()
	dir := memorystore.BotDir(sw.bot.ID)
	topic := "/memories/context/lumen.md"

	_, err := sw.svc.Memories().WriteNote(ctx, dir, "/memories/people.md", "Kai: GenAI Fund.")
	require.NoError(t, err)

	people := "## People\n- Laura Nguyen (cô Laura): his lead at VTII; Vietnamese (lark chat oc_9, message om_1)\n"
	process := "## Recurring processes\n- ThanhTV sends a CV on Lark: add it to cô Laura's candidate sheet, tell anh " +
		"Thanh (lark chat oc_1, messages om_19, om_20)\n"
	lumen := "---\ntitle: Lumen Foods\ndescription: the catering account\naliases: [Lumen]\n---\n\n## People\n" +
		"- Minh Châu: ops lead (zalo g_lumen, z_c01)"

	for path, text := range map[string]string{memorystore.ContextFile: people, topic: lumen} {
		_, err := sw.svc.Memories().WriteNote(ctx, dir, path, text)
		require.NoError(t, err)
	}

	// Every change that rewrites or removes what a note of the owner's context holds, the core's or a topic's.
	for _, args := range []map[string]any{
		{"command": memorystore.StrReplace, "path": memorystore.ContextFile, "old_str": "his lead at VTII",
			"new_str": "his lead at VTII, VMAP"},
		{"command": memorystore.StrReplace, "path": topic, "old_str": "ops lead", "new_str": "ops lead, Lumen"},
		{"command": memorystore.StrReplace, "path": topic, "old_str": "- Minh Châu: ops lead (zalo g_lumen, z_c01)",
			"new_str": ""},
		{"command": memorystore.Delete, "path": memorystore.ContextFile},
		{"command": memorystore.Delete, "path": topic},
		{"command": memorystore.Delete, "path": "/memories/context"},
		{"command": memorystore.Rename, "old_path": memorystore.ContextFile, "new_path": "/memories/context/old.md"},
		{"command": memorystore.Rename, "old_path": topic, "new_path": "/memories/context/kite.md"},
	} {
		_, text, failed := sw.use(pi, agenttool.ToolMemory, memoryArgs(t, args))
		assert.True(t, failed, "%v", args)
		assert.Contains(t, text, "may only add to the owner's context", "%v", args)
		assert.Contains(t, text, "Nothing was changed", "%v", args)
		assert.Contains(t, text, "in your answer, for the owner", "%v", args)
	}

	// What the run may do: add lines to a note, or a new topic note.
	kite := "---\ntitle: Kite\n---\n- Kite is the Northwind move (whatsapp 8490000101@s.whatsapp.net, w_k01)"
	for _, args := range []map[string]any{
		{"command": memorystore.Insert, "path": memorystore.ContextFile, "insert_line": 2, "insert_text": process},
		{"command": memorystore.Insert, "path": topic, "insert_line": 8,
			"insert_text": "- Invoices go to billing@lumen.example (zalo g_lumen, z_billing)"},
		{"command": memorystore.Create, "path": "/memories/context/kite.md", "file_text": kite},
	} {
		_, text, failed := sw.use(pi, agenttool.ToolMemory, memoryArgs(t, args))
		assert.False(t, failed, "%v %v: %s", args["command"], args["path"], text)
	}

	note, err := sw.svc.Memories().ReadNote(ctx, dir, memorystore.ContextFile)
	require.NoError(t, err)
	assert.Equal(t, people+strings.TrimSuffix(process, "\n"), note.Text)

	added, err := sw.svc.Memories().ReadNote(ctx, dir, topic)
	require.NoError(t, err)
	assert.Equal(t, lumen+"\n- Invoices go to billing@lumen.example (zalo g_lumen, z_billing)", added.Text)

	// Nothing outside the owner's context, added or not.
	for _, args := range []map[string]any{
		{"command": memorystore.Create, "path": "/memories/thanh.md", "file_text": "CVs go to the sheet."},
		{"command": memorystore.Insert, "path": "/memories/people.md", "insert_line": 0, "insert_text": "x"},
		{"command": memorystore.Insert, "path": "/memories/MEMORY.md", "insert_line": 0, "insert_text": "x"},
		{"command": memorystore.Insert, "path": "/memories/USER.md", "insert_line": 0, "insert_text": "x"},
		{"command": memorystore.Create, "path": "/memories/context2/other.md", "file_text": "x"},
		{"command": "undo", "path": memorystore.ContextFile},
	} {
		_, text, failed := sw.use(pi, agenttool.ToolMemory, memoryArgs(t, args))
		assert.True(t, failed, "%v", args)
		assert.Contains(t, text, agenttool.ReadRunRefusal, "%v", args)
	}

	notes, err := sw.svc.Memories().Notes(ctx, dir)
	require.NoError(t, err)
	require.Len(t, notes, 4, "no note but the new topic was made, and none removed or moved")

	for path, want := range map[string]string{
		memorystore.ContextFile: note.Text, topic: added.Text, "/memories/context/kite.md": kite,
		"/memories/people.md": "Kai: GenAI Fund.",
	} {
		kept, err := sw.svc.Memories().ReadNote(ctx, dir, path)
		require.NoError(t, err)
		assert.Equal(t, want, kept.Text, "%s: a refused change changes nothing", path)
	}

	bot, err := sw.svc.GetBot(ctx, sw.bot.ID)
	require.NoError(t, err)
	assert.Empty(t, bot.Memory, "MEMORY.md is unchanged")

	_, text, failed := sw.use(pi, agenttool.ToolMemory, memoryArgs(t, map[string]any{
		"command": memorystore.Insert, "path": memorystore.ContextFile, "insert_line": 0,
		"insert_text": strings.Repeat("x", memorystore.MaxNoteBytes),
	}))
	assert.True(t, failed, text)
	assert.Contains(t, text, "over a note's limit")

	after, err := sw.svc.Memories().ReadNote(ctx, dir, memorystore.ContextFile)
	require.NoError(t, err)
	assert.Equal(t, note.Text, after.Text, "a change past the limit changes nothing")

	// On the owner's turn they change and go, in the read run's own chat too: he asks there, and only his context
	// changes, while the rest of the memory stays out of that chat's reach.
	asked, err := sw.svc.AddChatMessage(ctx, triage, orchestration.ChatOwner, "sửa giúp anh dòng VTII")
	require.NoError(t, err)
	require.NoError(t, sw.svc.MarkDelivered(ctx, triage, asked.Seq), "pi is given his message as its turn")

	_, text, failed = sw.use(pi, agenttool.ToolMemory, memoryArgs(t, map[string]any{"command": memorystore.StrReplace,
		"path": memorystore.ContextFile, "old_str": "his lead at VTII;", "new_str": "his lead at VTII (VMAP);"}))
	require.False(t, failed, "his turn in the triage's chat: %s", text)

	for _, args := range []map[string]any{
		{"command": memorystore.Insert, "path": "/memories/MEMORY.md", "insert_line": 0, "insert_text": "x"},
		{"command": memorystore.StrReplace, "path": "/memories/people.md", "old_str": "Kai", "new_str": "Kai Yong"},
		{"command": memorystore.Rename, "old_path": topic, "new_path": "/memories/lumen.md"},
	} {
		_, text, failed := sw.use(pi, agenttool.ToolMemory, memoryArgs(t, args))
		assert.True(t, failed, "%v", args)
		assert.Contains(t, text, agenttool.ReadRunRefusal, "%v", args)
	}

	// A chat of the Bot's own, where the owner asks, changes and removes them.
	chat, err := sw.svc.CreateChat(ctx, sw.bot.ID, "")
	require.NoError(t, err)
	own, err := sw.svc.AddBotToken(ctx, "pi", chat.ID, sw.bot.ID)
	require.NoError(t, err)
	asked, err = sw.svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "sửa ghi chú giúp anh")
	require.NoError(t, err)
	require.NoError(t, sw.svc.MarkDelivered(ctx, chat.ID, asked.Seq))

	for _, args := range []map[string]any{
		{"command": memorystore.StrReplace, "path": memorystore.ContextFile, "old_str": "his lead at VTII",
			"new_str": "his lead at VTII, VMAP"},
		{"command": memorystore.Delete, "path": topic},
	} {
		_, text, failed := sw.use(own, agenttool.ToolMemory, memoryArgs(t, args))
		require.False(t, failed, "%v: %s", args["command"], text)
	}

	changed, err := sw.svc.Memories().ReadNote(ctx, dir, memorystore.ContextFile)
	require.NoError(t, err)
	assert.Contains(t, changed.Text, "his lead at VTII, VMAP (VMAP);")

	_, err = sw.svc.Memories().ReadNote(ctx, dir, topic)
	require.Error(t, err, "the owner's chat removed the topic note")
}

// Scenario: issue #1119, item 4: the owner corrects the Bot between two triage runs. He adds an item by hand and
// drops one the Bot proposed; the Bot's other item he leaves alone. The next run lists, with inbox_list's
// owner_changed_since, the two he touched with what he did, closed ones too, and not the one he left alone.
func TestATriageRunSeesTheOwnersCorrections(t *testing.T) {
	t.Parallel()

	sw := newSecretaryWorld(t)
	ctx := t.Context()
	pi := sw.wake()

	proposed := sw.inbox(pi, agenttool.ToolInboxAdd, map[string]any{"title": "Maybe answer Linh's mail"})
	untouched := sw.inbox(pi, agenttool.ToolInboxAdd, map[string]any{"title": "Maybe send Lan the slides"})

	_, err := sw.svc.Inbox().Drop(ctx, inboxstore.Change{
		Actor: inboxstore.Actor{Kind: inboxstore.Owner}, ID: proposed.ID, Revision: 1,
	}, "Linh's mail is Lan's.", nil)
	require.NoError(t, err)

	byHand, err := sw.svc.Inbox().Create(ctx, inboxstore.Actor{Kind: inboxstore.Owner}, inboxstore.NewTodo{
		Title: "Add ThanhTV's CV to cô Laura's candidate sheet", State: inboxstore.Open,
		Source: inboxstore.Source{Kind: inboxstore.ByHand}, Assignee: inboxstore.Assignee{Kind: inboxstore.Me},
	})
	require.NoError(t, err)

	_, text, failed := sw.use(pi, agenttool.ToolInboxList, `{"owner_changed_since":"2000-01-01T00:00:00Z"}`)
	require.False(t, failed, text)

	var page struct {
		Total int `json:"total"`
		Items []struct {
			ID      string           `json:"id"`
			State   string           `json:"state"`
			History []map[string]any `json:"history"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &page), text)

	assert.Equal(t, 2, page.Total)

	got := map[string]int{}
	for i, item := range page.Items {
		got[item.ID] = i
	}

	require.Contains(t, got, proposed.ID)
	require.Contains(t, got, byHand.ID)
	assert.NotContains(t, got, untouched.ID, "the owner left it alone")

	dropped := page.Items[got[proposed.ID]]
	assert.Equal(t, inboxstore.Dropped, dropped.State)
	require.Len(t, dropped.History, 1, "only his change, not the Bot's create")
	assert.Equal(t, "owner", dropped.History[0]["by"])
	assert.Contains(t, dropped.History[0]["after"], "close_reason")

	_, text, failed = sw.use(pi, agenttool.ToolInboxList, `{"owner_changed_since":"yesterday"}`)
	assert.True(t, failed, text)
	assert.Contains(t, text, "RFC 3339")
}

// Scenario: review round 1 of PR #1770 (#1468 step 3): the brief Routine is a full run (deploy/thu-ky/setup.sh:60-65),
// on its 08:00 and 17:00 schedule, and nobody watches it either. Its Bot's pi may only add to the owner's context, as
// a read run may (the owner, 2026-12-03: "a run the owner does not watch (the triage and brief read runs) may only
// add"): a str_replace, delete or rename of a note there is refused and changes nothing, while insert and a new topic
// note work, and its other notes and tools stay a full run's. Once the owner writes in the run's chat, it is his turn
// and every command is back, as in a chat of his own.
func TestReviewScheduledBriefMustOnlyAdd(t *testing.T) {
	t.Parallel()

	// 07:30 in Hanoi, half an hour before the brief's first time of the day.
	clock := newHeldClock(time.Date(2026, 12, 3, 0, 30, 0, 0, time.UTC))
	w := newWorldAt(t, clock)
	ctx := t.Context()

	bot, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "Thư ký"})
	require.NoError(t, err)

	_, err = w.svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot: bot.ID, Name: "brief", Kind: routinestore.RoutinePrompt, Prompt: "Write the owner's brief now.",
		Cron: "0 8,17 * * *", Timezone: "Asia/Ho_Chi_Minh", Summary: "The owner's brief from his Inbox, on Lark",
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	dir := memorystore.BotDir(bot.ID)
	topic := "/memories/context/lumen.md"
	old := "- Lumen invoices go to chị Châu on Zalo at each month's end. (zalo g_lumen, z_c04)"
	core := "## Recurring processes\n" + old + "\n"
	lumen := "---\ntitle: Lumen Foods\n---\n- Minh Châu: ops lead (zalo g_lumen, z_c01)"

	for path, text := range map[string]string{memorystore.ContextFile: core, topic: lumen,
		"/memories/people.md": "Kai: GenAI Fund."} {
		_, err := w.svc.Memories().WriteNote(ctx, dir, path, text)
		require.NoError(t, err)
	}

	clock.Add(time.Hour)

	started, _, err := w.svc.ClaimDueRoutines(ctx, 0)
	require.NoError(t, err)
	require.Len(t, started, 1, "the brief is due at 08:00")
	require.Equal(t, routinestore.StartedBySchedule, started[0].Run.StartedBy)
	require.Equal(t, routinestore.AccessFull, started[0].Run.Access, "the brief is a full run")

	chat := started[0].Run.ChatID
	_, _, err = w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)
	pi, err := w.svc.AddBotToken(ctx, "pi", chat, bot.ID)
	require.NoError(t, err)

	mine, err := w.svc.OwnerTurn(ctx, chat)
	require.NoError(t, err)
	require.False(t, mine, "a scheduled run is no turn of his")

	use := func(token string, args map[string]any) (string, bool) {
		t.Helper()

		_, text, failed := w.use(token, agenttool.ToolMemory, memoryArgs(t, args))

		return text, failed
	}

	for _, args := range []map[string]any{
		{"command": memorystore.StrReplace, "path": memorystore.ContextFile, "old_str": "on Zalo", "new_str": "by mail"},
		{"command": memorystore.StrReplace, "path": topic, "old_str": "ops lead", "new_str": "ops"},
		{"command": memorystore.Delete, "path": topic},
		{"command": memorystore.Delete, "path": memorystore.ContextDir},
		{"command": memorystore.Rename, "old_path": topic, "new_path": "/memories/lumen.md"},
		{"command": memorystore.Rename, "old_path": memorystore.ContextDir, "new_path": "/memories/old"},
	} {
		text, failed := use(pi, args)
		assert.True(t, failed, "startedBy=schedule access=full ownerTurn=false refused=%v: %v", failed, args)
		assert.Contains(t, text, "may only add to the owner's context", "%v", args)
	}

	for path, want := range map[string]string{memorystore.ContextFile: core, topic: lumen} {
		kept, err := w.svc.Memories().ReadNote(ctx, dir, path)
		require.NoError(t, err)
		assert.Equal(t, want, kept.Text, "%s: a refused change changes nothing", path)
	}

	// What it may still do: add to the owner's context, and anything a full run may do with its other notes.
	added := "- Changed 2026-12-03: Lumen invoices go to billing@lumen.example. (zalo g_lumen, z_billing)"
	for _, args := range []map[string]any{
		{"command": memorystore.Insert, "path": memorystore.ContextFile, "insert_line": 2, "insert_text": added},
		{"command": memorystore.Create, "path": "/memories/context/kite.md", "file_text": "---\ntitle: Kite\n---\n"},
		{"command": memorystore.StrReplace, "path": "/memories/people.md", "old_str": "Kai", "new_str": "Kai Yong"},
		{"command": memorystore.Insert, "path": "/memories/MEMORY.md", "insert_line": 0, "insert_text": "x"},
	} {
		text, failed := use(pi, args)
		assert.False(t, failed, "%v %v: %s", args["command"], args["path"], text)
	}

	kept, err := w.svc.Memories().ReadNote(ctx, dir, memorystore.ContextFile)
	require.NoError(t, err)
	assert.Equal(t, core+added, kept.Text, "the old line stays, the new one beside it")

	// The owner answers in the run's chat: his turn, every command.
	asked, err := w.svc.AddChatMessage(ctx, chat, orchestration.ChatOwner, "bỏ dòng cũ về hóa đơn Lumen đi em")
	require.NoError(t, err)
	require.NoError(t, w.svc.MarkDelivered(ctx, chat, asked.Seq), "pi is given his message as its turn")

	text, failed := use(pi, map[string]any{"command": memorystore.StrReplace, "path": memorystore.ContextFile,
		"old_str": old + "\n", "new_str": ""})
	require.False(t, failed, "his turn: %s", text)
}

// briefWorld is the brief Routine as deploy/thu-ky/setup.sh makes it (full, 08:00 and 17:00 Hanoi time) on a Bot
// whose owner's context holds a core and a topic note, on a held clock at 07:30 Hanoi time.
type briefWorld struct {
	*world
	clock *heldClock
	bot   orchestration.Bot
	brief routinestore.Routine
	dir   memorystore.Dir
	core  string
}

const lumenInvoices = "- Lumen invoices go to chị Châu on Zalo at each month's end. (zalo g_lumen, z_c04)"

func newBriefWorld(t *testing.T) *briefWorld {
	t.Helper()

	clock := newHeldClock(time.Date(2026, 12, 3, 0, 30, 0, 0, time.UTC))
	bw := &briefWorld{world: newWorldAt(t, clock), clock: clock, core: "## Recurring processes\n" + lumenInvoices + "\n"}
	ctx := t.Context()

	var err error

	bw.bot, err = bw.svc.PutBot(ctx, orchestration.Bot{Name: "Thư ký"})
	require.NoError(t, err)

	bw.brief, err = bw.svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot: bw.bot.ID, Name: "brief", Kind: routinestore.RoutinePrompt, Prompt: "Write the owner's brief now.",
		Cron: "0 8,17 * * *", Timezone: "Asia/Ho_Chi_Minh",
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	bw.dir = memorystore.BotDir(bw.bot.ID)
	_, err = bw.svc.Memories().WriteNote(ctx, bw.dir, memorystore.ContextFile, bw.core)
	require.NoError(t, err)

	_, _, err = bw.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)

	return bw
}

// scheduled runs the brief at 08:00, by its schedule, and gives its chat and its pi's token.
func (bw *briefWorld) scheduled() (chat, pi string) {
	bw.t.Helper()

	bw.clock.Add(time.Hour)

	started, _, err := bw.svc.ClaimDueRoutines(bw.t.Context(), 0)
	require.NoError(bw.t, err)
	require.Len(bw.t, started, 1)

	chat = started[0].Run.ChatID
	pi, err = bw.svc.AddBotToken(bw.t.Context(), "pi", chat, bw.bot.ID)
	require.NoError(bw.t, err)

	return chat, pi
}

// rewrite has pi replace the old invoice line of the core, and says whether it was refused, with the text.
func (bw *briefWorld) rewrite(pi string) (string, bool) {
	bw.t.Helper()

	_, text, failed := bw.use(pi, agenttool.ToolMemory, memoryArgs(bw.t, map[string]any{
		"command": memorystore.StrReplace, "path": memorystore.ContextFile, "old_str": "on Zalo", "new_str": "by mail",
	}))

	return text, failed
}

// backgroundEnds has a background command of the chat end, which wakes the chat's pi (orchestration.EndBackground).
func (bw *briefWorld) backgroundEnds(chat string) {
	bw.t.Helper()

	ctx := bw.t.Context()
	require.NoError(bw.t, bw.svc.StartBackground(ctx, chat, "pi", "bg_build01"))

	code := 0
	woke, err := bw.svc.EndBackground(ctx, chat, orchestration.BackgroundEnd{ID: "bg_build01", ExitCode: &code})
	require.NoError(bw.t, err)
	require.True(bw.t, woke)
}

// Scenario: review round 2 of PR #1770 (#1468 step 3): the brief started off its schedule is no more watched than a
// scheduled one. The Bot runs it in the background with its routines tool from its own chat (the path the owner's
// Run now takes too); the run's own pi is off the owner's turn, so it may only add to the owner's context: its
// str_replace of the core is refused and changes nothing.
func TestReview1770BotStartsBriefInBackground(t *testing.T) {
	t.Parallel()

	w, _, _ := gatewayWorld(t, false, map[string]string{})
	ctx := t.Context()

	brief, err := w.svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot: orchestration.DefaultBotID, Name: "brief", Kind: routinestore.RoutinePrompt,
		Prompt: "Write the owner's brief now.", Cron: "0 8,17 * * *", Timezone: "Asia/Ho_Chi_Minh",
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	dir := memorystore.BotDir(orchestration.DefaultBotID)
	core := "## Recurring processes\n" + lumenInvoices + "\n"
	_, err = w.svc.Memories().WriteNote(ctx, dir, memorystore.ContextFile, core)
	require.NoError(t, err)

	_, _, err = w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)

	own, err := w.svc.CreateChat(ctx, orchestration.DefaultBotID, "")
	require.NoError(t, err)
	mine, err := w.svc.AddBotToken(ctx, "pi", own.ID, orchestration.DefaultBotID)
	require.NoError(t, err)

	run := routineArgs(t, map[string]any{"action": "run", "name": "brief"})
	_, text, failed := w.use(mine, agenttool.ToolRoutines, run)
	require.False(t, failed, text)
	require.Contains(t, text, "it goes on in the background")

	runs, _, err := w.svc.Routines().RoutineRunPage(ctx, brief.ID, 1, 0)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	require.Equal(t, routinestore.StartedByHand, runs[0].StartedBy)

	pi, err := w.svc.AddBotToken(ctx, "pi", runs[0].ChatID, orchestration.DefaultBotID)
	require.NoError(t, err)

	turn, err := w.svc.OwnerTurn(ctx, runs[0].ChatID)
	require.NoError(t, err)
	require.False(t, turn)

	_, text, failed = w.use(pi, agenttool.ToolMemory, memoryArgs(t, map[string]any{
		"command": memorystore.StrReplace, "path": memorystore.ContextFile, "old_str": "on Zalo", "new_str": "by mail",
	}))
	assert.True(t, failed, "source=manual access=full ownerTurn=false refused=%v: %s", failed, text)
	assert.Contains(t, text, "may only add to the owner's context")

	kept, err := w.svc.Memories().ReadNote(ctx, dir, memorystore.ContextFile)
	require.NoError(t, err)
	assert.Equal(t, core, kept.Text, "the old line is kept")
}

// Scenario: review round 2 of PR #1770, settled by issue #468 and PR #1782: the owner asks, in the scheduled brief's
// chat, to correct his context, and pi is given his message as its turn. A background command of the chat ends
// meanwhile: its wake-up, not given to pi yet, ends his turn at once (#468: an input from anyone else ends it, given or
// about to be), so a rewrite of his context is refused and changes nothing, and it stays refused while pi runs the
// wake-up. Once he writes again and pi is given his message alone, the same rewrite goes through.
func TestReview1770PendingWakeUpKeepsTheOwnersTurn(t *testing.T) {
	t.Parallel()

	bw := newBriefWorld(t)
	ctx := t.Context()
	chat, pi := bw.scheduled()

	asked, err := bw.svc.AddChatMessage(ctx, chat, orchestration.ChatOwner, "sửa dòng hóa đơn Lumen: gửi qua mail")
	require.NoError(t, err)
	require.NoError(t, bw.svc.MarkDelivered(ctx, chat, asked.Seq), "pi has his message as its turn")

	text, failed := bw.rewrite(pi)
	require.False(t, failed, "his turn, nothing waiting: %s", text)

	_, err = bw.svc.Memories().WriteNote(ctx, bw.dir, memorystore.ContextFile, bw.core)
	require.NoError(t, err)

	bw.backgroundEnds(chat)

	text, failed = bw.rewrite(pi)
	assert.True(t, failed, "a wake-up waits undelivered: not his turn (#468): %s", text)
	assert.Contains(t, text, "may only add to the owner's context")

	msgs, err := bw.svc.ListChatMessages(ctx, chat, asked.Seq, 0)
	require.NoError(t, err)
	require.NotEmpty(t, msgs)
	require.NoError(t, bw.svc.MarkDelivered(ctx, chat, msgs[len(msgs)-1].Seq), "pi is given the wake-up")

	text, failed = bw.rewrite(pi)
	assert.True(t, failed, "pi runs the wake-up: not his turn: %s", text)

	kept, err := bw.svc.Memories().ReadNote(ctx, bw.dir, memorystore.ContextFile)
	require.NoError(t, err)
	assert.Equal(t, bw.core, kept.Text, "the refused rewrites changed nothing")

	again, err := bw.svc.AddChatMessage(ctx, chat, orchestration.ChatOwner, "sửa lại dòng hóa đơn Lumen giúp anh")
	require.NoError(t, err)

	text, failed = bw.rewrite(pi)
	assert.True(t, failed, "his message not given yet: %s", text)

	require.NoError(t, bw.svc.MarkDelivered(ctx, chat, again.Seq), "pi is given his message alone")

	text, failed = bw.rewrite(pi)
	assert.False(t, failed, "his turn again: %s", text)
}

// Scenario: review round 2 of PR #1770: the brief's chat outlives its run's record, which the control plane removes
// after a while (routinestore.PruneRoutineRuns). A background command of that chat ending wakes its pi with no turn of
// the owner's, so it may only add to his context, record or none.
func TestReview1770ReopenedBriefChatOnlyAdds(t *testing.T) {
	t.Parallel()

	bw := newBriefWorld(t)
	ctx := t.Context()
	chat, pi := bw.scheduled()

	runs, _, err := bw.svc.Routines().RoutineRunPage(ctx, bw.brief.ID, 1, 0)
	require.NoError(t, err)
	_, err = bw.svc.FinishRoutineRun(ctx, runs[0].ID, routinestore.RunResult{State: routinestore.RunSucceeded})
	require.NoError(t, err)

	bw.clock.Add(8 * 24 * time.Hour)
	require.NoError(t, bw.svc.Routines().PruneRoutineRuns(ctx))

	runs, _, err = bw.svc.Routines().RoutineRunPage(ctx, bw.brief.ID, 1, 0)
	require.NoError(t, err)
	require.Empty(t, runs, "the run's record is gone")

	bw.backgroundEnds(chat)

	text, failed := bw.rewrite(pi)
	assert.True(t, failed, "scheduled=false refused=%v: %s", failed, text)
	assert.Contains(t, text, "may only add to the owner's context")

	kept, err := bw.svc.Memories().ReadNote(ctx, bw.dir, memorystore.ContextFile)
	require.NoError(t, err)
	assert.Equal(t, bw.core, kept.Text)
}

// viaPi runs a memory command as pi does: it checks the arguments against the schema the tools list gives the agent
// (pi's runToolCall refuses a command outside the enum with "Validation failed" before any call), and only then
// calls the control plane. It says whether the call failed, and why.
func viaPi(t *testing.T, w *world, token string, args map[string]any) (string, bool) {
	t.Helper()

	var schema struct {
		Properties struct {
			Command struct {
				Enum []string `json:"enum"`
			} `json:"command"`
		} `json:"properties"`
	}

	for _, tool := range w.tools(token) {
		if tool.Name == agenttool.ToolMemory {
			require.NoError(t, json.Unmarshal(tool.InputSchema, &schema))
		}
	}

	if command, _ := args["command"].(string); !slices.Contains(schema.Properties.Command.Enum, command) {
		return "Validation failed: command must be one of " + strings.Join(schema.Properties.Command.Enum, ", "), true
	}

	_, text, failed := w.use(token, agenttool.ToolMemory, memoryArgs(t, args))

	return text, failed
}

// Scenario: review round 3 of PR #1770: the owner asks, in the triage's read-run chat, to correct his context. pi
// checks its calls against the schema it was given, so that schema must offer str_replace, delete and rename, and the
// server's gate decides by the turn: on his delivered turn the correction reaches the server and goes through; on the
// run's own turn, and on a background command's wake-up, the server refuses it and says the turn may only add.
func TestReview1770OwnerCorrectsHisContextThroughPiInTheTriageChat(t *testing.T) {
	t.Parallel()

	sw := newSecretaryWorld(t)
	ctx := t.Context()
	pi, triage := sw.wakeIn()
	dir := memorystore.BotDir(sw.bot.ID)
	core := "## People\n- Lan Anh: his lead at Acme. (lark chat oc_1, om_1)\n"

	_, err := sw.svc.Memories().WriteNote(ctx, dir, memorystore.ContextFile, core)
	require.NoError(t, err)

	fix := map[string]any{"command": memorystore.StrReplace, "path": memorystore.ContextFile,
		"old_str": "his lead at Acme", "new_str": "his lead at Acme Labs"}

	text, failed := viaPi(t, sw.world, pi, fix)
	assert.True(t, failed, "the run's own turn")
	assert.Contains(t, text, "may only add to the owner's context", "the server refuses it, in words that teach")

	asked, err := sw.svc.AddChatMessage(ctx, triage, orchestration.ChatOwner, "sửa: anh Lan Anh là lead ở Acme Labs")
	require.NoError(t, err)
	require.NoError(t, sw.svc.MarkDelivered(ctx, triage, asked.Seq), "pi is given his message")

	text, failed = viaPi(t, sw.world, pi, fix)
	require.False(t, failed, "his turn in the triage chat, through pi's schema: %s", text)

	kept, err := sw.svc.Memories().ReadNote(ctx, dir, memorystore.ContextFile)
	require.NoError(t, err)
	assert.Contains(t, kept.Text, "his lead at Acme Labs")

	require.NoError(t, sw.svc.StartBackground(ctx, triage, "pi", "bg_check01"))
	code := 0
	_, err = sw.svc.EndBackground(ctx, triage, orchestration.BackgroundEnd{ID: "bg_check01", ExitCode: &code})
	require.NoError(t, err)

	for _, args := range []map[string]any{
		{"command": memorystore.StrReplace, "path": memorystore.ContextFile, "old_str": "Acme Labs", "new_str": "X"},
		{"command": memorystore.Delete, "path": memorystore.ContextFile},
		{"command": memorystore.Rename, "old_path": memorystore.ContextFile, "new_path": "/memories/context/old.md"},
	} {
		text, failed := viaPi(t, sw.world, pi, args)
		assert.True(t, failed, "a wake-up's turn: %v", args)
		assert.Contains(t, text, "may only add to the owner's context", "the server refuses it: %v", args)
	}

	after, err := sw.svc.Memories().ReadNote(ctx, dir, memorystore.ContextFile)
	require.NoError(t, err)
	assert.Equal(t, kept.Text, after.Text, "refused changes change nothing")
}
