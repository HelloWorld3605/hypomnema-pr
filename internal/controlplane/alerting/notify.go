package alerting

import (
	"context"
	"log/slog"
)

// MainChats reads a Bot's main chat ID and posts a line to it.
type MainChats interface {
	MainChat(ctx context.Context, botID string) (string, error)
	TellChat(ctx context.Context, chatID, text, routineID, runID string) error
}

// OwnerNotifier tells the owner an operational notice as a line in a Bot's main chat and as a card through that Bot's
// Channels (issues #1017, #1290), as Coder notifies a workspace's owner (coderd/agentapi/resources_monitoring.go).
type OwnerNotifier struct {
	chats  MainChats
	owner  Owner
	botID  string
	logger *slog.Logger
}

// NewOwnerNotifier returns an OwnerNotifier that posts to botID's main chat and its Channels.
func NewOwnerNotifier(chats MainChats, owner Owner, botID string, logger *slog.Logger) *OwnerNotifier {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return &OwnerNotifier{chats: chats, owner: owner, botID: botID, logger: logger}
}

// Notify writes text to the Bot's main chat (when it has one) and sends a card with title and text through its
// Channels. failMsg and failEvent are logged if writing to the main chat fails.
func (n *OwnerNotifier) Notify(ctx context.Context, title, text, failMsg, failEvent string) {
	chatID := ""
	if n.chats != nil {
		if id, err := n.chats.MainChat(ctx, n.botID); err == nil {
			chatID = id
		}
	}

	if chatID != "" {
		if err := n.chats.TellChat(ctx, chatID, text, "", ""); err != nil {
			n.logger.WarnContext(ctx, failMsg, slog.String("event", failEvent), slog.Any("error", err))
		}
	}

	if n.owner != nil {
		n.owner.TellOwner(ctx, n.botID, chatID, title, text)
	}
}
