package channels

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

const (
	// takeAttempts is how many times a message is handled before the person
	// is told it could not be taken, and retryFirst and retryMost the wait
	// before the second attempt, which doubles up to the most (OpenClaw
	// src/channels/message/ingress-retry-policy.ts, DEFAULT_INGRESS_RETRY_*).
	takeAttempts = 8
	retryFirst   = time.Second
	retryMost    = 3 * time.Minute
)

// received is a message as it is kept until it is done (issue #1171): what the
// service sent, a message or a press of the menu.
type received struct {
	Message *Message   `json:"message,omitempty"`
	Menu    *MenuPress `json:"menu,omitempty"`
	// At is when it was taken, in nanoseconds: messages are handled each on its own goroutine, and a group's kept
	// as context are shown in the order they came (history.go).
	At int64 `json:"at,omitempty"`
}

// take is given one message from the service. It is called from the
// connection, which must acknowledge the event soon (Lark: within three
// seconds): the message is kept, pending, before it returns, so the service
// is told it was had only once it is kept, and it is handled on its own
// goroutine (issue #1171; OpenClaw spools the raw update before its handler
// acknowledges it, extensions/telegram/src/telegram-ingress-drain.ts). A
// message that arrives before the connection is known to be open is taken
// all the same.
func (cn *conn) take(ctx context.Context, m Message) {
	// Only what a person wrote: another app's message is never an instruction. A group message that mentions
	// nobody is not for the bot, and is dropped without being kept (Hermes, MemoryOS), unless the kind keeps a
	// group's messages as context (Capabilities.GroupContext: WhatsApp, issue #2153; OpenClaw
	// docs/channels/groups.md:36-43).
	if !m.FromPerson || m.ID == "" || m.ChatID == "" ||
		(!m.Direct && len(m.Mentions) == 0 && !cn.caps.GroupContext) {
		return
	}

	cn.accept(ctx, m.ID, m.ChatID, received{Message: &m, At: cn.all.now().UnixNano()})
}

// menu is given a press of the bot's menu (issue #312): it is a message
// "/menu <key>" from who pressed, in their direct chat with the bot, through
// the same rules as one they typed (OpenClaw, monitor.account.ts
// handleBotMenu). Like a message, it is kept before it is handled.
func (cn *conn) menu(ctx context.Context, p MenuPress) {
	key := speaker(p.Key)
	if p.Operator == "" || key == "" {
		return
	}

	// A press has no message id, so one is made of its key and when it was pressed, as OpenClaw makes it, which
	// the service's repeated delivery of the press repeats.
	cn.accept(ctx, menuID(p), "", received{Menu: &p})
}

// menuID is the id a press of the menu is kept by.
func menuID(p MenuPress) string {
	return "bot-menu:" + speaker(p.Key) + ":" + p.At
}

// accept keeps a message the service gave, pending, and has it handled
// (OpenClaw's accept). One the
// service gave before, pending or done, is not taken again; one a Channel
// that is switched off or removed is given is not kept. chatID is where the
// person is told a message could not be kept; none for a press of the menu.
func (cn *conn) accept(ctx context.Context, id, chatID string, in received) {
	ch, err := cn.all.store.Channel(ctx, cn.name)
	if err != nil || !ch.Enabled {
		return // A Channel that was switched off or removed takes nothing and says nothing.
	}

	payload, err := json.Marshal(in)

	first := false
	if err == nil {
		first, err = cn.all.store.KeepChannelMessage(ctx, cn.name, id, payload)
	}

	switch {
	case err != nil:
		cn.all.logger.WarnContext(ctx, "a message was not taken", slog.String("event", "channels.take_failed"),
			slog.String("channel", cn.name), slog.String("message_id", id), slog.Any("error", err))

		if chatID != "" {
			go cn.notice(ctx, chatID, noticeFailed)
		}
	case first:
		go cn.handle(ctx, id)
	}
}

// drain handles the messages a restart left pending, once the Channel is
// connected (OpenClaw re-drains pending() at start), the oldest first.
func (cn *conn) drain(ctx context.Context) {
	ids, err := cn.all.store.PendingChannelMessages(ctx, cn.name)
	if err != nil {
		if ctx.Err() == nil {
			cn.all.logger.WarnContext(ctx, "a channel's pending messages were not read",
				slog.String("event", "channels.drain_failed"), slog.String("channel", cn.name), slog.Any("error", err))
		}

		return
	}

	for _, id := range ids {
		cn.handle(ctx, id)
	}
}

// errHandled is a message another goroutine wrote into its chat meanwhile.
var errHandled = errors.New("the message was handled already")

