package inboxstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// FromLook is a source: a suggestion of a Bot's Look around (issue #1811), a next step it found waiting on the owner;
// ID is the look that made it. Only Suggest makes such an item, as from the Bot that looked.
const FromLook = "look"

// LookSuggestionsMax is how many suggestions one look makes at most (Orca's SUGGESTION_LIMITS.perRun,
// src/shared/bots/bot-look-around.ts:107-115), and LookTitleMax how long a suggestion's title is (its title, 80).
const (
	LookSuggestionsMax = 5
	LookTitleMax       = 80
)

// lookDroppedFor is how long a suggestion the owner dropped is not suggested again (Orca's DISMISSED_FOR_MS,
// src/main/bots/bot-look-around-state.ts:21).
const lookDroppedFor = 30 * 24 * time.Hour

// LookSuggestion is one next step a look suggests: its title and its notes, which say why, what to ask the Bot,
// and the evidence.
type LookSuggestion struct {
	Title string
	Notes string
}

// Suggested is what a look's suggestions did to the Inbox: items added, items still listed and kept, suggestions
// left out (a repeat, one the owner dropped lately, past the cap), and proposals closed as no longer waiting.
type Suggested struct {
	Added   []string
	Kept    []string
	Skipped int
	Closed  []string
}

// lookTitleKey is what makes two suggestions the same: their titles, ignoring case and spacing (Orca's
// suggestionTitleKey, bot-look-around.ts:182-185).
func lookTitleKey(title string) string {
	return strings.ToLower(strings.Join(strings.Fields(title), " "))
}

// lookOpen says whether a look item is still listed: not closed, and not a proposal the Inbox hides as stale.
func lookOpen(r store.Todo, now int64) bool { return !Closed(r.State) && !lookStale(r, now) }

// lookStale says a look item is a proposal nobody touched for StaleAfter, which the Inbox no longer shows nor counts
// as needing the owner (List, NeedsYou: proposed, at its first revision, made StaleAfter ago). A look neither keeps
// nor names it: it closes, and a suggestion still true is added again, in sight, as Orca replaces an open suggestion
// past its age (OPEN_FOR_MS of 3 days, src/main/bots/bot-look-around-state.ts:23,104-112).
func lookStale(r store.Todo, now int64) bool {
	return r.State == Proposed && r.Revision == 1 && r.CreatedAt <= now-StaleAfter.Milliseconds()
}

// droppedByOwner says the owner dropped a look item, or marked it a duplicate: it is not suggested again for
// lookDroppedFor (Orca's dismissals, bot-look-around-state.ts:175-180).
func droppedByOwner(r store.Todo) bool {
	return (r.State == Dropped || r.State == Duplicate) && r.RecordedByKind.String == Owner
}

