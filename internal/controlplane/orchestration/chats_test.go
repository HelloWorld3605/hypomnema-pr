package orchestration

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// Scenario: the owner writes to pi; the message waits until pi has it, and
// is delivered once. pi's reply is a record only.
func TestOwnerMessagesWaitForPi(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	chat, err := w.s.CreateChat(ctx, "", "")
	require.NoError(t, err)
	assert.Equal(t, "Chat", chat.Title)

	first, err := w.s.AddChatMessage(ctx, chat.ID, ChatOwner, "add a health page to demo")
	require.NoError(t, err)

	pending, err := w.s.ChatsWithUndelivered(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{chat.ID}, pending)

	require.NoError(t, w.s.MarkDelivered(ctx, chat.ID, first.Seq))

	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatCoordinator, "On it.")
	require.NoError(t, err)
	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatSystem, "ran: hypomnema runs create")
	require.NoError(t, err)

	undelivered, err := w.s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)
	assert.Empty(t, undelivered, "replies and tool lines are never delivered")

	second, err := w.s.AddChatMessage(ctx, chat.ID, ChatOwner, "and a test")
	require.NoError(t, err)

	undelivered, err = w.s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)
	require.Len(t, undelivered, 1)
	assert.Equal(t, second.Seq, undelivered[0].Seq)

	all, err := w.s.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)
	assert.Len(t, all, 4)
	assert.NotNil(t, all[0].DeliveredAt)

	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatOwner, "   ")
	require.ErrorIs(t, err, ErrInvalid)

	_, err = w.s.AddChatMessage(ctx, "cht_none", ChatOwner, "hello")
	require.ErrorIs(t, err, ErrNotFound)
}

// Scenario: pi created a Run from a chat. Events that need a coordinator
// wake the chat, each once; others do not.
func TestRunEventsWakeTheirChatOnce(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	ctx := t.Context()

	chat, err := w.s.CreateChat(ctx, "", "health page")
	require.NoError(t, err)

	run, err := w.s.CreateRun(ctx, NewRun{Objective: "health page", CreatedBy: "pi", ChatID: chat.ID})
	require.NoError(t, err)
	assert.Equal(t, chat.ID, run.ChatID)

	_, err = w.s.CreateRun(ctx, NewRun{Objective: "x", CreatedBy: "pi", ChatID: "cht_none"})
	require.ErrorIs(t, err, ErrNotFound)

	tasks, err := w.s.CreateTasks(ctx, run.ID, []NewTask{{Ref: "a", Spec: "a"}})
	require.NoError(t, err)

	n, err := w.s.WakeChats(ctx)
	require.NoError(t, err)
	assert.Zero(t, n, "creating a Task needs no coordinator")

	require.NoError(t, w.s.CancelTask(ctx, tasks[0].ID))

	n, err = w.s.WakeChats(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	wakes, err := w.s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)
	require.Len(t, wakes, 1)
	require.NoError(t, w.s.MarkDelivered(ctx, chat.ID, wakes[0].Seq))

	n, err = w.s.WakeChats(ctx)
	require.NoError(t, err)
	assert.Zero(t, n, "a delivered wake-up still advances the cursor")

	err = w.s.FinishRun(ctx, run.ID)
	require.NoError(t, err)

	n, err = w.s.WakeChats(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	wakes, err = w.s.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)
	require.Len(t, wakes, 2)
	assert.Contains(t, wakes[0].Text, "Task "+tasks[0].ID+" of run "+run.ID+" is canceled")
	assert.Contains(t, wakes[0].Text, "hypomnema tasks show "+tasks[0].ID+" --json")
	assert.Contains(t, wakes[1].Text, "Run "+run.ID+" is finished")
	assert.Equal(t, ChatSystem, wakes[0].Role)
	assert.Equal(t, ChatWake, wakes[0].Kind)
	assert.NotZero(t, wakes[0].EventSeq)
	assert.NotNil(t, wakes[0].DeliveredAt)
	assert.Greater(t, wakes[1].EventSeq, wakes[0].EventSeq)
}

