package agentapi_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// wake starts a run of the triage Routine, has its check wake the Bot, and gives the token of the run's pi, as the
// coordinator makes it for the run's chat.
func (sw *secretaryWorld) wake() string {
	sw.t.Helper()

	_, runID := sw.check()
	woke, err := sw.svc.WakeRoutineRun(sw.t.Context(), runID, "- Lark chat ThanhTV: 1 new\n")
	require.NoError(sw.t, err)

	pi, err := sw.svc.AddBotToken(sw.t.Context(), "pi", woke.Run.ChatID, sw.bot.ID)
	require.NoError(sw.t, err)

	return pi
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
	pi := sw.wake()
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
		assert.Contains(t, text, "This run may only add to the owner's context", "%v", args)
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

	// A chat of the Bot's own, which the owner watches, still changes and removes them.
	chat, err := sw.svc.CreateChat(ctx, sw.bot.ID, "")
	require.NoError(t, err)
	own, err := sw.svc.AddBotToken(ctx, "pi", chat.ID, sw.bot.ID)
	require.NoError(t, err)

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
	assert.Contains(t, changed.Text, "his lead at VTII, VMAP")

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