// Suggest adds a look's suggestions to the owner's Inbox as items from its Bot, proposed and given to him, in one
// transaction (Orca's suggest, bot-look-around-state.ts:158-212): one whose title an item of the Bot's looks still
// listed has is kept as it is, its id and age unchanged, not added again; one the owner dropped in the last 30 days
// is left out; at most LookSuggestionsMax are taken. With replace, a look that succeeded, the Bot's proposals it did
// not repeat are closed as no longer waiting (Orca's endRun, bot-look-around-state.ts:126-156); one the owner
// accepted or gave on is his and stays.
func (s *Store) Suggest(ctx context.Context, bot, look string, sugs []LookSuggestion, replace bool,
) (Suggested, error) {
	if bot == "" || look == "" || len(look) > MaxID {
		return Suggested{}, fmt.Errorf("%w: a look's suggestions name its bot and its look", storeerr.ErrInvalid)
	}

	actor := Actor{Kind: Bot, ID: bot}

	var out Suggested

	var createdItems []Todo

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		out = Suggested{}
		createdItems = createdItems[:0]
		out = Suggested{}

		rows, err := q.ListLookTodosOfBot(ctx, store.ListLookTodosOfBotParams{
			BotID: bot, Since: sql.NullInt64{Int64: now - lookDroppedFor.Milliseconds(), Valid: true},
		})
		if err != nil {
			return fmt.Errorf("reading the look items of bot %s: %w", bot, err)
		}

		listed := map[string]store.Todo{}
		dropped := map[string]bool{}

		for _, r := range rows {
			switch {
			case lookStale(r, now):
				if err := s.closeLookItem(ctx, q, now, actor, r,
					"Nobody touched it for 3 days, so the Inbox hid it; a look adds it again while it still waits.",
				); err != nil {
					return err
				}

				out.Closed = append(out.Closed, r.ID)
			case lookOpen(r, now):
				listed[lookTitleKey(r.Title)] = r
			case droppedByOwner(r):
				dropped[lookTitleKey(r.Title)] = true
			}
		}

		taken := map[string]bool{}
		kept := map[string]bool{}

		for _, sug := range sugs {
			title := truncate(strings.Join(strings.Fields(sug.Title), " "), LookTitleMax)
			key := lookTitleKey(title)

			switch {
			case key == "" || taken[key] || dropped[key] || len(taken) >= LookSuggestionsMax:
				out.Skipped++

				continue
			}

			taken[key] = true

			if r, ok := listed[key]; ok {
				kept[r.ID] = true
				out.Kept = append(out.Kept, r.ID)

				continue
			}

			id, err := s.addLookItem(ctx, q, now, actor, look, title, sug.Notes)
			if err != nil {
				return err
			}

			item, err := s.get(ctx, q, id)
			if err != nil {
				return err
			}

			createdItems = append(createdItems, item)
			out.Added = append(out.Added, id)
		}

		if !replace {
			return nil
		}

		for _, r := range rows {
			if r.State != Proposed || kept[r.ID] || lookStale(r, now) {
				continue
			}

			if err := s.closeLookItem(ctx, q, now, actor, r, "A later look no longer found it waiting."); err != nil {
				return err
			}

			out.Closed = append(out.Closed, r.ID)
		}

		return nil
	})
	if err != nil {
		return Suggested{}, err
	}

	for _, item := range createdItems {
		s.emitCreated(ctx, item)
	}

	return out, nil
}

// closeLookItem drops a proposal of the Bot's looks, as the Bot, with the reason.
func (s *Store) closeLookItem(ctx context.Context, q *store.Queries, now int64, actor Actor, r store.Todo,
	reason string,
) error {
	change := Change{Actor: actor, ID: r.ID, Revision: int(r.Revision)}

	_, err := s.changeTx(ctx, q, now, change, EventState,
		func(_ *store.Queries, _ store.Todo, next *store.Todo, now int64) (map[string]any, error) {
			next.State = Dropped
			closeFields(next, actor, ClosedByBot, reason, "[]", now)

			return reasonOf(reason), nil
		})

	return err
}

func (s *Store) addLookItem(ctx context.Context, q *store.Queries, now int64, actor Actor, look, title, notes string,
) (string, error) {
	id := s.newID("tdo")
	if err := q.InsertTodo(ctx, store.InsertTodoParams{
		ID: id, Title: title, Notes: truncate(notes, MaxNotes), DueKind: DueNone, AssigneeKind: Me, State: Proposed,
		SourceKind: FromLook, SourceID: look, CreatedByKind: actor.Kind, CreatedBy: actor.ID, Now: now,
	}); err != nil {
		return "", fmt.Errorf("adding a look's suggestion: %w", err)
	}

	row, err := q.GetTodo(ctx, id)
	if err != nil {
		return "", fmt.Errorf("reading the to-do added: %w", err)
	}

	if err := addEvent(ctx, q, id, now, 1, actor, EventCreated, map[string]any{}, fields(row)); err != nil {
		return "", err
	}

	if err := queuePush(ctx, q, now, actor, id); err != nil {
		return "", err
	}

	return id, nil
}

// LookHistory returns the titles of the Bot's look items still listed (not stale) and of those the owner dropped in
// the last 30 days, oldest first: the next look's prompt names them (Orca, bot-look-around-prompt.ts:49-59).
func (s *Store) LookHistory(ctx context.Context, bot string) (listed, dropped []string, err error) {
	now := s.clock.Now().UnixMilli()

	rows, err := store.New(s.db).ListLookTodosOfBot(ctx, store.ListLookTodosOfBotParams{
		BotID: bot, Since: sql.NullInt64{Int64: now - lookDroppedFor.Milliseconds(), Valid: true},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("reading the look items of bot %s: %w", bot, err)
	}

	for _, r := range rows {
		switch {
		case lookOpen(r, now):
			listed = append(listed, r.Title)
		case droppedByOwner(r):
			dropped = append(dropped, r.Title)
		}
	}

	return listed, dropped, nil
}