// Scenario: the web reads a chat whose Run has a Task done, a Task failed
// and a question to the coordinator. Each wake-up comes with what its event
// says, the Run, the Task, the question and the status; the owner's message
// has none, and pi is given the rows without it. The failed Task's second and
// third failures for the same reason were escalated (issue #856).
func TestAWakeUpComesWithItsEvent(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	chat, err := w.s.CreateChat(ctx, "", "health page")
	require.NoError(t, err)

	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "health page", CreatedBy: "pi", ChatID: chat.ID})
	require.NoError(t, err)

	tasks := w.tasks(NewTask{Ref: "a", Spec: "a"}, NewTask{Ref: "b", Spec: "b"}, NewTask{Ref: "c", Spec: "c"})

	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatOwner, "how is it going?")
	require.NoError(t, err)

	w.succeed(tasks[0].ID, "health page added")
	w.failForGood(tasks[1].ID)

	_, c := w.start(tasks[2].ID)
	question := w.ask(c, libraryChoice(AddressCoordinator))

	_, err = w.s.WakeChats(ctx)
	require.NoError(t, err)

	msgs, err := w.s.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)
	require.Len(t, msgs, 6)
	assert.Nil(t, msgs[0].Wake, "an owner message reports no event")

	repeated := WakeEvent{
		Event: EventEscalation, RunID: w.run.ID, TaskID: tasks[1].ID, Escalation: "repeated_failure",
		Reason: "worker_error",
	}
	want := []WakeEvent{
		{Event: EventTaskStatus, RunID: w.run.ID, TaskID: tasks[0].ID, Status: "succeeded"},
		repeated,
		repeated,
		{Event: EventTaskStatus, RunID: w.run.ID, TaskID: tasks[1].ID, Status: "failed",
			Reason: "3 failed attempts; the last: worker_error"},
		{Event: EventQuestionOpened, RunID: w.run.ID, TaskID: tasks[2].ID, QuestionID: question},
	}
	for i, m := range msgs[1:] {
		assert.Equal(t, ChatWake, m.Kind)
		require.NotNil(t, m.Wake, m.Text)
		assert.Equal(t, want[i], *m.Wake, m.Text)
	}

	undelivered, err := w.s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)
	require.Len(t, undelivered, 6)
	assert.Nil(t, undelivered[1].Wake, "pi reads the wake-up's text, not its event")
}

// Scenario: a chat started without a title, as from the CLI, takes its first
// owner message's first line; a chat with a title keeps it.
func TestAChatIsNamedByItsFirstMessage(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	untitledChat, err := w.s.CreateChat(ctx, "", "")
	require.NoError(t, err)
	assert.Equal(t, "Chat", untitledChat.Title)

	_, err = w.s.AddChatMessage(ctx, untitledChat.ID, ChatOwner, "  add a health page\nwith a test")
	require.NoError(t, err)
	_, err = w.s.AddChatMessage(ctx, untitledChat.ID, ChatOwner, "and docs")
	require.NoError(t, err)

	got, err := w.s.GetChat(ctx, untitledChat.ID)
	require.NoError(t, err)
	assert.Equal(t, "add a health page", got.Title, "the first message names it, once")

	named, err := w.s.CreateChat(ctx, "", "release notes")
	require.NoError(t, err)
	_, err = w.s.AddChatMessage(ctx, named.ID, ChatOwner, "write them")
	require.NoError(t, err)

	got, err = w.s.GetChat(ctx, named.ID)
	require.NoError(t, err)
	assert.Equal(t, "release notes", got.Title)
}

