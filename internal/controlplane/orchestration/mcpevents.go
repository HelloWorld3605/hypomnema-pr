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
// webhook receiver are integration/mcpevents.go's): the owner's switch on the Connection, the cursor of each event
// type it is subscribed to, and each event delivered, which no delivery wakes the Bots twice for and the rate limit
// counts. A delivery is kept and its wake-ups written in one transaction, so a server's retry, a replay from the
// cursor after a restart, or a delivery that came twice never wakes a Bot again.

// mcpEventsChatTitle is the title of a main chat an event makes for a Bot that has none.
const mcpEventsChatTitle = "MCP events"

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

// MCPEventCursors are the cursors kept for a server's subscriptions to the callback binding, by event type; nil is
// a type with no replay, or none kept yet.
func (s *Service) MCPEventCursors(ctx context.Context, label, binding string) (map[string]*string, error) {
	rows, err := s.read().ListMCPEventCursors(ctx, store.ListMCPEventCursorsParams{Label: label, Binding: binding})
	if err != nil {
		return nil, fmt.Errorf("reading the event cursors of mcp:%s: %w", label, err)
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

// SetMCPEventCursor keeps the cursor a subscription resumes from; nil keeps that it has none.
func (s *Service) SetMCPEventCursor(ctx context.Context, label, binding, name string, cursor *string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		return q.UpsertMCPEventCursor(ctx, store.UpsertMCPEventCursorParams{
			Label: label, Binding: binding, Name: name, Cursor: nullStringPtr(cursor), Now: now,
		})
	})
}

// ForgetMCPEventCursor forgets one subscription's cursor: the server no longer offers its type.
func (s *Service) ForgetMCPEventCursor(ctx context.Context, label, name string) error {
	return s.write(ctx, func(q *store.Queries, _ int64) error {
		return q.DeleteMCPEventCursor(ctx, store.DeleteMCPEventCursorParams{Label: label, Name: name})
	})
}

// ForgetMCPEvents forgets every cursor and delivery of a server: its events were turned off, or it was removed.
func (s *Service) ForgetMCPEvents(ctx context.Context, label string) error {
	return s.write(ctx, func(q *store.Queries, _ int64) error {
		if err := q.DeleteMCPEventCursorsOf(ctx, label); err != nil {
			return err
		}

		return q.DeleteMCPEventDeliveriesOf(ctx, label)
	})
}

// MCPEventDelivery is one event a server delivered, to wake Bots with.
type MCPEventDelivery struct {
	// Label is the server's Connection mcp:<label>, Binding the callback it was delivered to, and Name and EventID
	// the event's type and the server's id of it: the three last name it once.
	Label   string
	Binding string
	Name    string
	EventID string
	// Cursor is the position safe to keep after it; nil keeps the one kept.
	Cursor *string
	// Bots are the ids of the Bots it wakes.
	Bots []string
	// Text is the wake-up, given how many of the server's events were not woken for since the last that was.
	Text func(skipped int) string
	// Limit is how many events of the server may wake its Bots within Window; Keep is how long a delivery is
	// remembered, which must be longer than the server may replay.
	Limit  int
	Window time.Duration
	Keep   time.Duration
}

// The outcomes of a delivery.
const (
	// MCPEventWoke: the event woke its Bots, in their main chats.
	MCPEventWoke = "woke"
	// MCPEventDuplicate: the event was delivered before; nothing was written.
	MCPEventDuplicate = "duplicate"
	// MCPEventRateLimited: the server woke its Bots Limit times within Window; the event is kept, and the next
	// wake-up says it was skipped.
	MCPEventRateLimited = "rate_limited"
	// MCPEventNoBot: no Bot is given the server; the event is kept and woke none.
	MCPEventNoBot = "no_bot"
)

// MCPEventResult is what a delivery did, and the chats it woke.
type MCPEventResult struct {
	Outcome string
	Chats   []string
}

// DeliverMCPEvent keeps an event and wakes its Bots, once: in one transaction it forgets the deliveries older than
// Keep, refuses an event it kept already, counts the server's wake-ups within Window, keeps the event with whether
// it wakes, keeps its cursor, and writes the wake-up in the main chat of each Bot, as WakeMainChat writes one (a
// Bot without a main chat gets one, as there). A Bot deleted meanwhile is passed over.
func (s *Service) DeliverMCPEvent(ctx context.Context, d MCPEventDelivery) (MCPEventResult, error) {
	var out MCPEventResult

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		out = MCPEventResult{}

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

		wakes := len(d.Bots) > 0 && woken < int64(d.Limit)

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
			if err := q.UpsertMCPEventCursor(ctx, store.UpsertMCPEventCursorParams{
				Label: d.Label, Binding: d.Binding, Name: d.Name, Cursor: nullStringPtr(d.Cursor), Now: now,
			}); err != nil {
				return err
			}
		}

		switch {
		case len(d.Bots) == 0:
			out.Outcome = MCPEventNoBot

			return nil
		case !wakes:
			out.Outcome = MCPEventRateLimited

			return nil
		}

		text := d.Text(int(skipped))
		if len(text) > MaxChatText {
			return fmt.Errorf("%w: a wake-up is at most %d bytes", ErrInvalid, MaxChatText)
		}

		out.Outcome = MCPEventWoke

		for _, bot := range d.Bots {
			chat, _, err := s.createChatTx(ctx, q, now, "", bot, mcpEventsChatTitle, ChatModel{}, mainIfNone)
			if errors.Is(err, ErrNotFound) {
				continue
			}

			if err != nil {
				return err
			}

			if err := wakeForBackground(ctx, q, chat, text, now); err != nil {
				return err
			}

			out.Chats = append(out.Chats, chat)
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
