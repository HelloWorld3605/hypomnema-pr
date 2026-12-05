package channels

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

const (
	// updateEvery is the least time between two updates of a reply: Lark
	// allows five a second on one card (MemoryOS, from Lark's limits).
	updateEvery = 500 * time.Millisecond
	// closeAfter is how long a reply waits for its kept message once the
	// Bot stopped working, before it is closed with what was shown.
	closeAfter = 5 * time.Second
	// statusPreview is how much of a tool's arguments its status line shows.
	statusPreview = 60
)

// relayLocked starts sending a chat's replies to its chat at the service,
// once, and returns what sends them.
func (cn *conn) relayLocked(ctx context.Context, chat channelstore.ChannelChat) *relay {
	if r, running := cn.relays[chat.ExternalChatID]; running {
		return r
	}

	ctx, stop := context.WithCancel(ctx)
	r := &relay{all: cn.all, cn: cn, conn: cn.conn, chat: chat, sent: chat.SentSeq, stop: stop}
	cn.relays[chat.ExternalChatID] = r

	go r.run(ctx)

	return r
}

// relay sends what the Bot says in one chat to its chat at the service. The
// text as it is written comes from the supervisor's live frames and fills a
// reply; the kept message that follows is what the reply ends as, so a frame
// that was lost changes nothing (the web client is put right the same way).
type relay struct {
	all  *Channels
	cn   *conn
	conn Conn
	chat channelstore.ChannelChat
	stop context.CancelFunc
	// sent is the last kept message that was sent.
	sent int64
	// frames is the Bot's live frames of the chat.
	frames <-chan coordinator.Frame

	// The reply being written, the text the Bot wrote, what a tool that runs
	// is doing, what the reply shows and when it was last updated.
	reply   Reply
	text    strings.Builder
	status  string
	shown   string
	updated time.Time

	mu sync.Mutex
	// waiting are the person's messages that have no reply yet, with what
	// takes off the mark that says the Bot works on each.
	waiting []waiting
}

// stopped closes the reply of a turn the person stopped: with the text it had
// and a line that says so. With no reply and no text the notice that answered
// /stop has said it.
func (r *relay) stopped(ctx context.Context, text string) {
	text = strings.TrimSpace(text)

	switch {
	case text != "":
		text += "\n\n" + noticeStopped
	case r.reply != nil:
		text = noticeStopped
	}

	r.finish(ctx, text)
}

func (r *relay) run(ctx context.Context) {
	frames, stop := r.all.coord.Watch(r.chat.ChatID)
	defer stop()

	r.frames = frames

	wake := r.all.store.Subscribe(ctx)

	var closing <-chan time.Time

	r.kept(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case f := <-frames:
			if r.frame(ctx, f) {
				closing = time.After(closeAfter)
			}
		case <-wake:
			r.kept(ctx)
		case <-closing:
			closing = nil

			// The Bot stopped and kept no reply: what was written stays, and nothing waits any more.
			r.finish(ctx, r.text.String())
			r.settle(ctx, false)
		}
	}
}

// frame handles one live frame and says whether the Bot stopped, so
// that a reply still open is closed soon if no kept one comes.
func (r *relay) frame(ctx context.Context, f coordinator.Frame) bool {
	data, _ := f.Data.(map[string]any)

	switch f.Event {
	case coordinator.FrameReset:
		// A new reply begins. The coordinator keeps a reply before it begins the next one, so the reply being
		// written ends with its kept message and what goes under it (its artifacts), not with what was written:
		// ended so, the kept reply would come again as a reply of its own (#443). A reply that shows only what a
		// tool did is kept for the next one.
		if strings.TrimSpace(r.text.String()) != "" {
			r.keep(ctx)
		}

		if strings.TrimSpace(r.text.String()) != "" {
			r.finish(ctx, r.text.String())
		}

		r.status = ""
	case coordinator.FrameDelta:
		if data["kind"] == "text" {
			added, _ := data["delta"].(string)
			r.text.WriteString(added)
			r.show(ctx, false)
		}
	case coordinator.FrameTool:
		// What a tool that runs is doing, under the text, as Hermes and OpenClaw show progress, as much as the Bot's
		// tool display shows (issue #441): nothing when off, its name when on, the start of its arguments when full.
		// A setting that cannot be read shows nothing.
		display, err := r.all.store.ChatToolDisplay(ctx, r.chat.ChatID)
		if err != nil {
			display = orchestration.ToolsOff
		}

		shown, ok := coordinator.ShownFrame(display, f)
		if !ok {
			return false
		}

		data, _ = shown.Data.(map[string]any)
		r.status = ""
		if data["phase"] == "start" {
			r.status = statusOf(data)
		}

		r.show(ctx, true)
	case coordinator.FrameState:
		return data["working"] == false
	}

	return false
}

// statusOf is the line a running tool shows: its name and the start of its
// arguments.
func statusOf(data map[string]any) string {
	name, _ := data["name"].(string)
	if name == "" {
		return ""
	}

	preview := ""
	if raw, ok := data["args"].(json.RawMessage); ok {
		preview = string(raw)
	} else if raw, err := json.Marshal(data["args"]); err == nil && string(raw) != "null" {
		preview = string(raw)
	}

	preview = strings.Join(strings.Fields(preview), " ")
	if r := []rune(preview); len(r) > statusPreview {
		preview = string(r[:statusPreview]) + "…"
	}

	if preview == "" {
		return "⚡ " + name
	}

	return "⚡ " + name + ": " + preview
}