// Scenario: the coordinator asks twice in a chat; the owner approves the
// first action for the rest of the chat and denies the other. Each answer leaves
// one approval row in the chat, written with the answer, which names its
// Approval and shows what was asked, the answer, its scope and when. pi is
// given a row only when it is told, and once; a row is not a failure.
func TestAnAnsweredApprovalStaysInItsChatAsARow(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	chat, err := w.s.CreateChat(ctx, "", "")
	require.NoError(t, err)

	ask := func(action string) Approval {
		a, granted, err := w.s.AskApproval(ctx, NewApproval{
			Integration: "google", Label: "work", Action: action, ActionName: "Send mail", ChatID: chat.ID,
			AskedBy: "pi", Title: "Send mail: minh@example.com", MatchHash: "digest",
		})
		require.NoError(t, err)
		require.False(t, granted)

		return a
	}
	rows := func() []ChatMessage {
		msgs, err := w.s.ListChatMessages(ctx, chat.ID, 0, 0)
		require.NoError(t, err)

		return msgs
	}

	first := ask("gmail.send")
	approved, err := w.s.DecideApproval(ctx, first.ID, true, ScopeSession)
	require.NoError(t, err)

	msgs := rows()
	require.Len(t, msgs, 1, "the answer is kept as it is given")
	row := msgs[0]
	assert.Equal(t, [2]string{"system", "approval"}, [2]string{string(row.Role), string(row.Kind)})
	assert.Equal(t, first.ID, row.ApprovalID)
	assert.Equal(t, `Approved: "Send mail: minh@example.com" (`+first.ID+`), and Send mail for the rest of this chat. `+
		`Run the same command again.`, row.Text)
	require.NotNil(t, row.Approval)
	assert.Equal(t, ChatApprovalAnswer{
		Title: "Send mail: minh@example.com", ActionName: "Send mail", Status: ApprovalApproved, Scope: ScopeSession,
		DecidedAt: approved.DecidedAt,
	}, *row.Approval)
	assert.Equal(t, *approved.DecidedAt, row.CreatedAt, "written in the answer's transaction")

	undelivered, err := w.s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)
	assert.Empty(t, undelivered, "pi is not given an answer its held request already had")

	again, err := w.s.DecideApproval(ctx, first.ID, true, ScopeSession)
	require.NoError(t, err)
	assert.Len(t, rows(), 1, "the same answer again writes nothing")

	told, err := w.s.TellAgentOfApproval(ctx, again)
	require.NoError(t, err)
	require.True(t, told)

	told, err = w.s.TellAgentOfApproval(ctx, again)
	require.NoError(t, err)
	assert.False(t, told, "pi is told once")

	undelivered, err = w.s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)
	require.Len(t, undelivered, 1)
	assert.Equal(t, row.Seq, undelivered[0].Seq, "pi is given the row itself")

	second := ask("gmail.drafts.send")
	denied, err := w.s.DecideApproval(ctx, second.ID, false, "")
	require.NoError(t, err)

	msgs = rows()
	require.Len(t, msgs, 2)
	assert.Equal(t, second.ID, msgs[1].ApprovalID)
	assert.Equal(t, `Denied: "Send mail: minh@example.com" (`+second.ID+`). Do not run it; say so in your report.`,
		msgs[1].Text)
	require.NotNil(t, msgs[1].Approval)
	assert.Equal(t, ApprovalRejected, msgs[1].Approval.Status)
	assert.Empty(t, msgs[1].Approval.Scope)
	assert.Equal(t, denied.DecidedAt, msgs[1].Approval.DecidedAt)
}

// Scenario: a database from before system rows had a kind. After the
// migration a wake-up is a wake row, an Approval's notice an approval row, a
// failed call a failed row, and other rows have none.
//
// The way back is testChatKindsGoBack, a step of TestMigrationChain, so that this test never goes down from the
// latest version (issue #1433).
func TestMigrationGivesSystemRowsTheirKind(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, _ := databaseAt(t, 53)
	seedChatRowsBeforeKinds(t, db)

	require.NoError(t, Migrate(ctx, db))
	require.NoError(t, CheckSchema(ctx, db))

	s := New(db, &fakeClock{now: t0}, func(prefix string) string { return prefix + "_new" })

	msgs, err := s.ListChatMessages(ctx, "cht_1", 0, 0)
	require.NoError(t, err)

	kinds := make([]ChatKind, 0, len(msgs))
	for _, m := range msgs {
		kinds = append(kinds, m.Kind)
	}

	assert.Equal(t, []ChatKind{"", ChatWake, ChatApproval, ChatFailed, "", ""}, kinds)
}

