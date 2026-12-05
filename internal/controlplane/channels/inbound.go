package channels

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

// speakerLength is the most characters of the name that labels a
// sender's message (MemoryOS, ChannelInboundService.ASKER_LENGTH), and of
// a menu item's key.
const speakerLength = 64

func (cn *conn) menued(ctx context.Context, out *said, ch channelstore.Channel, id string, p MenuPress) error {
	known, err := cn.directChat(ctx, p.Operator)
	if err != nil {
		return err
	}

	// The presser is taken as a member of the app's organization, which the event names: the app is a custom
	// app of that organization, which nobody outside it can open, and OpenClaw makes no check either (owner,
	// 2026-11-13). The Channel's mode still decides, as for a typed message. A person whose direct chat is not
	// known yet is answered by their id, and the service's answer names the chat (OpenClaw answers a press to
	// user:<open_id>).
	chatID := known
	if chatID == "" {
		chatID = p.Operator
	}

	return cn.direct(ctx, out, ch, Message{
		ID: id, ChatID: chatID, Direct: true, Text: commandMenu + " " + speaker(p.Key), IsText: true,
		Sender: p.Operator, FromPerson: true, SenderOrg: p.Org, Org: p.Org, Menu: true,
	})
}

// directChat is the id of the direct chat a person has with the bot, which a
// press of the menu does not name: the one they wrote in before, the
// person's id while the service has not named it, or none.
func (cn *conn) directChat(ctx context.Context, personID string) (string, error) {
	chats, err := cn.all.store.ChannelChats(ctx, cn.name)
	if err != nil {
		return "", err
	}

	for _, c := range chats {
		if !c.Group && c.PersonID == personID {
			return c.ExternalChatID, nil
		}
	}

	return "", nil
}

// direct handles a direct message that was taken: who may send it, then what
// it is.
func (cn *conn) direct(ctx context.Context, out *said, ch channelstore.Channel, m Message) error {
	store := cn.all.store

	if refusal := cn.refusal(ctx, ch, m); refusal != "" {
		cn.all.logger.InfoContext(ctx, "a message was refused", slog.String("event", "channels.refused"),
			slog.String("channel", cn.name), slog.String("sender", m.Sender), slog.String("reason", refusal))
		out.notice(cn, m.ChatID, refusal)

		return nil
	}

	recorder, voice := cn.voice(m)

	if !voice && !readable(m) {
		out.notice(cn, m.ChatID, noticeTextOnly)

		return nil
	}

	// The owner's reply to a question's card is his answer in his own words, not a message for the Bot.
	if !voice && m.Sender == ch.OwnerID && m.ReplyTo != "" {
		if card, err := store.QuestionCardByMessage(ctx, cn.name, m.ReplyTo); err == nil {
			// The answer marks the reply done in its own write: once the card is closed, a reply handled again
			// would no longer be taken as an answer and would go to the Bot.
			a, ok := cn.replyAnswer(ctx, card.QuestionID, m.Text)
			if !ok {
				out.notice(cn, m.ChatID, a.Text)

				return nil
			}

			said, err := cn.answer(ctx, card.QuestionID, a, cn.ref(m))
			if errors.Is(err, orchestration.ErrChannelMessageDone) {
				return errHandled
			}

			out.done = err == nil
			out.notice(cn, m.ChatID, said)

			return nil
		}
	}

	switch strings.ToLower(strings.TrimSpace(m.Text)) {
	case commandNew:
		return cn.startOver(ctx, out, m, "")
	case commandStop:
		return cn.stop(ctx, out, m)
	}

	title, name := "", ""

	var sender *orchestration.ChatSender

	if m.Sender != ch.OwnerID {
		name = cn.nameOf(ctx, m.Sender)
		title = cn.caps.Platform + ": " + name
		sender = &orchestration.ChatSender{ID: m.Sender, Name: name}
	}

	chat, err := store.ChannelChatFor(ctx, cn.name, m.ChatID, m.Sender, title)
	if err != nil {
		return err
	}

	body := m.Text
	if voice {
		// A voice message is heard before the Bot reads it (issue #723), on the chat's key.
		body = cn.heard(ctx, recorder, chat.ChatID, m)
	}

	// The files it carries are kept in the chat's attachments before the Bot reads it (issue #829).
	files, unread := cn.received(ctx, chat.Bot, chat.ChatID, m)
	body = withUnread(body, unread)

	text := body

	if sender != nil {
		// Someone the owner let in may give work, and is named: the name is a label of the message, not an
		// instruction, as OpenClaw and MemoryOS fence a sender's name.
		platform := cn.caps.Platform
		text = fmt.Sprintf("[%s message from %s, who is not the owner. Questions for approval go to the owner.]\n%s",
			platform, name, defuseLabels(body, platform))
	}

	return cn.deliver(ctx, out, m, chat, text, files, sender)
}

