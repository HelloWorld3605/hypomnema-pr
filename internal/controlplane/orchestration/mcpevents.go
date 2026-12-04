package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// What the control plane keeps of a remote MCP server's events (issue #1772, decision 20; the subscriptions and the
// webhook receiver are integration/mcpevents.go's): the owner's switch on the Connection, each subscription made, one
// a server's event type, with the cursor it resumes from, and each event a Bot was given, which no delivery wakes the
// Bot twice for and the rate limit counts, by the server and the Bot. A delivery is kept and its wake-ups written in
// one transaction, so a server's retry, a replay from the cursor after a restart, or a delivery that came twice never
// wakes a Bot again.

// SetConnectionEvents turns a remote MCP server's events on or off (Connection.Events).
func (s *Service) SetConnectionEvents(ctx context.Context, integration, label string, on bool) (Connection, error) {
	err := s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.SetConnectionEvents(ctx, store.SetConnectionEventsParams{
			Events: boolInt(on), Now: now, Integration: integration, Label: label,
		})
		if err == nil && n == 0 {
			err = fmt.Errorf("%w: connection %s:%s", ErrNotFound, integration, label)
		}

		return err
	})
	if err != nil {
		return Connection{}, fmt.Errorf("turning the events of %s:%s: %w", integration, label, err)
	}

	return s.ConnectionOf(ctx, integration, label)
}

// MCPEventSubscription is one subscription kept: an event type at a server's callback binding, and the cursor it
// resumes from, nil for a type with no replay.
type MCPEventSubscription struct {
	Binding string
	Name    string
	Cursor  *string
}

// MCPEventSubscriptions are the subscriptions kept for a server, of every binding it had.
func (s *Service) MCPEventSubscriptions(ctx context.Context, label string) ([]MCPEventSubscription, error) {
	rows, err := s.read().ListMCPEventSubscriptionsOf(ctx, label)
	if err != nil {
		return nil, fmt.Errorf("reading the event subscriptions of mcp:%s: %w", label, err)
	}

	out := make([]MCPEventSubscription, 0, len(rows))

	for _, r := range rows {
		sub := MCPEventSubscription{Binding: r.Binding, Name: r.Name}
		if r.Cursor.Valid {
			sub.Cursor = &r.Cursor.String
		}

		out = append(out, sub)
	}

	return out, nil
}

// SetMCPEventSubscription keeps a subscription a server granted, with the cursor it resumes from: nil for a type
// with no replay, which is kept all the same, so that it is ended when the server is removed.
func (s *Service) SetMCPEventSubscription(ctx context.Context, label, binding, name string, cursor *string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		return q.UpsertMCPEventSubscription(ctx, store.UpsertMCPEventSubscriptionParams{
			Label: label, Binding: binding, Name: name, Cursor: nullStringPtr(cursor), Now: now,
		})
	})
}

// ForgetMCPEventSubscription forgets one subscription: it was ended, or the server no longer offers its type.
func (s *Service) ForgetMCPEventSubscription(ctx context.Context, binding, name string) error {
	return s.write(ctx, func(q *store.Queries, _ int64) error {
		return q.DeleteMCPEventSubscription(ctx, store.DeleteMCPEventSubscriptionParams{Binding: binding, Name: name})
	})
}

// ForgetMCPEvents forgets every subscription of a server: its events were turned off, no Bot is left, it no longer
// offers them, or it was removed. The deliveries stay, until they are a week old: a Bot's rate-limit window and the
// events it was given hold whatever happens to the subscriptions.
func (s *Service) ForgetMCPEvents(ctx context.Context, label string) error {
	return s.write(ctx, func(q *store.Queries, _ int64) error {
		return q.DeleteMCPEventSubscriptionsOf(ctx, label)
	})
}