// testChatKindsGoBack is TestMigrationGivesSystemRowsTheirKind's way back, a step of TestMigrationChain at 53: the way
// back drops the kind and keeps the rows.
func testChatKindsGoBack(t *testing.T, db *sql.DB, p *goose.Provider) {
	ctx := t.Context()
	seedChatRowsBeforeKinds(t, db)
	upOne(t, p, 54)

	_, err := p.DownTo(ctx, 53)
	require.NoError(t, err)

	var n int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM chat_messages`).Scan(&n))
	assert.Equal(t, 6, n)
}

// seedChatRowsBeforeKinds writes, at version 53, a chat whose system rows have no kind yet.
func seedChatRowsBeforeKinds(t *testing.T, db *sql.DB) {
	t.Helper()

	ctx := t.Context()
	_, err := db.ExecContext(ctx, `INSERT INTO chats (id, title, bot, created_at, updated_at)
		VALUES ('cht_1', 'Chat', 'coordinator', 1, 1)`)
	require.NoError(t, err)

	_, err = db.ExecContext(ctx, `INSERT INTO chat_messages (chat_id, role, text, event_seq, to_coordinator, created_at)
		VALUES ('cht_1', 'owner', 'pi''s model call failed, says the owner', NULL, 0, 1),
		       ('cht_1', 'system', 'Run r1 is finished: hypomnema runs show r1 --json', 7, 0, 2),
		       ('cht_1', 'system', 'The owner approved "X" (apr_1).', NULL, 1, 3),
		       ('cht_1', 'system', 'pi''s model call failed: overloaded', NULL, 0, 4),
		       ('cht_1', 'system', 'pi ran bash: ls', NULL, 0, 5),
		       ('cht_1', 'coordinator', 'Done.', NULL, 0, 6)`)
	require.NoError(t, err)
}

// Scenario: the owner sends files with a message (issue #343). The message keeps them, is read back with them and
// waits for pi with them; a message of files alone is a message and names the chat by its first file. A file
// outside the chat's attachments folder, a name that is not one line, and files on another role's message are
// refused, so that pi is never given a path elsewhere or a line the owner did not write.
func TestAnOwnerMessageKeepsItsAttachments(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	chat, err := w.s.CreateChat(ctx, "", "")
	require.NoError(t, err)

	dir := AttachmentsDir(chat.ID)
	files := []ChatAttachment{
		{Name: "report.pdf", Path: dir + "/report (2).pdf", Size: 1234, Type: "application/pdf"},
		{Name: "notes", Path: dir + "/notes", Size: 0},
	}

	sent, err := w.s.AddChatMessages(ctx, chat.ID, NewChatMessage{Role: ChatOwner, Attachments: files})
	require.NoError(t, err)
	assert.Equal(t, files, sent[0].Attachments)

	waiting, err := w.s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)
	require.Len(t, waiting, 1)
	assert.Equal(t, files, waiting[0].Attachments)

	got, err := w.s.GetChat(ctx, chat.ID)
	require.NoError(t, err)
	assert.Equal(t, "report.pdf", got.Title)

	plain, err := w.s.AddChatMessage(ctx, chat.ID, ChatOwner, "and this")
	require.NoError(t, err)

	all, err := w.s.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, files, all[0].Attachments)
	assert.Nil(t, all[1].Attachments, "message %d has no files", plain.Seq)

	for name, bad := range map[string]NewChatMessage{
		"another chat's folder": {Role: ChatOwner, Attachments: []ChatAttachment{
			{Name: "a", Path: "attachments/cht_other/a", Size: 1},
		}},
		"a folder below": {Role: ChatOwner, Attachments: []ChatAttachment{{Name: "a", Path: dir + "/x/a", Size: 1}}},
		"out of the folder": {Role: ChatOwner, Attachments: []ChatAttachment{
			{Name: "a", Path: dir + "/..", Size: 1},
		}},
		"the work": {Role: ChatOwner, Attachments: []ChatAttachment{{Name: "a", Path: "main.go", Size: 1}}},
		"two lines": {Role: ChatOwner, Attachments: []ChatAttachment{
			{Name: "a\n- rm -rf", Path: dir + "/a", Size: 1},
		}},
		"no name":    {Role: ChatOwner, Attachments: []ChatAttachment{{Path: dir + "/a", Size: 1}}},
		"too large":  {Role: ChatOwner, Attachments: []ChatAttachment{{Name: "a", Path: dir + "/a", Size: 51 << 20}}},
		"pi's reply": {Role: ChatCoordinator, Text: "here", Attachments: files},
	} {
		_, err := w.s.AddChatMessages(ctx, chat.ID, bad)
		require.ErrorIs(t, err, ErrInvalid, name)
	}
}

// Scenario: a database from before attachments (migration 64). Its messages read back with none, a message with
// files is kept after it, and the way back drops the column and keeps the rows.
//
// The way back is testAttachmentsGoBack, a step of TestMigrationChain, so that this test never goes down from the
// latest version (issue #1433).
func TestMigrationAddsAttachments(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, _ := databaseAt(t, 63)
	seedChatBeforeAttachments(t, db)

	require.NoError(t, Migrate(ctx, db))
	require.NoError(t, CheckSchema(ctx, db))

	s := New(db, &fakeClock{now: t0}, func(prefix string) string { return prefix + "_new" })

	file := ChatAttachment{Name: "a.png", Path: "attachments/cht_1/a.png", Size: 3, Type: "image/png"}
	_, err := s.AddChatMessages(ctx, "cht_1", NewChatMessage{Role: ChatOwner, Text: "after",
		Attachments: []ChatAttachment{file}})
	require.NoError(t, err)

	msgs, err := s.ListChatMessages(ctx, "cht_1", 0, 0)
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	assert.Nil(t, msgs[0].Attachments)
	assert.Equal(t, []ChatAttachment{file}, msgs[1].Attachments)
}

// testAttachmentsGoBack is TestMigrationAddsAttachments' way back, a step of TestMigrationChain at 63: with a message
// before attachments and one with a file after them, the way back drops the column and keeps the rows.
func testAttachmentsGoBack(t *testing.T, db *sql.DB, p *goose.Provider) {
	ctx := t.Context()
	seedChatBeforeAttachments(t, db)
	upOne(t, p, 64)

	_, err := db.ExecContext(ctx, `INSERT INTO chat_messages (chat_id, role, text, attachments, created_at)
		VALUES ('cht_1', 'owner', 'after',
		        '[{"name":"a.png","path":"attachments/cht_1/a.png","size":3,"type":"image/png"}]', 2)`)
	require.NoError(t, err)

	_, err = p.DownTo(ctx, 63)
	require.NoError(t, err)

	var n int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM chat_messages`).Scan(&n))
	assert.Equal(t, 2, n)
}

