package inboxstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// FromAccount is a source: a problem the control plane found with the owner's subscription accounts (issue #1414).
// ID is what it is about, such as a ChatGPT workspace (codex:<external_id>). Only AccountNotice makes such an item.
const FromAccount = "account"

// AccountNotice is what the owner is told of his accounts: once for each Key, whatever how often it is asked for.
type AccountNotice struct {
	// Key names the one notice, such as a workspace and the moment it was deactivated: a second notice with the same
	// key is the first one, even after it closed.
	Key string
	// Source is what it is about (Source.ID of FromAccount).
	Source string
	Title  string
	Notes  string
	// Quote is the provider's own words, kept short and without secrets by the caller.
	Quote string
}

// accountNoticeHash marks the key as an account notice's, never a create's request hash (requestHash's sha256).
const accountNoticeHash = "account"

// TellAccount adds, as the system, the open item of an account notice, given to the owner; or, when an item already
// has its key, returns that one unchanged (added false). One workspace deactivated is told once however many of its
// accounts were refused at the same time, as sub2api handles one workspace once within its window
// (openai_team_linked_error.go); the key, unique in the table, keeps two notices from being added even by calls at
// the same moment.
func (s *Store) TellAccount(ctx context.Context, n AccountNotice) (t Todo, added bool, err error) {
	switch {
	case n.Key == "" || n.Source == "" || len(n.Source) > MaxID:
		return Todo{}, false, fmt.Errorf("%w: an account notice has a key and a source of 1 to %d characters",
			storeerr.ErrInvalid, MaxID)
	case strings.TrimSpace(n.Title) == "":
		return Todo{}, false, fmt.Errorf("%w: an account notice has a title", storeerr.ErrInvalid)
	}

	system := Actor{Kind: System, ID: "accounts"}
	key := "hypomnema:account:" + n.Key

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		row, err := q.GetTodoByIdempotencyKey(ctx, nullString(key))

		switch {
		case err == nil && row.IdempotencyHash.String != accountNoticeHash:
			return fmt.Errorf("%w: the key of an account notice is another to-do's", storeerr.ErrConflict)
		case err == nil:
			t, err = s.get(ctx, q, row.ID)

			return err
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("reading the account notice %s: %w", n.Key, err)
		}

		id := s.newID("tdo")
		if err := q.InsertTodo(ctx, store.InsertTodoParams{
			ID: id, Title: truncate(strings.TrimSpace(n.Title), MaxTitle), DueKind: DueNone, AssigneeKind: Me,
			State: Open, Notes: truncate(n.Notes, MaxNotes), SourceKind: FromAccount, SourceID: n.Source,
			SourceQuote: truncate(n.Quote, MaxQuote), CreatedByKind: system.Kind, CreatedBy: system.ID,
			IdempotencyKey: nullString(key), IdempotencyHash: nullString(accountNoticeHash), Now: now,
		}); err != nil {
			return fmt.Errorf("adding the account notice %s: %w", n.Key, err)
		}

		made, err := q.GetTodo(ctx, id)
		if err != nil {
			return fmt.Errorf("reading the to-do added: %w", err)
		}

		if err := addEvent(ctx, q, id, now, 1, system, EventCreated, map[string]any{}, fields(made)); err != nil {
			return err
		}

		if err := queuePush(ctx, q, now, system, id); err != nil {
			return err
		}

		added = true
		t, err = s.get(ctx, q, id)

		return err
	})
	if err != nil {
		return Todo{}, false, err
	}

	if added {
		s.emitCreated(ctx, t)
	}

	return t, added, nil
}