// handle handles a pending message, then marks it done (OpenClaw's replay
// guard: claim, process, then commit, src/plugin-sdk/channel-replay-guard.ts).
// A handling that commits what the message asked for, writing it into its
// chat, answering a question's card or starting a chat over, marks it done in
// that same write; /stop marks it done before pi is told to stop, so pi is
// told once (OpenClaw marks an event adopted before its side effects can be
// replayed, src/channels/message/ingress-drain.ts). What the
// handling says at the service, its notices and marks, is sent only once the
// message is done, so a message handled again after a restart says nothing
// twice. A handling that fails is tried again, waiting longer each time, and
// after the last attempt the message is done and the person told it could not
// be taken; one the control plane stopped during is left pending for its next
// start.
func (cn *conn) handle(ctx context.Context, id string) {
	if !cn.claim(id) {
		return
	}

	defer cn.unclaim(id)

	wait := retryFirst

	for attempt := 1; ; attempt++ {
		in, pending, err := cn.pending(ctx, id)
		if err == nil && !pending {
			return
		}

		var out said

		if err == nil {
			err = cn.handled(ctx, &out, id, in)
		}

		if errors.Is(err, errHandled) {
			return
		}

		if err == nil {
			if out.done || cn.finish(ctx, id) {
				out.send(ctx)
			}

			return
		}

		if ctx.Err() != nil {
			return
		}

		final := attempt >= takeAttempts || errors.Is(err, orchestration.ErrInvalid)
		cn.all.logger.WarnContext(ctx, "a message was not taken", slog.String("event", "channels.take_failed"),
			slog.String("channel", cn.name), slog.String("message_id", id), slog.Int("attempt", attempt),
			slog.Bool("final", final), slog.Any("error", err))

		if final {
			if cn.finish(ctx, id) && in.Message != nil {
				cn.notice(ctx, in.Message.ChatID, noticeFailed)
			}

			return
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}

		wait = min(2*wait, retryMost)
	}
}

// claim says whether this goroutine may handle a message: no other one does.
func (cn *conn) claim(id string) bool {
	cn.mu.Lock()
	defer cn.mu.Unlock()

	if cn.handling[id] {
		return false
	}

	cn.handling[id] = true

	return true
}

func (cn *conn) unclaim(id string) {
	cn.mu.Lock()
	delete(cn.handling, id)
	cn.mu.Unlock()
}

// pending reads a message that is still pending again once it is claimed:
// another goroutine may have handled it since it was listed. It says whether
// the message is pending; one whose kept form cannot be read is made done.
func (cn *conn) pending(ctx context.Context, id string) (received, bool, error) {
	payload, err := cn.all.store.PendingChannelMessage(ctx, cn.name, id)
	if errors.Is(err, orchestration.ErrNotFound) {
		return received{}, false, nil
	}

	if err != nil {
		return received{}, false, err
	}

	var in received
	if err := json.Unmarshal(payload, &in); err != nil || (in.Message == nil) == (in.Menu == nil) {
		cn.all.logger.WarnContext(ctx, "a pending message could not be read", slog.String("event", "channels.take_failed"),
			slog.String("channel", cn.name), slog.String("message_id", id), slog.Any("error", err))
		cn.finish(ctx, id)

		return received{}, false, nil
	}

	return in, true, nil
}

// finish marks a pending message done and says whether this mark did it: one
// done already, or a mark that failed, says false, and what its handling says
// is then not sent.
func (cn *conn) finish(ctx context.Context, id string) bool {
	done, err := cn.all.store.FinishChannelMessage(ctx, cn.name, id)
	if err != nil {
		if ctx.Err() == nil {
			cn.all.logger.WarnContext(ctx, "a message was not marked done", slog.String("event", "channels.take_failed"),
				slog.String("channel", cn.name), slog.String("message_id", id), slog.Any("error", err))
		}

		return false
	}

	return done
}

// ref names a kept message, for the write that marks it done.
func (cn *conn) ref(m Message) *orchestration.ChannelMessageRef {
	return &orchestration.ChannelMessageRef{Channel: cn.name, MessageID: m.ID}
}

// said is what a message's handling says at the service, its notices and
// marks, sent once the message is done; done says the handling's own write
// marked it done.
type said struct {
	sends []func(context.Context)
	done  bool
}

// notice is a notice to a chat, sent once the message is done.
func (s *said) notice(cn *conn, chatID, text string) {
	s.sends = append(s.sends, func(ctx context.Context) { cn.notice(ctx, chatID, text) })
}

// then is anything else said at the service, done once the message is done.
func (s *said) then(f func(context.Context)) {
	s.sends = append(s.sends, f)
}

func (s *said) send(ctx context.Context) {
	for _, f := range s.sends {
		f(ctx)
	}
}

// handled handles a kept message: who may send it, then what it is.
func (cn *conn) handled(ctx context.Context, out *said, id string, in received) error {
	ch, err := cn.all.store.Channel(ctx, cn.name)
	if errors.Is(err, orchestration.ErrNotFound) || (err == nil && !ch.Enabled) {
		return nil // A Channel that was switched off or removed takes nothing and says nothing.
	}

	if err != nil {
		return err
	}

	switch {
	case in.Menu != nil:
		return cn.menued(ctx, out, ch, id, *in.Menu)
	case !in.Message.Direct:
		return cn.inGroup(ctx, out, ch, *in.Message, in.At)
	default:
		return cn.direct(ctx, out, ch, *in.Message)
	}
}
