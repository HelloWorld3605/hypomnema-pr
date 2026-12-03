package orchestration

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenarios of review round 3 of PR #1782: whose turn it is goes by every input of the chat, however many came
// after the one that decides it, and every delivery is stamped above the one before.

// ownerMessages writes n owner messages in a chat and returns their seqs.
func ownerMessages(t *testing.T, s *Service, chatID string, n int) []int64 {
	t.Helper()

	seqs := make([]int64, 0, n)

	for i := range n {
		m, err := s.AddChatMessage(t.Context(), chatID, ChatOwner, fmt.Sprintf("and item %d", i))
		require.NoError(t, err)

		seqs = append(seqs, m.Seq)
	}

	return seqs
}

// Scenario: pi runs the owner's turn; the alerting layer wakes the Bot; the owner then steers more messages into the
// running turn than any fixed window of recent rows holds. The wake-up is still waiting for pi: the turn is not his.
func TestReviewAWaitingWakeUpEndsHisTurnUnderManySteers(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)
	ctx := t.Context()

	first, err := s.AddChatMessage(ctx, mainChatForTest(t, s), ChatOwner, "read my unread mail")
	require.NoError(t, err)
	chat := first.ChatID
	require.NoError(t, s.MarkDeliveredSeqs(ctx, chat, []int64{first.Seq}))

	_, err = s.WakeMainChat(ctx, DefaultBotID, "A new finding fired in the alerting layer.")
	require.NoError(t, err)

	require.NoError(t, s.MarkDeliveredSeqs(ctx, chat, ownerMessages(t, s, chat, 25)))

	mine, err := s.OwnerTurn(ctx, chat)
	require.NoError(t, err)
	assert.False(t, mine, "the wake-up not yet given ends his turn at once")
}

// Scenario: the owner's message is given to pi; the clock steps back; the alerting layer wakes the Bot and the owner
// writes more than any fixed window of recent rows holds, none given yet. pi is given the wake-up alone: its stamp is
// above his message's, so the turn is the wake-up's, not his.
func TestReviewADeliveryIsStampedAboveTheLastOne(t *testing.T) {
	t.Parallel()

	s, _, clock := newTestService(t)
	ctx := t.Context()

	first, err := s.AddChatMessage(ctx, mainChatForTest(t, s), ChatOwner, "read my unread mail")
	require.NoError(t, err)
	chat := first.ChatID
	require.NoError(t, s.MarkDeliveredSeqs(ctx, chat, []int64{first.Seq}))

	clock.now = clock.now.Add(-time.Hour)

	_, err = s.WakeMainChat(ctx, DefaultBotID, "A new finding fired in the alerting layer.")
	require.NoError(t, err)

	waiting, err := s.Undelivered(ctx, chat)
	require.NoError(t, err)
	require.Len(t, waiting, 1)
	wake := waiting[0]

	ownerMessages(t, s, chat, 25)
	require.NoError(t, s.MarkDeliveredSeqs(ctx, chat, []int64{wake.Seq}))

	all, err := s.ListChatMessages(ctx, chat, 0, 0)
	require.NoError(t, err)

	stamps := map[int64]time.Time{}

	for _, m := range all {
		if m.DeliveredAt != nil {
			stamps[m.Seq] = *m.DeliveredAt
		}
	}

	require.Contains(t, stamps, first.Seq)
	require.Contains(t, stamps, wake.Seq)
	assert.True(t, stamps[wake.Seq].After(stamps[first.Seq]), "the later delivery has the higher stamp: %v, %v",
		stamps[first.Seq], stamps[wake.Seq])
}

// mainChatForTest is the main Bot's main chat, made for the test.
func mainChatForTest(t *testing.T, s *Service) string {
	t.Helper()

	chat, _, err := s.OpenMainChat(t.Context(), DefaultBotID, "", "", ChatModel{})
	require.NoError(t, err)

	return chat.ID
}
