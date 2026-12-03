package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A turn's mark (issue #716): set when it starts, kept with its attempts when it is continued, and gone when it
// settles or is ended with a line. The continuing line goes to pi; the ending line does not.
func TestACutTurnIsMarkedContinuedAndEnded(t *testing.T) {
	t.Parallel()

	s, _, clock := newTestService(t)
	ctx := t.Context()

	chat, err := s.CreateChat(ctx, "", "")
	require.NoError(t, err)

	require.NoError(t, s.MarkChatTurn(ctx, chat.ID, "pi-1"))

	clock.now = t0.Add(3 * time.Minute)

	cut, err := s.CutTurns(ctx)
	require.NoError(t, err)
	assert.Equal(t, []CutTurn{{ChatID: chat.ID, Age: 3 * time.Minute}}, cut)

	require.NoError(t, s.ContinueCutTurn(ctx, chat.ID))

	cut, err = s.CutTurns(ctx)
	require.NoError(t, err)
	assert.Equal(t, []CutTurn{{ChatID: chat.ID, Attempts: 1}}, cut, "the mark starts again, one attempt more")

	undelivered, err := s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)
	require.Len(t, undelivered, 1)
	assert.Equal(t, ContinuedText, undelivered[0].Text)
	assert.Equal(t, ChatSystem, undelivered[0].Role)
	assert.Equal(t, ChatContinued, undelivered[0].Kind)

	// The turn that continues it starts: the attempts stay until it settles.
	require.NoError(t, s.MarkChatTurn(ctx, chat.ID, "pi-1"))

	cut, err = s.CutTurns(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, cut[0].Attempts)

	require.NoError(t, s.EndCutTurn(ctx, chat.ID))

	cut, err = s.CutTurns(ctx)
	require.NoError(t, err)
	assert.Empty(t, cut)

	msgs, err := s.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	assert.Equal(t, CutText, msgs[1].Text)
	assert.Equal(t, ChatCut, msgs[1].Kind)

	undelivered, err = s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)
	assert.Empty(t, undelivered, "the line that ends the turn is not for pi, nor the one that pi never had")

	require.NoError(t, s.MarkChatTurn(ctx, chat.ID, "pi-1"))

	cut, err = s.CutTurns(ctx)
	require.NoError(t, err)
	assert.Equal(t, []CutTurn{{ChatID: chat.ID}}, cut, "a turn after an ended one starts with no attempts")

	require.NoError(t, s.SettleChatTurn(ctx, chat.ID, "pi-1"))

	cut, err = s.CutTurns(ctx)
	require.NoError(t, err)
	assert.Empty(t, cut)
}

// The restart-loop guard's chain (Hermes's gateway/restart_loop_guard.py): starts chain while each gap is within
// the bound; a wider gap ends the chain and the starts before it are forgotten.
func TestRestartBootsChainWhileTheGapsAreShort(t *testing.T) {
	t.Parallel()

	s, db, clock := newTestService(t)
	ctx := t.Context()
	gap := 5 * time.Minute

	for i, step := range []struct {
		after time.Duration
		want  int
	}{
		{0, 1},
		{4 * time.Minute, 2},
		{5 * time.Minute, 3},
		{6 * time.Minute, 1},
		{time.Minute, 2},
	} {
		clock.now = clock.now.Add(step.after)

		n, err := s.RecordRestartBoot(ctx, gap)
		require.NoError(t, err)
		assert.Equal(t, step.want, n, "start %d", i)
	}

	var kept int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM restart_boots").Scan(&kept))
	assert.Equal(t, 2, kept, "only the chain is kept")
}

func TestARestartChainKeepsTheNewestStarts(t *testing.T) {
	t.Parallel()

	s, db, clock := newTestService(t)
	ctx := t.Context()

	for range maxRestartBoots + 5 {
		clock.now = clock.now.Add(time.Second)

		_, err := s.RecordRestartBoot(ctx, time.Minute)
		require.NoError(t, err)
	}

	var kept int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM restart_boots").Scan(&kept))
	assert.Equal(t, maxRestartBoots, kept)
}

