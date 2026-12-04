package channels_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

// Scenario: the control plane stops after it took three messages and before
// any was written into its chat (issue #1171): the owner's direct message, his
// question in a group he switched on and his press of the bot's menu. Lark,
// told each was had, delivers each again while it waits, which takes nothing
// twice. At the next start each is written into its chat once and answered
// once, and nobody was told anything in between.
func TestMessagesTakenBeforeAStopReachTheirChatsAtTheNextStart(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.lark.groups = []channels.Group{{ChatID: team, Name: "Maps team"}}
	w.setUp(channelstore.ChannelOwner)

	require.Eventually(t, func() bool { return len(w.groups()) == 1 }, eventual, tick)
	_, err := w.svc.SetGroup(t.Context(), main, team, true)
	require.NoError(t, err)

	writes := make(chan struct{}, 8)
	w.asks.beforeWrite(func(ctx context.Context) error {
		writes <- struct{}{}
		<-ctx.Done()

		return ctx.Err()
	})

	press := channels.MenuPress{Operator: ownerID, Key: "export", At: "1700000000", Org: org}
	question := inGroup("om_2", ownerID, "@_user_1 what is new?", mentionOfBot)

	w.lark.say(direct("om_1", ownerDM, ownerID, "fix the login page"))
	waitWrites(t, writes, 1)
	w.lark.say(question)
	waitWrites(t, writes, 1)
	w.lark.pressedMenu(press)
	waitWrites(t, writes, 1)

	w.lark.say(direct("om_1", ownerDM, ownerID, "fix the login page"))
	w.lark.say(question)
	w.lark.pressedMenu(press)

	w.stop()
	w.asks.beforeWrite(nil)
	assert.Empty(t, writes, "a message Lark delivered again while it was pending was not taken again")

	w.start()
	w.run(main)

	dm, group := w.chatOf(ownerDM), w.chatOf(team)
	require.Eventually(t, func() bool { return len(w.texts(dm)) == 2 && len(w.texts(group)) == 1 }, eventual, tick)
	assert.ElementsMatch(t, []string{"owner: fix the login page", "owner: /menu export"}, w.texts(dm))
	assert.Equal(t, []string{"owner: [" + ownerID + "]: what is new?"}, w.texts(group))

	w.answer(dm, "I gave it to a worker.")
	w.answer(group, "The map tiles.")
	require.Eventually(t, func() bool {
		return assert.ElementsMatch(&assert.CollectT{},
			[]string{ownerDM + ": I gave it to a worker.", team + ": The map tiles."}, w.lark.sent())
	}, eventual, tick, "each is answered once, with one card")

	w.lark.say(direct("om_1", ownerDM, ownerID, "fix the login page"))
	w.lark.say(question)
	w.lark.pressedMenu(press)
	w.quiet(0, 2)
	assert.Len(t, w.texts(dm), 3, "a message done is not taken again")
	assert.Len(t, w.texts(group), 2)
}

// Scenario: writing the owner's message into his chat fails twice, then
// works: the message is tried again a second and then two seconds later,
// reaches his chat once, and he is told nothing. A message whose write keeps
// failing is tried eight times, the waits doubling, and then he is told once
// that it could not be taken; Lark delivering it again takes nothing.
func TestAMessageThatCannotBeWrittenIsTriedAgainThenTheOwnerIsTold(t *testing.T) {
	t.Parallel()

	synctest.Test(t, aMessageThatCannotBeWrittenIsTriedAgain)
}

func aMessageThatCannotBeWrittenIsTriedAgain(t *testing.T) {
	w := newWorld(t)
	w.setUp(channelstore.ChannelOwner)

	var (
		mu       sync.Mutex
		attempts []time.Time
		failing  = 2
	)

	w.asks.beforeWrite(func(context.Context) error {
		mu.Lock()
		defer mu.Unlock()

		attempts = append(attempts, time.Now())
		if failing != 0 {
			failing--

			return errors.New("database is locked")
		}

		return nil
	})

	tried := func() []time.Time {
		mu.Lock()
		defer mu.Unlock()

		return append([]time.Time(nil), attempts...)
	}

	w.lark.say(direct("om_1", ownerDM, ownerID, "fix the login page"))
	time.Sleep(time.Minute)
	synctest.Wait()

	chat := w.chatOf(ownerDM)
	assert.Equal(t, []string{"owner: fix the login page"}, w.texts(chat))
	assert.Empty(t, w.lark.noticed())

	first := tried()
	require.Len(t, first, 3)
	assert.Equal(t, []time.Duration{time.Second, 2 * time.Second},
		[]time.Duration{first[1].Sub(first[0]), first[2].Sub(first[1])})

	mu.Lock()
	failing = -1
	mu.Unlock()

	w.lark.say(direct("om_2", ownerDM, ownerID, "and the sign-up page"))
	time.Sleep(time.Hour)
	synctest.Wait()

	assert.Len(t, tried(), 3+8, "eight attempts")
	assert.Equal(t, []string{ownerDM + ": This message could not be taken. Try again."}, w.lark.noticed())
	assert.Equal(t, []string{"owner: fix the login page"}, w.texts(chat))

	w.lark.say(direct("om_2", ownerDM, ownerID, "and the sign-up page"))
	time.Sleep(time.Hour)
	synctest.Wait()

	assert.Len(t, tried(), 3+8, "a message given up on is not taken again")
	assert.Len(t, w.lark.noticed(), 1)
}

// waitWrites waits for n writes of a person's message into a chat to begin.
func waitWrites(t *testing.T, writes <-chan struct{}, n int) {
	t.Helper()

	for range n {
		select {
		case <-writes:
		case <-time.After(eventual):
			t.Fatal("a message was not written into its chat")
		}
	}
}