// show brings the reply up to what the Bot wrote and is doing: it
// opens the reply with the first thing to show, and updates it at most twice
// a second unless now is set.
func (r *relay) show(ctx context.Context, now bool) {
	written, _ := mediaOf(r.text.String())
	body := cut(written, r.cn.caps.MaxText)

	switch {
	case r.status != "" && strings.TrimSpace(body) != "":
		body += "\n\n" + r.status
	case r.status != "":
		body = r.status
	case strings.TrimSpace(body) != "":
		body += writing
	default:
		return
	}

	if body == r.shown {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	if r.reply == nil {
		reply, sentTo, err := r.conn.OpenReply(ctx, r.chat.ExternalChatID, r.replyTo(), body)
		if err != nil {
			r.failed(ctx, "opening a reply", err)

			return
		}

		r.named(ctx, sentTo)

		r.reply, r.shown, r.updated = reply, body, r.all.now()

		return
	}

	if !now && r.all.now().Sub(r.updated) < updateEvery {
		return
	}

	if err := r.reply.Update(ctx, body); err != nil {
		r.failed(ctx, "updating a reply", err)
	}

	r.shown, r.updated = body, r.all.now()
}

// kept sends the Bot's kept messages that were not sent yet: each
// ends the reply being written, or is a reply of its own when none is.
func (r *relay) kept(ctx context.Context) {
	for {
		msgs, err := r.all.store.ListChatMessages(ctx, r.chat.ChatID, r.sent, orchestration.ChatPageDefault)
		if err != nil || len(msgs) == 0 {
			return
		}

		// A reply is kept after its last piece was written, but the two arrive on their own channels. Every
		// piece of a reply that was just read is already waiting, so it is taken first: a piece taken after
		// its reply would open a reply nothing closes. A reset among them ends the reply before it with its own
		// kept message (frame), so each reply ends once, with its own text (#443).
		for pending := true; pending; {
			select {
			case f := <-r.frames:
				r.frame(ctx, f)
			default:
				pending = false
			}
		}

		sent := r.sent
		r.send(ctx, slices.DeleteFunc(msgs, func(m orchestration.ChatMessage) bool { return m.Seq <= sent }), false)

		if err := r.all.store.MarkChannelSent(ctx, r.chat.ExternalChatID, r.sent); err != nil {
			r.failed(ctx, "recording what was sent", err)

			return
		}
	}
}

// keep ends the reply being written with its kept message when a reset begins the next reply. That message is
// the first not sent that ends a reply: the coordinator keeps each reply before it begins the next, and the
// ones after it belong to replies whose frames were not read yet.
func (r *relay) keep(ctx context.Context) {
	msgs, err := r.all.store.ListChatMessages(ctx, r.chat.ChatID, r.sent, orchestration.ChatPageDefault)
	if err != nil || len(msgs) == 0 {
		return
	}

	r.send(ctx, msgs, true)

	if err := r.all.store.MarkChannelSent(ctx, r.chat.ExternalChatID, r.sent); err != nil {
		r.failed(ctx, "recording what was sent", err)
	}
}

// send ends a reply, or sends one, for each kept message; with one, it stops after the first that ends a reply.
func (r *relay) send(ctx context.Context, msgs []orchestration.ChatMessage, one bool) {
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		ended := true

		switch {
		case m.Role == orchestration.ChatCoordinator && strings.TrimSpace(m.Text) != "" &&
			i+1 < len(msgs) && msgs[i+1].Kind == orchestration.ChatStopped:
			// What a turn the person stopped had written is kept together with its stopped row (coordinator
			// keepReply): the reply closes with it and says it was stopped.
			r.stopped(ctx, m.Text)
			r.settle(ctx, false)

			i++
			m = msgs[i]
		case m.Role == orchestration.ChatCoordinator && strings.TrimSpace(m.Text) != "":
			r.finish(ctx, m.Text+r.artifacts(ctx, m.Seq))
			r.settle(ctx, false)
		case m.Kind == orchestration.ChatStopped:
			// The server recorded that the person stopped the turn: it was stopped, not failed.
			r.stopped(ctx, r.text.String())
			r.settle(ctx, false)
		case m.Kind == orchestration.ChatContinued:
			// The control plane restarted and the Bot goes on with the turn a restart cut (issue #716): the person
			// is told, and the message the Bot works on still waits for its reply.
			r.line(ctx, m.Text)

			ended = false
		case m.Kind == orchestration.ChatCut:
			// A restart cut the turn and it is not continued: the person is told, and the message is not worked
			// on any more.
			r.line(ctx, m.Text)
			r.settle(ctx, false)

			ended = false
		case m.Kind == orchestration.ChatFailed:
			// The model's call failed: what was written stays, with a line that says why it stops there
			// (MemoryOS), and the message is marked as failed (Hermes).
			partial := strings.TrimSpace(r.text.String())
			if partial != "" {
				partial += "\n\n"
			}

			r.finish(ctx, partial+fmt.Sprintf(noticeNoReply, botName(ctx, r.all.store, r.chat.Bot)))
			r.settle(ctx, true)
		default:
			ended = false
		}

		r.sent = m.Seq

		if one && ended {
			return
		}
	}
}