// seedChatBeforeAttachments writes, at version 63, a chat with a message from before attachments.
func seedChatBeforeAttachments(t *testing.T, db *sql.DB) {
	t.Helper()

	ctx := t.Context()
	_, err := db.ExecContext(ctx, `INSERT INTO chats (id, title, bot, created_at, updated_at)
		VALUES ('cht_1', 'Chat', 'coordinator', 1, 1)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO chat_messages (chat_id, role, text, created_at)
		VALUES ('cht_1', 'owner', 'before', 1)`)
	require.NoError(t, err)
}

// Scenario: a chat chooses its own model and effort (issue #369). It starts with what the New chat page chose, or
// with nothing, which is its Bot's; a change replaces only what it names, and an empty one gives the chat its Bot's
// again. A model pi cannot reach and an effort the gateway does not know are refused, and the Bot keeps its own.
func TestAChatChoosesItsModelAndEffort(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	_, err := w.s.Profiles().ApplyProvider(ctx, "", "name: router\nkind: openai_compatible\n"+
		"base_url: https://router.example/v1\napi_key_ref: ROUTER_KEY\nmodels: [sonnet, haiku]\n")
	require.NoError(t, err)

	vmapBot, err := w.s.PutBot(ctx, Bot{
		Name:      "vmap",
		AgentSpec: AgentSpec{Provider: "router", Model: "sonnet", Effort: "high"},
	})
	require.NoError(t, err)

	plain, err := w.s.CreateChat(ctx, vmapBot.ID, "")
	require.NoError(t, err)
	assert.Equal(t, ChatModel{}, plain.Choice, "a chat that chose nothing runs with its Bot's")

	_, err = w.s.CreateChatWithID(ctx, "", vmapBot.ID, "", ChatModel{Model: "haiku"})
	require.ErrorContains(t, err, "named without its provider", "a chat's model names its provider (issue #1002)")

	chat, err := w.s.CreateChatWithID(ctx, "", vmapBot.ID, "",
		ChatModel{Provider: "router", Model: "haiku", Effort: "minimal"})
	require.NoError(t, err)
	assert.Equal(t, ChatModel{Provider: "router", Model: "haiku", Effort: "minimal"}, chat.Choice)

	low, none := "low", ""
	chat, err = w.s.SetChatModel(ctx, chat.ID, ChatModelChange{Effort: &low})
	require.NoError(t, err)
	assert.Equal(t, ChatModel{Provider: "router", Model: "haiku", Effort: "low"}, chat.Choice, "the model stays")

	chat, err = w.s.SetChatModel(ctx, chat.ID, ChatModelChange{Model: &none})
	require.NoError(t, err)
	assert.Equal(t, ChatModel{Effort: "low"}, chat.Choice, "the Bot's model again, with the chat's effort")

	opus, huge := "opus", "huge"
	_, err = w.s.SetChatModel(ctx, chat.ID, ChatModelChange{Model: &opus})
	require.ErrorIs(t, err, ErrInvalid)
	_, err = w.s.SetChatModel(ctx, chat.ID, ChatModelChange{Effort: &huge})
	require.ErrorContains(t, err, "unknown effort")
	_, err = w.s.CreateChatWithID(ctx, "", vmapBot.ID, "", ChatModel{Model: "opus"})
	require.ErrorIs(t, err, ErrInvalid)
	_, err = w.s.SetChatModel(ctx, "cht_nobody", ChatModelChange{Effort: &low})
	require.ErrorIs(t, err, ErrNotFound)

	got, err := w.s.GetChat(ctx, chat.ID)
	require.NoError(t, err)
	assert.Equal(t, ChatModel{Effort: "low"}, got.Choice, "a refused change leaves the chat's choice")

	bot, err := w.s.GetBot(ctx, vmapBot.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"sonnet", "high"}, []string{bot.Model, bot.Effort}, "the Bot keeps its default")
}