// voice says whether a message is a voice message the Channels can hear:
// its Conn reads recordings and a Hearer was given.
func (cn *conn) voice(m Message) (Recorder, bool) {
	if m.Voice == "" || cn.all.hearer == nil {
		return nil, false
	}

	recorder, ok := cn.conn.(Recorder)

	return recorder, ok
}

// heard is what the Bot reads of a voice message: its transcript, or why
// there is none, in the Hearer's words.
// The download has its own bound, mediaTimeout; the transcription is heard
// with the message's own context, which the speech service bounds itself
// (speech.Service.Transcribe, 35 minutes), not the download's, which has
// ended by then (review of #792).
func (cn *conn) heard(ctx context.Context, recorder Recorder, chatID string, m Message) string {
	download, cancel := context.WithTimeout(ctx, mediaTimeout)
	recording, err := recorder.Recording(download, m.ID, m.Voice, MaxVoiceBytes)

	cancel()

	if err != nil {
		cn.all.logger.WarnContext(ctx, "a voice message could not be downloaded",
			slog.String("event", "channels.voice_failed"), slog.String("channel", cn.name),
			slog.String("message_id", m.ID), slog.Any("error", err))
	}

	return cn.all.hearer.Hear(ctx, chatID, recording, err)
}

// deliver gives a person's message to the Bot of its chat and marks it as
// being worked on, with the files it carried, kept in the chat's attachments
// (issue #829). sender is who wrote it when it is not the Channel's owner.
// The message is marked done in the write that puts it in the chat (issue
// #1171), so it is put there once.
func (cn *conn) deliver(ctx context.Context, out *said, m Message, chat channelstore.ChannelChat, text string,
	files []orchestration.ChatAttachment, sender *orchestration.ChatSender,
) error {
	store := cn.all.store

	cn.mu.Lock()
	r := cn.relayLocked(ctx, chat)
	cn.mu.Unlock()

	busy := cn.all.coord.Working(chat.ChatID)

	// A press of the menu has no message to quote or mark as being worked on.
	if !m.Menu {
		r.awaits(m.ID)
	}

	// A message written while pi works waits in the chat's queue until the turn settles (issue #497).
	if _, _, err := store.SendOwnerMessage(ctx, chat.ChatID,
		orchestration.NewChatMessage{
			Role: orchestration.ChatOwner, Text: text, Attachments: files, Sender: sender, Via: orchestration.ChatViaChannel,
			From: cn.ref(m),
		},
		busy); err != nil {
		r.forget(m.ID)

		if errors.Is(err, orchestration.ErrChannelMessageDone) {
			return errHandled
		}

		return err
	}

	out.done = true

	switch {
	case !cn.all.coord.Enabled():
		// Nothing will answer it, so no reply quotes it.
		r.forget(m.ID)
		out.notice(cn, m.ChatID, fmt.Sprintf(noticeNoAnswer, botName(ctx, store, chat.Bot)))

		return nil
	case busy:
		// The message waits for the turn that is running, and the person is told, as Hermes tells one who
		// writes while it works.
		out.notice(cn, m.ChatID, fmt.Sprintf(noticeQueued, botName(ctx, store, chat.Bot)))
	}

	if !m.Menu {
		out.then(func(ctx context.Context) { r.asked(ctx, m.ID) })
	}

	return nil
}

// startOver is /new: the next message in the service's chat starts a new chat with
// the Channel's Bot, titled title. The /new is marked done in the write that
// starts the chat over, so it starts it over once.
func (cn *conn) startOver(ctx context.Context, out *said, m Message, title string) error {
	reset, err := cn.restart(ctx, m.ChatID, title, cn.ref(m))
	if errors.Is(err, orchestration.ErrChannelMessageDone) {
		return errHandled
	}

	if err != nil {
		return err
	}

	out.done = reset
	out.notice(cn, m.ChatID, noticeNew)

	return nil
}