func TestABootAfterNowIsInTheChain(t *testing.T) {
	t.Parallel()

	s, _, clock := newTestService(t)
	ctx := t.Context()
	gap := 5 * time.Minute

	boot := func(after time.Duration) int {
		t.Helper()

		clock.now = clock.now.Add(after)

		n, err := s.RecordRestartBoot(ctx, gap)
		require.NoError(t, err)

		return n
	}

	assert.Equal(t, 1, boot(10*time.Minute), "a first start")

	// The clock went back six minutes: the start recorded then is after now,
	// which is adjacent to the next start rather than a gap of its own.
	assert.Equal(t, 2, boot(-6*time.Minute), "the clock went back")

	assert.Equal(t, 3, boot(3*time.Minute),
		"back before now: the start 6 minutes ahead of it is no break, so the one before stays in the chain")
}

// Review of #725, finding 1: a line that woke pi to continue a turn, left undelivered by a start that stopped, goes
// to pi no more once a later start continues the turn again (with its own line), ends it, or holds every cut turn.
func TestALineToContinueThatPiNeverHadIsVoided(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)
	ctx := t.Context()

	chat, err := s.CreateChat(ctx, "", "")
	require.NoError(t, err)

	require.NoError(t, s.ContinueCutTurn(ctx, chat.ID))
	require.NoError(t, s.ContinueCutTurn(ctx, chat.ID))

	undelivered, err := s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)
	assert.Len(t, undelivered, 1, "one line for pi, the newest")

	require.NoError(t, s.HoldCutTurns(ctx))

	undelivered, err = s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)
	assert.Empty(t, undelivered)

	cut, err := s.CutTurns(ctx)
	require.NoError(t, err)
	assert.Equal(t, []CutTurn{{ChatID: chat.ID, Attempts: 2}}, cut, "holding keeps the mark")
}

// Review of #725, finding 3: a pi clears only the mark of its own turn (Hermes's compare-and-swap clear).
func TestASettleClearsOnlyItsOwnTurnsMark(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)
	ctx := t.Context()

	chat, err := s.CreateChat(ctx, "", "")
	require.NoError(t, err)

	require.NoError(t, s.MarkChatTurn(ctx, chat.ID, "old"))
	require.NoError(t, s.MarkChatTurn(ctx, chat.ID, "new"))
	require.NoError(t, s.SettleChatTurn(ctx, chat.ID, "old"))

	cut, err := s.CutTurns(ctx)
	require.NoError(t, err)
	assert.Len(t, cut, 1, "the newer turn keeps its mark")

	require.NoError(t, s.SettleChatTurn(ctx, chat.ID, "new"))

	cut, err = s.CutTurns(ctx)
	require.NoError(t, err)
	assert.Empty(t, cut)
}

// Review of #725, finding 2: the line that wakes pi to continue a cut turn is no input of its own: a turn that was
// the owner's stays his, and one that was not stays not his (issue #468).
func TestAContinuedTurnIsWhoseTheCutTurnWas(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)
	ctx := t.Context()

	chat, err := s.CreateChat(ctx, "", "")
	require.NoError(t, err)

	_, err = s.AddChatMessage(ctx, chat.ID, ChatOwner, "search Lark for the contract")
	require.NoError(t, err)
	require.NoError(t, s.ContinueCutTurn(ctx, chat.ID))
	givenToPi(t.Context(), t, s, chat.ID)

	mine, err := s.OwnerTurn(ctx, chat.ID)
	require.NoError(t, err)
	assert.True(t, mine, "the owner's cut turn goes on as his")

	_, err = s.AddChatMessages(ctx, chat.ID, NewChatMessage{
		Role: ChatOwner, Text: "and from me", Sender: &ChatSender{ID: "ou_linh", Name: "Linh"},
	})
	require.NoError(t, err)
	require.NoError(t, s.ContinueCutTurn(ctx, chat.ID))
	givenToPi(t.Context(), t, s, chat.ID)

	mine, err = s.OwnerTurn(ctx, chat.ID)
	require.NoError(t, err)
	assert.False(t, mine, "a turn of someone else's goes on as theirs")
}