// MCPEventDelivery is one event a server delivered, to wake the Bots given the server with.
type MCPEventDelivery struct {
	// Label is the server's Connection mcp:<label>, Binding the callback it was delivered to, and Name and EventID
	// the event's type and the server's id of it.
	Label   string
	Binding string
	Name    string
	EventID string
	// Cursor is the position safe to keep after it; nil keeps the one kept.
	Cursor *string
	// Bots are the ids of the Bots given the server, each woken in the main chat it has.
	Bots []string
	// Text is the wake-up, given how many of the server's events did not wake the Bot since the last that did.
	Text func(skipped int) string
	// Limit is how many of the server's events may wake one Bot within Window; Keep is how long a delivery is
	// remembered, which must be longer than the server may replay.
	Limit  int
	Window time.Duration
	Keep   time.Duration
}

// MCPEventResult is what a delivery did, Bot by Bot.
type MCPEventResult struct {
	// Woke are the Bots it woke, and Chats their main chats, in the same order.
	Woke  []string
	Chats []string
	// Duplicate are the Bots it was given before; RateLimited those over the limit, which keep it and are told
	// at their next wake-up; NoChat those gone or without a main chat, given nothing: no chat is made.
	Duplicate   []string
	RateLimited []string
	NoChat      []string
}

// DeliverMCPEvent keeps an event and wakes each of its Bots once, in the main chat the Bot has, in one transaction:
// it forgets the deliveries older than Keep, keeps the cursor, and for each Bot reads its main chat (none: passed
// over, and no chat is made), refuses an event it was given already, counts its wake-ups by the server within Window,
// keeps the event with whether it wakes it, and writes the wake-up as WakeMainChat writes one. The window is the
// server's and the Bot's, whatever grants and bindings came and went.
func (s *Service) DeliverMCPEvent(ctx context.Context, d MCPEventDelivery) (MCPEventResult, error) {
	var out MCPEventResult

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		out = MCPEventResult{}

		if err := q.PruneMCPEventDeliveries(ctx, now-d.Keep.Milliseconds()); err != nil {
			return err
		}

		if d.Cursor != nil {
			if err := q.UpsertMCPEventSubscription(ctx, store.UpsertMCPEventSubscriptionParams{
				Label: d.Label, Binding: d.Binding, Name: d.Name, Cursor: nullStringPtr(d.Cursor), Now: now,
			}); err != nil {
				return err
			}
		}

		for _, id := range d.Bots {
			bot, err := q.GetBot(ctx, id)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && !bot.MainChat.Valid) {
				out.NoChat = append(out.NoChat, id)

				continue
			}

			if err != nil {
				return err
			}

			woken, err := q.CountMCPEventWakesSince(ctx, store.CountMCPEventWakesSinceParams{
				Label: d.Label, Bot: id, Since: now - d.Window.Milliseconds(),
			})
			if err != nil {
				return err
			}

			skipped, err := q.CountMCPEventsSkippedSinceWake(ctx, store.CountMCPEventsSkippedSinceWakeParams{
				Label: d.Label, Bot: id,
			})
			if err != nil {
				return err
			}

			wakes := woken < int64(d.Limit)

			n, err := q.InsertMCPEventDelivery(ctx, store.InsertMCPEventDeliveryParams{
				Label: d.Label, Bot: id, Name: d.Name, EventID: d.EventID, Now: now, Woke: boolInt(wakes),
			})
			if err != nil {
				return err
			}

			switch {
			case n == 0:
				out.Duplicate = append(out.Duplicate, id)

				continue
			case !wakes:
				out.RateLimited = append(out.RateLimited, id)

				continue
			}

			text := d.Text(int(skipped))
			if len(text) > MaxChatText {
				return fmt.Errorf("%w: a wake-up is at most %d bytes", ErrInvalid, MaxChatText)
			}

			if err := wakeForBackground(ctx, q, bot.MainChat.String, text, now); err != nil {
				return err
			}

			out.Woke, out.Chats = append(out.Woke, id), append(out.Chats, bot.MainChat.String)
		}

		return nil
	})
	if err != nil {
		return MCPEventResult{}, fmt.Errorf("delivering an event of mcp:%s: %w", d.Label, err)
	}

	return out, nil
}

func nullStringPtr(s *string) sql.NullString {
	if s == nil {
		return sql.NullString{}
	}

	return sql.NullString{String: *s, Valid: true}
}
