package userstore

import (
	"context"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// ChatBackground reads the bundled background ID of the signed-in user.
func (s *Store) ChatBackground(ctx context.Context, userID string) (string, error) {
	return s.read().GetUserChatBackground(ctx, userID)
}

// SetChatBackground keeps the validated background ID on the user, shared by all their sessions.
func (s *Store) SetChatBackground(ctx context.Context, userID, id string) (string, error) {
	var saved string
	err := s.write(ctx, func(q *store.Queries, _ int64) error {
		var err error
		saved, err = q.SetUserChatBackground(ctx, store.SetUserChatBackgroundParams{ID: userID, ChatBackground: id})

		return err
	})

	return saved, err
}