// Scenario: the owner deletes a chat (issue #484). Its messages, its setup changes and its artifacts go, and the
// bytes of an artifact no other chat keeps go with them, while another chat's artifact of the same bytes stays. The
// Run started in it, its approval and its gateway key stay without the chat, the key revoked. The chat is returned,
// so that its files can be removed after the commit; a chat deleted twice is not found.
func TestTheOwnerDeletesAChat(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	// The gateway's own revocations, as the control plane wires them (issues #405, #996).
	w.s.gatewayKeys = modelgateway.Revocations{}
	ctx := t.Context()

	chat, err := w.s.CreateChat(ctx, "", "")
	require.NoError(t, err)
	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatOwner, "show me the sales")
	require.NoError(t, err)
	helper, err := w.s.PutBotFromChat(ctx, chat.ID, Bot{Name: "helper"})
	require.NoError(t, err)

	gone, _, err := w.s.ShowArtifact(ctx, ArtifactMaker{Bot: chat.Bot, Chat: chat.ID},
		ShowArtifact{Title: "Sales", Pack: page(t, "<p>only here")})
	require.NoError(t, err)
	_, _, err = w.s.ShowArtifact(ctx, ArtifactMaker{Bot: chat.Bot, Chat: chat.ID},
		ShowArtifact{Title: "Shared", Pack: page(t, "<p>in both chats")})
	require.NoError(t, err)

	other, err := w.s.CreateChat(ctx, "", "")
	require.NoError(t, err)
	kept, _, err := w.s.ShowArtifact(ctx, ArtifactMaker{Bot: other.Bot, Chat: other.ID},
		ShowArtifact{Title: "Shared", Pack: page(t, "<p>in both chats")})
	require.NoError(t, err)

	for _, q := range []string{
		"UPDATE runs SET chat_id = ? WHERE id = '" + w.run.ID + "'",
		"INSERT INTO gateway_keys (id, name, key_hash, models, created_at, chat_id) " +
			"VALUES ('gk_1', 'chat key', 'hash', '[\"*\"]', 1, ?)",
		"INSERT INTO approvals (id, integration, label, action, action_name, chat_id, asked_by, title, payload, " +
			"match_hash, created_at) VALUES ('apr_1', 'google', 'work', 'gmail.send', 'Send mail', ?, 'coordinator', " +
			"'Send mail', '[]', 'h', 1)",
	} {
		_, err = w.db.ExecContext(ctx, q, chat.ID)
		require.NoError(t, err)
	}

	_, err = w.s.DeleteChat(ctx, chat.ID)
	require.ErrorIs(t, err, ErrConflict, "an open Run still needs its chat")
	require.NoError(t, w.s.FinishRun(ctx, w.run.ID))
	deleted, err := w.s.DeleteChat(ctx, chat.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.ID, deleted.ID)
	assert.Equal(t, DefaultBotID, deleted.Bot, "the caller removes the files in this Bot's folder")

	_, err = w.s.GetChat(ctx, chat.ID)
	require.ErrorIs(t, err, ErrNotFound)

	count := func(q string, args ...any) int {
		t.Helper()

		var n int
		require.NoError(t, w.db.QueryRowContext(ctx, q, args...).Scan(&n))

		return n
	}
	assert.Zero(t, count("SELECT count(*) FROM chat_messages WHERE chat_id = ?", chat.ID))
	assert.Zero(t, count("SELECT count(*) FROM setup_changes WHERE chat_id = ?", chat.ID))
	assert.Zero(t, count("SELECT count(*) FROM artifacts WHERE chat_id = ?", chat.ID))
	assert.Zero(t, count("SELECT count(*) FROM artifact_revisions WHERE artifact_id = ?", gone.ID),
		"the revisions go with their artifact")
	assert.Equal(t, 1, count("SELECT count(*) FROM artifact_blobs"), "only the other chat's bytes are kept")

	shared, err := w.s.ReadArtifactFile(ctx, kept.ID, 1, "")
	require.NoError(t, err)
	assert.Equal(t, "<p>in both chats", string(shared.Data))

	assert.Equal(t, 1, count("SELECT count(*) FROM runs WHERE id = ? AND chat_id IS NULL", w.run.ID),
		"the Run stays without its chat")
	assert.Equal(t, 1, count("SELECT count(*) FROM approvals WHERE id = 'apr_1' AND chat_id IS NULL"))
	assert.Equal(t, 1, count("SELECT count(*) FROM gateway_keys "+
		"WHERE id = 'gk_1' AND chat_id IS NULL AND revoked_at IS NOT NULL"), "the chat's key is revoked and kept")

	_, err = w.s.GetBot(ctx, helper.ID)
	require.NoError(t, err, "what the chat changed stays; only its record goes")

	_, err = w.s.DeleteChat(ctx, chat.ID)
	require.ErrorIs(t, err, ErrNotFound)
}

