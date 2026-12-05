package channels

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
)

// waiting is a message of a person the Bot has not answered.
type waiting struct {
	message string
	unmark  func(context.Context) error
}

// awaits records a person's message as waiting for a reply, before the Bot is
// given it: an answer that comes at once still quotes it (issue #377).
func (r *relay) awaits(messageID string) {
	r.mu.Lock()
	r.waiting = append(r.waiting, waiting{message: messageID})
	r.mu.Unlock()
}

// asked marks a message that awaits a reply as being worked on. When the
// reply came while the mark was being put, the mark is taken off again.
func (r *relay) asked(ctx context.Context, messageID string) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	// A mark that cannot be put (the app lacks the scope) costs the person only the mark.
	unmark, err := r.conn.Mark(ctx, messageID, MarkWorking)
	if err != nil {
		r.failed(ctx, "marking a message as being worked on", err)

		return
	}

	r.mu.Lock()

	kept := false

	for i := range r.waiting {
		if r.waiting[i].message == messageID {
			r.waiting[i].unmark, kept = unmark, true

			break
		}
	}

	r.mu.Unlock()

	if kept {
		return
	}

	if err := unmark(ctx); err != nil {
		r.failed(ctx, "taking a mark off a message", err)
	}
}

// forget drops a message that was never given to the Bot.
func (r *relay) forget(messageID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.waiting = slices.DeleteFunc(r.waiting, func(w waiting) bool { return w.message == messageID })
}

// replyTo is the oldest message that waits for a reply, which the next reply
// answers.
func (r *relay) replyTo() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.waiting) == 0 {
		return ""
	}

	return r.waiting[0].message
}

// settle takes the mark off every message that waited: the reply is there,
// or the Bot stopped. With failed, the last one is marked as failed.
func (r *relay) settle(ctx context.Context, failed bool) {
	r.mu.Lock()
	waited := r.waiting
	r.waiting = nil
	r.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	for i, w := range waited {
		if w.unmark != nil {
			if err := w.unmark(ctx); err != nil {
				r.failed(ctx, "taking a mark off a message", err)
			}
		}

		if failed && i == len(waited)-1 {
			if _, err := r.conn.Mark(ctx, w.message, MarkFailed); err != nil {
				r.failed(ctx, "marking a message as failed", err)
			}
		}
	}
}

// artifacts names under a reply the artifacts the Bot showed in the chat since its last reply (issue #402, row
// 12), as OpenMausBot gives a channel without a web view a page's text fallback: each by its title, a link to it on
// the web where the reply may link there. A chat at a service shows no page, so the owner opens it there. "" when
// there are none.
func (r *relay) artifacts(ctx context.Context, seq int64) string {
	list, err := r.all.store.ArtifactsBeforeReply(ctx, r.chat.ChatID, seq)
	if err != nil {
		r.failed(ctx, "reading the chat's artifacts", err)

		return ""
	}

	if len(list) == 0 {
		return ""
	}

	link := r.all.webURL != "" && !r.chat.Group && r.webLink(ctx)

	var b strings.Builder

	b.WriteString("\n")

	for _, a := range list {
		title := strings.NewReplacer("[", "(", "]", ")").Replace(a.Title)
		if link {
			fmt.Fprintf(&b, "\n📎 [%s](%s/artifacts/%s)", title, r.all.webURL, a.ID)
		} else {
			fmt.Fprintf(&b, "\n📎 %s", title)
		}
	}

	return b.String()
}

// webLink says the Channel's replies end with a link to the web client. The
// Channel is read at each reply, so the owner's switch counts from the next
// one; a Channel that cannot be read goes without the link.
func (r *relay) webLink(ctx context.Context) bool {
	ch, err := r.all.store.Channel(ctx, r.chat.Channel)

	return err == nil && ch.WebLink
}

