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
// webhook receiver are integration/mcpevents.go's): the owner's switch on the Connection, each subscription made,
// one per event type and Bot binding, with the cursor it resumes from, and each event delivered, which no delivery
// wakes a Bot twice for and the rate limit counts. A delivery is kept and its wake-up written in one transaction, so
// a server's retry, a replay from the cursor after a restart, or a delivery that came twice never wakes a Bot again.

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

// MCPEventSubscriptions are the subscriptions made to a callback binding, by event type, with the cursor each
// resumes from; nil is a type with no replay, or none kept yet.
func (s *Service) MCPEventSubscriptions(ctx context.Context, binding string) (map[string]*string, error) {
	rows, err := s.read().ListMCPEventSubscriptions(ctx, binding)
	if err != nil {
		return nil, fmt.Errorf("reading the event subscriptions of binding %s: %w", binding, err)
	}

	out := make(map[string]*string, len(rows))

	for _, r := range rows {
		out[r.Name] = nil
		if r.Cursor.Valid {
			out[r.Name] = &r.Cursor.String
		}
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

// ForgetMCPEventBinding forgets the subscriptions and deliveries of one binding: its Bot is no longer given the
// server.
func (s *Service) ForgetMCPEventBinding(ctx context.Context, binding string) error {
	return s.write(ctx, func(q *store.Queries, _ int64) error {
		if err := q.DeleteMCPEventSubscriptionsOfBinding(ctx, binding); err != nil {
			return err
		}

		return q.DeleteMCPEventDeliveriesOfBinding(ctx, binding)
	})
}

// ForgetMCPEvents forgets every subscription and delivery of a server: its events were turned off, it was removed,
// or it no longer offers them.
func (s *Service) ForgetMCPEvents(ctx context.Context, label string) error {
	return s.write(ctx, func(q *store.Queries, _ int64) error {
		if err := q.DeleteMCPEventSubscriptionsOf(ctx, label); err != nil {
			return err
		}

		return q.DeleteMCPEventDeliveriesOf(ctx, label)
	})
}

// MCPEventDelivery is one event a server delivered to the binding of one Bot, to wake that Bot with.
type MCPEventDelivery struct {
	// Label is the server's Connection mcp:<label>, Binding the callback it was delivered to, which is Bot's, and
	// Name and EventID the event's type and the server's id of it: the three last name it once.
	Label   string
	Binding string
	Bot     string
	Name    string
	EventID string
	// Cursor is the position safe to keep after it; nil keeps the one kept.
	Cursor *string
	// Text is the wake-up, given how many of the events to the binding were not woken for since the last that was.
	Text func(skipped int) string
	// Limit is how many events to the binding may wake its Bot within Window; Keep is how long a delivery is
	// remembered, which must be longer than the server may replay.
	Limit  int
	Window time.Duration
	Keep   time.Duration
}

// The outcomes of a delivery.
const (
	// MCPEventWoke: the event woke its Bot, in its main chat.
	MCPEventWoke = "woke"
	// MCPEventDuplicate: the event was delivered before; nothing was written.
	MCPEventDuplicate = "duplicate"
	// MCPEventRateLimited: the binding woke its Bot Limit times within Window; the event is kept, and the next
	// wake-up says it was skipped.
	MCPEventRateLimited = "rate_limited"
	// MCPEventNoChat: the Bot is gone, or has no main chat; nothing was written, and no chat was made.
	MCPEventNoChat = "no_chat"
)

// MCPEventResult is what a delivery did, and the chat it woke.
type MCPEventResult struct {
	Outcome string
	Chat    string
}

// DeliverMCPEvent keeps an event and wakes its Bot, once, in the main chat the Bot has: in one transaction it
// reads the Bot's main chat, forgets the deliveries older than Keep, refuses an event it kept already, counts the
// binding's wake-ups within Window, keeps the event with whether it wakes, keeps its cursor, and writes the wake-up
// as WakeMainChat writes one. A Bot that is gone or has no main chat is woken in none: an event never makes a chat.
func (s *Service) DeliverMCPEvent(ctx context.Context, d MCPEventDelivery) (MCPEventResult, error) {
	var out MCPEventResult

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		out = MCPEventResult{}

		bot, err := q.GetBot(ctx, d.Bot)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !bot.MainChat.Valid) {
			out.Outcome = MCPEventNoChat

			return nil
		}

		if err != nil {
			return err
		}

		if err := q.PruneMCPEventDeliveries(ctx, store.PruneMCPEventDeliveriesParams{
			Binding: d.Binding, Before: now - d.Keep.Milliseconds(),
		}); err != nil {
			return err
		}

		woken, err := q.CountMCPEventWakesSince(ctx, store.CountMCPEventWakesSinceParams{
			Binding: d.Binding, Since: now - d.Window.Milliseconds(),
		})
		if err != nil {
			return err
		}

		skipped, err := q.CountMCPEventsSkippedSinceWake(ctx, d.Binding)
		if err != nil {
			return err
		}

		wakes := woken < int64(d.Limit)

		n, err := q.InsertMCPEventDelivery(ctx, store.InsertMCPEventDeliveryParams{
			Label: d.Label, Binding: d.Binding, Name: d.Name, EventID: d.EventID, Now: now, Woke: boolInt(wakes),
		})
		if err != nil {
			return err
		}

		if n == 0 {
			out.Outcome = MCPEventDuplicate

			return nil
		}

		if d.Cursor != nil {
			if err := q.UpsertMCPEventSubscription(ctx, store.UpsertMCPEventSubscriptionParams{
				Label: d.Label, Binding: d.Binding, Name: d.Name, Cursor: nullStringPtr(d.Cursor), Now: now,
			}); err != nil {
				return err
			}
		}

		if !wakes {
			out.Outcome = MCPEventRateLimited

			return nil
		}

		text := d.Text(int(skipped))
		if len(text) > MaxChatText {
			return fmt.Errorf("%w: a wake-up is at most %d bytes", ErrInvalid, MaxChatText)
		}

		if err := wakeForBackground(ctx, q, bot.MainChat.String, text, now); err != nil {
			return err
		}

		out.Outcome, out.Chat = MCPEventWoke, bot.MainChat.String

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