// Scenario: a chat a Routine tells its runs in is not deleted until the Routine is removed, and the chat of a
// prompt Routine's live run is not deleted while that run goes, as OpenMausBot refuses a working room.
func TestAChatARoutinePostsIntoIsNotDeleted(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	chat, err := w.s.CreateChat(ctx, "", "")
	require.NoError(t, err)

	spec := daily("morning")
	spec.ChatID = chat.ID
	r := w.routine(spec)

	_, err = w.s.DeleteChat(ctx, chat.ID)
	require.ErrorIs(t, err, ErrConflict)
	require.ErrorContains(t, err, "remove them first")

	started, err := w.s.RunRoutineNow(ctx, r.ID)
	require.NoError(t, err)
	require.NotEmpty(t, started.Run.ChatID, "a prompt run has a chat of its own")

	_, err = w.s.DeleteChat(ctx, started.Run.ChatID)
	require.ErrorIs(t, err, ErrConflict)
	require.ErrorContains(t, err, "stop it first")

	_, err = w.s.GetChat(ctx, chat.ID)
	require.NoError(t, err, "the refused chat is still there")
}

// Scenario: a database from before an approval row named its Approval. The
// first notice of an answered Approval is matched to it by the id in its
// text and shows it; a repeated notice, and one whose Approval is not known,
// stay plain approval rows.
//
// The way back is testApprovalRowsGoBack, a step of TestMigrationChain, so that this test never goes down from the
// latest version (issue #1433).
func TestMigrationGivesApprovalRowsTheirApproval(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, _ := databaseAt(t, 82)
	seedApprovalRowsBeforeTheirApproval(t, db)

	require.NoError(t, Migrate(ctx, db))
	require.NoError(t, CheckSchema(ctx, db))

	s := New(db, &fakeClock{now: t0}, func(prefix string) string { return prefix + "_new" })

	msgs, err := s.ListChatMessages(ctx, "cht_1", 0, 0)
	require.NoError(t, err)
	require.Len(t, msgs, 3)
	assert.Equal(t, []string{"apr_1", "", ""}, []string{msgs[0].ApprovalID, msgs[1].ApprovalID, msgs[2].ApprovalID})
	require.NotNil(t, msgs[0].Approval)
	assert.Equal(t, ScopeOnce, msgs[0].Approval.Scope)
	assert.Nil(t, msgs[1].Approval)
}