// finish ends the reply being written with its final text, or sends the text
// as a reply of its own. A text longer than a message of the service shows
// goes on in further replies, as OpenClaw and Hermes split one (MemoryOS
// cuts it). The files the text asks for follow it (issue #312). With no
// reply, no text and no file it does nothing.
func (r *relay) finish(ctx context.Context, text string) {
	reply, replyTo := r.reply, r.replyTo()

	r.reply, r.shown, r.status = nil, "", ""
	r.text.Reset()

	text, files := mediaOf(text)
	defer r.attach(ctx, files)

	if strings.TrimSpace(text) == "" {
		switch {
		case reply == nil:
			return
		case len(files) > 0:
			// A reply that showed what a tool did, for one that is only files: it ends naming them.
			names := make([]string, 0, len(files))
			for _, f := range files {
				names = append(names, shownName(f))
			}

			text = strings.Join(names, "\n")
		default:
			text = "(no answer)"
		}
	}

	parts := split(text, r.cn.caps.MaxText)
	// A group's reply has no link: its conversation goes on in the group, and only the owner opens the web
	// client (MemoryOS, ChannelInboundService: a group answer has no closing line). A Channel for other people
	// has it switched off (owner, 2026-11-13).
	if r.all.webURL != "" && !r.chat.Group && r.webLink(ctx) {
		parts[len(parts)-1] += "\n\n[Open in Hypomnema](" + r.all.webURL + "/chats/" + r.chat.ChatID + ")"
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	for i, part := range parts {
		if i > 0 || reply == nil {
			opened, sentTo, err := r.conn.OpenReply(ctx, r.chat.ExternalChatID, replyTo, part)
			if err != nil {
				r.failed(ctx, "sending a reply", err)

				return
			}

			r.named(ctx, sentTo)

			reply, replyTo = opened, ""
		}

		if err := reply.Close(ctx, part); err != nil {
			r.failed(ctx, "closing a reply", err)
		}
	}
}

// line sends a line of the control plane as a message of its own, leaving the reply being written, if any, as it
// is.
func (r *relay) line(ctx context.Context, text string) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	reply, sentTo, err := r.conn.OpenReply(ctx, r.chat.ExternalChatID, "", text)
	if err != nil {
		r.failed(ctx, "sending a line", err)

		return
	}

	r.named(ctx, sentTo)

	if err := reply.Close(ctx, text); err != nil {
		r.failed(ctx, "closing a line", err)
	}
}

// named records the chat at the service a reply was sent to, for a direct
// chat kept under the person's id until the service named it (issue #312: a
// press of the menu names no chat). The chat and its relay go by that id
// from then on.
func (r *relay) named(ctx context.Context, sentTo string) {
	old := r.chat.ExternalChatID
	if r.chat.Group || old != r.chat.PersonID || sentTo == "" || sentTo == old {
		return
	}

	if err := r.all.store.RenameChannelChat(ctx, r.chat.Channel, old, sentTo); err != nil {
		r.failed(ctx, "recording the chat the service named", err)

		return
	}

	r.cn.mu.Lock()
	if r.cn.relays[old] == r {
		delete(r.cn.relays, old)
		r.cn.relays[sentTo] = r
	}

	r.chat.ExternalChatID = sentTo
	r.cn.mu.Unlock()
}

func (r *relay) failed(ctx context.Context, doing string, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}

	r.all.logger.WarnContext(ctx, "a channel failed "+doing, slog.String("event", "channels.send_failed"),
		slog.String("channel", r.chat.Channel), slog.String("chat_id", r.chat.ChatID), slog.Any("error", err))
}

// cut is at most a message's worth of a text that is still being written.
func cut(text string, limit int) string {
	r := []rune(text)
	if len(r) <= limit {
		return text
	}

	return strings.TrimSpace(string(r[:limit])) + " …"
}

// split cuts a finished text into parts of at most limit characters, at a
// line's end where there is one in the last fifth of a part.
func split(text string, limit int) []string {
	r := []rune(text)

	var parts []string

	for len(r) > limit {
		at := limit
		for i := limit; i > limit*4/5; i-- {
			if r[i-1] == '\n' {
				at = i

				break
			}
		}

		parts = append(parts, strings.TrimSpace(string(r[:at])))
		r = r[at:]
	}

	return append(parts, string(r))
}