// restart gives a chat at the service a new chat with the Channel's Bot, and
// relays that one, and says whether it did: a chat at the service with no chat
// yet needs none. from, when set, is the message marked done in the same
// write.
func (cn *conn) restart(ctx context.Context, externalChatID, title string, from *orchestration.ChannelMessageRef,
) (bool, error) {
	chat, err := cn.all.store.ResetChannelChat(ctx, cn.name, externalChatID, title, from)
	if errors.Is(err, orchestration.ErrNotFound) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	cn.mu.Lock()
	if old := cn.relays[externalChatID]; old != nil {
		old.stop()
		delete(cn.relays, externalChatID)
	}

	cn.relayLocked(ctx, chat)
	cn.mu.Unlock()

	return true, nil
}

// stop is /stop: the Bot stops the turn it is running in the person's chat.
// The server ends that turn with a stopped row, which closes its card as
// stopped, not as failed.
func (cn *conn) stop(ctx context.Context, out *said, m Message) error {
	cn.mu.Lock()
	r := cn.relays[m.ChatID]
	cn.mu.Unlock()

	if r == nil || !cn.all.coord.Working(r.chat.ChatID) {
		out.notice(cn, m.ChatID, noticeIdle)

		return nil
	}

	// Telling pi to stop is no write the mark can join, so the /stop is marked done first: handled again after a
	// stop or a failure, it would stop a turn that began after it. A mark that fails is tried again.
	done, err := cn.all.store.FinishChannelMessage(ctx, cn.name, m.ID)
	if err != nil {
		return err
	}

	if !done {
		return errHandled
	}

	out.done = true

	if err := cn.all.coord.Abort(ctx, r.chat.ChatID); err != nil {
		cn.all.logger.WarnContext(ctx, "a turn was not stopped", slog.String("event", "channels.take_failed"),
			slog.String("channel", cn.name), slog.String("message_id", m.ID), slog.Any("error", err))
		out.notice(cn, m.ChatID, noticeFailed)

		return nil
	}

	out.notice(cn, m.ChatID, noticeStopped)

	return nil
}

// refusal says why a sender may not talk through the Channel in a direct
// message, or nothing when they may.
func (cn *conn) refusal(ctx context.Context, ch channelstore.Channel, m Message) string {
	// A custom app belongs to one organization, which every event names (MemoryOS, rule 2). In a group the
	// check is not made: there everyone is every member of the group (owner, 2026-11-12). A service with no
	// organization (WhatsApp) leaves it to the mode alone (OpenClaw's dmPolicy).
	if cn.caps.Organization && (m.SenderOrg == "" || m.SenderOrg != m.Org) {
		return fmt.Sprintf(noticeOutsider, cn.caps.Platform)
	}

	return cn.refusalOf(ctx, ch, m.Sender)
}

// refusalOf says why the Channel's mode does not let a sender ask, or
// nothing when it does: the same choice in a direct message and, for each
// sender, in a group.
func (cn *conn) refusalOf(ctx context.Context, ch channelstore.Channel, sender string) string {
	if sender == ch.OwnerID {
		return ""
	}

	switch ch.Mode {
	case channelstore.ChannelEveryone:
		return ""
	case channelstore.ChannelAllowlist:
		if _, err := cn.all.store.ChannelPerson(ctx, cn.name, sender); err == nil {
			return ""
		}

		return noticeAllowlist
	default:
		return noticeOwnerOnly
	}
}

// nameOf is how a sender is named to the Bot: the name the owner added them
// under, else their name at the service, else their id. It is a label, so it
// is cut to a plain name that cannot pass for an instruction or end the
// label.
func (cn *conn) nameOf(ctx context.Context, personID string) string {
	if p, err := cn.all.store.ChannelPerson(ctx, cn.name, personID); err == nil {
		if name := speaker(p.Name); name != "" {
			return name
		}
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	if name, err := cn.conn.NameOf(ctx, personID); err == nil {
		if name := speaker(name); name != "" {
			return name
		}
	}

	return speaker(personID)
}

// speaker is a name as a label of a message: brackets, control characters
// and runs of white space become one space, and it is cut to a sane length
// (MemoryOS, ChannelInboundService.asked).
func speaker(name string) string {
	name = strings.Map(func(r rune) rune {
		switch {
		case r == '[' || r == ']' || unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return ' '
		default:
			return r
		}
	}, name)
	name = strings.Join(strings.Fields(name), " ")

	if r := []rune(name); len(r) > speakerLength {
		name = strings.TrimSpace(string(r[:speakerLength]))
	}

	return name
}

func (cn *conn) notice(ctx context.Context, chatID, text string) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	if err := cn.conn.Notice(ctx, chatID, text); err != nil {
		cn.all.logger.WarnContext(ctx, "a notice was not sent", slog.String("event", "channels.notice_failed"),
			slog.String("channel", cn.name), slog.Any("error", err))
	}
}