// Scenario (review of #1645): the owner answers a question by replying to its
// card while a mark of a message as done, made apart from the answer, would
// fail, as when the control plane stops right after the answer. The answer
// marks his reply done in its own write, so no such mark is made, and the next
// start has nothing to handle again: the answer is recorded once, he is told
// once that it was taken, and his reply never reaches a chat or the Bot,
// though the card, closed by then, no longer catches it as an answer.
func TestACardsAnswerIsNotHandledAgainAfterAStop(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.setUp(channelstore.ChannelOwner)

	w.asks.ask(orchestration.Question{ID: "q_1", Text: "What should the page be called?"})
	require.Eventually(t, func() bool {
		if _, ok := w.lark.askedCard("ask-1"); !ok {
			return false
		}
		_, err := w.orch.Channels().QuestionCardByMessage(t.Context(), main, "om_ask-1")

		return err == nil
	}, eventual, tick)

	w.asks.failFinishing(1)

	reply := direct("om_r1", ownerDM, ownerID, "Sign in")
	reply.ReplyTo = "om_ask-1"
	w.lark.say(reply)

	require.Eventually(t, func() bool {
		c, _ := w.lark.askedCard("ask-1")

		return c.Note == "Answered by the owner: Sign in"
	}, eventual, tick, "the card is closed")

	w.restart()

	assert.Equal(t, 1, w.asks.answered("q_1"), "the answer is recorded once")
	assert.Empty(t, w.larkChats(), "the reply reaches no chat and no Bot")
	assert.Equal(t, []string{ownerDM + ": Answered."}, w.lark.noticed())
	assert.Equal(t, 1, w.asks.finishFailing(), "the reply was marked done by the answer, never apart from it")
}

// Scenario (review of #1645): the owner's /new starts his chat over, and the
// mark of it as done fails, as when the control plane stops right after. The
// new start and the mark are one write, so the next start does not start his
// chat over again: it is the chat /new made, and he is told once.
func TestNewIsNotHandledAgainAfterAStop(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.setUp(channelstore.ChannelOwner)

	w.lark.say(direct("om_1", ownerDM, ownerID, "fix the login page"))
	first := w.chatOf(ownerDM)

	w.asks.failFinishing(1)
	w.lark.say(direct("om_2", ownerDM, ownerID, "/new"))

	var started string

	require.Eventually(t, func() bool {
		started = w.chatOf(ownerDM)

		return started != first
	}, eventual, tick, "/new starts a new chat")

	w.restart()

	assert.Equal(t, started, w.chatOf(ownerDM), "the chat is not started over a second time")
	assert.Equal(t, []string{ownerDM + ": A new conversation has started."}, w.lark.noticed())
}

// Scenario (review of #1645): the owner's /stop stops the turn pi works on,
// and the mark of it as done fails once. The /stop is done before pi is told
// to stop, so it is tried again and stops the turn once; a turn pi starts
// after it, and a restart, are not stopped by it again.
func TestStopIsNotHandledAgainAfterAStop(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.setUp(channelstore.ChannelOwner)

	w.lark.say(direct("om_1", ownerDM, ownerID, "fix the login page"))
	chat := w.chatOf(ownerDM)
	w.pi.works(chat, true)

	w.asks.failFinishing(1)
	w.lark.say(direct("om_2", ownerDM, ownerID, "/stop"))

	require.Eventually(t, func() bool { return len(w.pi.stopped()) == 1 }, eventual, tick)
	require.Eventually(t, func() bool {
		pending, err := w.orch.Channels().PendingChannelMessages(t.Context(), main)

		return err == nil && len(pending) == 0
	}, eventual, tick, "the /stop is done once pi was told to stop")

	w.pi.works(chat, true)
	w.restart()

	assert.Equal(t, []string{chat}, w.pi.stopped(), "the turn after it is not stopped")
	assert.Equal(t, []string{ownerDM + ": Stopped."}, w.lark.noticed())
}

// Scenario (issue #1745): a mention in an unlisted group adds the group to the
// roster, and a separate mark of that message as done would fail, as when the
// control plane stops right after or a resync runs concurrently. The group
// write marks the message done in the same transaction, so no separate mark is
// made, and the next start's drain cannot replay the message to re-add a group
// that the resync removed.
func TestUnlistedGroupMentionIsNotReplayedAfterResync(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.lark.groups = []channels.Group{{ChatID: team, Name: "Maps team"}}
	w.setUp(channelstore.ChannelOwner)
	w.waitGroups(t, team+" (Maps team): off")

	w.asks.failFinishing(1)
	w.lark.say(channels.Message{
		ID: "om_1", ChatID: "oc_unlisted", Text: "@_user_1 hi", IsText: true, Sender: ownerID, FromPerson: true,
		SenderOrg: org, Org: org, Mentions: []channels.Mention{mentionOfBot},
	})
	w.waitGroups(t, team+" (Maps team): off", "oc_unlisted (): off")

	pending, err := w.orch.Channels().PendingChannelMessages(t.Context(), main)
	require.NoError(t, err)
	assert.Empty(t, pending, "the message was marked done in the write that added the group")
	assert.Equal(t, 1, w.asks.finishFailing(), "the message was marked done with the group, never apart from it")

	w.clock.pass(time.Minute)
	w.restart()

	w.waitGroups(t, team+" (Maps team): off")
}

// restart is the control plane stopping and starting again, and nothing more
// reaching Lark or a chat for a little while.
func (w *world) restart() {
	w.t.Helper()

	w.stop()
	w.start()
	w.run(main)

	chats := len(w.larkChats())
	time.Sleep(500 * time.Millisecond)
	assert.Len(w.t, w.larkChats(), chats, "no chat is started after the restart")
}