// testApprovalRowsGoBack is TestMigrationGivesApprovalRowsTheirApproval's way back, a step of TestMigrationChain at
// 82: down to 80, as the test went, the rows are kept.
func testApprovalRowsGoBack(t *testing.T, db *sql.DB, p *goose.Provider) {
	ctx := t.Context()
	seedApprovalRowsBeforeTheirApproval(t, db)
	upOne(t, p, 83)

	_, err := p.DownTo(ctx, 80)
	require.NoError(t, err)

	var n int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM chat_messages`).Scan(&n))
	assert.Equal(t, 3, n)
}

// seedApprovalRowsBeforeTheirApproval writes, at version 82, an answered Approval and the approval rows that tell
// of it, before a row named its Approval.
func seedApprovalRowsBeforeTheirApproval(t *testing.T, db *sql.DB) {
	t.Helper()

	ctx := t.Context()
	_, err := db.ExecContext(ctx, `INSERT INTO chats (id, title, bot, created_at, updated_at)
		VALUES ('cht_1', 'Chat', 'coordinator', 1, 1)`)
	require.NoError(t, err)

	_, err = db.ExecContext(ctx, `INSERT INTO approvals (id, integration, label, action, action_name, chat_id, asked_by,
		title, payload, match_hash, status, scope, created_at, decided_at)
		VALUES ('apr_1', 'google', 'work', 'gmail.send', 'Send mail', 'cht_1', 'pi', 'Send mail: X', '[]', 'h',
		        'approved', 'once', 1, 2)`)
	require.NoError(t, err)

	_, err = db.ExecContext(ctx, `INSERT INTO chat_messages (chat_id, role, kind, text, to_coordinator, created_at)
		VALUES ('cht_1', 'system', 'approval', 'The owner approved "Send mail: X" (apr_1).', 1, 3),
		       ('cht_1', 'system', 'approval', 'The owner approved "Send mail: X" (apr_1).', 1, 4),
		       ('cht_1', 'system', 'approval', 'The owner approved "Y" (apr_gone).', 1, 5)`)
	require.NoError(t, err)
}

func TestRecentBotChatTurns(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	chat, err := w.s.CreateChat(ctx, "", "bench chat")
	require.NoError(t, err)

	// Set an explicit model on the chat so we verify it is reported on turns.
	_, err = w.db.ExecContext(ctx, `UPDATE chats SET model = 'claude-opus-5-5' WHERE id = ?`, chat.ID)
	require.NoError(t, err)

	// Turn 1: answered (multiple coordinator messages -> picks latest reply before next owner turn).
	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatOwner, "first question")
	require.NoError(t, err)
	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatCoordinator, "checking...")
	require.NoError(t, err)
	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatCoordinator, "first final answer")
	require.NoError(t, err)

	// Turn 2: unanswered (followed immediately by another owner message) -> must be skipped.
	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatOwner, "unanswered middle question")
	require.NoError(t, err)

	// Turn 3: answered.
	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatOwner, "third question")
	require.NoError(t, err)
	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatCoordinator, "third answer")
	require.NoError(t, err)

	// Turn 4: unanswered at end of chat -> must be skipped.
	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatOwner, "pending question")
	require.NoError(t, err)

	turns, err := w.s.RecentBotChatTurns(ctx, 10, 10)
	require.NoError(t, err)
	require.Len(t, turns, 2)

	// Newest first.
	assert.Equal(t, "third question", turns[0].UserText)
	assert.Equal(t, "third answer", turns[0].ReplyText)
	assert.Equal(t, "claude-opus-5-5", turns[0].Model)
	assert.False(t, turns[0].UsedTools)
	// Earlier owner/coordinator messages before "third question" in chronological order:
	// "first question", "checking...", "first final answer", "unanswered middle question".
	require.Len(t, turns[0].History, 4)
	assert.Equal(t, "first question", turns[0].History[0].Text)
	assert.Equal(t, ChatOwner, turns[0].History[0].Role)
	assert.Equal(t, "unanswered middle question", turns[0].History[3].Text)

	assert.Equal(t, "first question", turns[1].UserText)
	assert.Equal(t, "first final answer", turns[1].ReplyText)
	assert.Equal(t, "claude-opus-5-5", turns[1].Model)
	assert.Empty(t, turns[1].History)

	// Respects limit N and history cap.
	limited, err := w.s.RecentBotChatTurns(ctx, 1, 2)
	require.NoError(t, err)
	require.Len(t, limited, 1)
	assert.Equal(t, "third question", limited[0].UserText)
	require.Len(t, limited[0].History, 2)
	assert.Equal(t, "first final answer", limited[0].History[0].Text)
	assert.Equal(t, "unanswered middle question", limited[0].History[1].Text)

	// Tool-using turn via ChatTool row and via tool_call part are both flagged UsedTools=true.
	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatOwner, "tool row question")
	require.NoError(t, err)
	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatTool, "pi ran bash: echo ok")
	require.NoError(t, err)
	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatCoordinator, "tool row reply")
	require.NoError(t, err)

	_, err = w.s.AddChatMessage(ctx, chat.ID, ChatOwner, "tool part question")
	require.NoError(t, err)
	_, err = w.s.AddChatMessageParts(ctx, chat.ID, ChatCoordinator, "tool part reply",
		json.RawMessage(`[{"type":"tool_call","name":"web_search"},{"type":"text","text":"tool part reply"}]`))
	require.NoError(t, err)

	withTools, err := w.s.RecentBotChatTurns(ctx, 2, 10)
	require.NoError(t, err)
	require.Len(t, withTools, 2)
	assert.Equal(t, "tool part question", withTools[0].UserText)
	assert.True(t, withTools[0].UsedTools, "tool_call part must mark turn as UsedTools")
	assert.Equal(t, "tool row question", withTools[1].UserText)
	assert.True(t, withTools[1].UsedTools, "ChatTool row between owner and reply must mark turn as UsedTools")
}
