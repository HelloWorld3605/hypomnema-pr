package alerting

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeMainChats struct {
	mainChat string
	chatErr  error
	tellErr  error
	lines    []string
}

func (f *fakeMainChats) MainChat(_ context.Context, _ string) (string, error) {
	return f.mainChat, f.chatErr
}

func (f *fakeMainChats) TellChat(_ context.Context, chatID, text, _, _ string) error {
	f.lines = append(f.lines, chatID+": "+text)
	return f.tellErr
}

type fakeNotifyOwner struct {
	cards []string
}

func (f *fakeNotifyOwner) TellOwner(_ context.Context, bot, chatID, title, text string) {
	f.cards = append(f.cards, bot+"|"+chatID+"|"+title+"|"+text)
}

func TestOwnerNotifierSendsToMainChatAndChannels(t *testing.T) {
	t.Parallel()

	chats := &fakeMainChats{mainChat: "chat_1"}
	owner := &fakeNotifyOwner{}
	n := NewOwnerNotifier(chats, owner, "bot_main", slog.New(slog.DiscardHandler))

	n.Notify(t.Context(), "Disk low", "Node a is low", "failed", "test.failed")

	require.Equal(t, []string{"chat_1: Node a is low"}, chats.lines)
	require.Equal(t, []string{"bot_main|chat_1|Disk low|Node a is low"}, owner.cards)
}

func TestOwnerNotifierSkipsChatWhenEmptyOrErroredAndStillSendsCard(t *testing.T) {
	t.Parallel()

	chats := &fakeMainChats{chatErr: errors.New("no bot")}
	owner := &fakeNotifyOwner{}
	n := NewOwnerNotifier(chats, owner, "bot_main", nil)

	n.Notify(t.Context(), "Broken", "detail", "failed", "test.failed")

	assert.Empty(t, chats.lines)
	require.Equal(t, []string{"bot_main||Broken|detail"}, owner.cards)
}

func TestOwnerNotifierContinuesToChannelsWhenTellChatFails(t *testing.T) {
	t.Parallel()

	chats := &fakeMainChats{mainChat: "chat_1", tellErr: errors.New("db busy")}
	owner := &fakeNotifyOwner{}
	n := NewOwnerNotifier(chats, owner, "bot_main", slog.New(slog.DiscardHandler))

	n.Notify(t.Context(), "Disk low", "detail", "failed", "test.failed")

	require.Len(t, chats.lines, 1)
	require.Equal(t, []string{"bot_main|chat_1|Disk low|detail"}, owner.cards)
}
