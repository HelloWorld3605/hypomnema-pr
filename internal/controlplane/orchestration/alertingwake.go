package orchestration

import (
	"context"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// alertingChatTitle is the title of a main chat a wake-up of the alerting layer makes for a Bot that has none.
const alertingChatTitle = "Alerting"

// WakeMainChat starts a turn of a Bot with no person in it (issue #1757, decision 10): it writes text as a wake-up of
// the control plane in the Bot's main chat, making that chat when the Bot has none (OpenMainChat), and returns the
// chat. The wake-up is the one a background command's end writes (wakeForBackground): a system line for pi, which
// the supervisor gives the chat's pi as it gives an owner's message, and which is no turn of the owner's, so his
// own accounts are only read in it. A Bot that does not exist is ErrNotFound.
func (s *Service) WakeMainChat(ctx context.Context, bot, text string) (string, error) {
	switch {
	case strings.TrimSpace(text) == "":
		return "", fmt.Errorf("%w: a wake-up needs text", ErrInvalid)
	case len(text) > MaxChatText:
		return "", fmt.Errorf("%w: a wake-up is at most %d bytes", ErrInvalid, MaxChatText)
	}

	var chat string

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		var err error

		chat, _, err = s.createChatTx(ctx, q, now, "", bot, alertingChatTitle, ChatModel{}, mainIfNone)
		if err != nil {
			return err
		}

		return wakeForBackground(ctx, q, chat, text, now)
	})
	if err != nil {
		return "", fmt.Errorf("waking bot %s: %w", bot, err)
	}

	return chat, nil
}
