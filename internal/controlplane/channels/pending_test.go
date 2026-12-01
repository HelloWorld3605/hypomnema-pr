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
	assert.Equal(t, []string{"owner: fix the login page", "owner: /menu export"}, w.texts(dm))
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
