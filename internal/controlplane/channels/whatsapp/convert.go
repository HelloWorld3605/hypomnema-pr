package whatsapp

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
)

// messageOf reads what the runtime needs of a message, and whether it is one a person sent that has something to
// read: a text, a file, or a voice message. The account's own messages, status updates and channels' posts are
// not (Hermes filters broadcast chats, whatsapp_common.py:258-260), nor reactions, stickers and the protocol's own
// messages, which have nothing to read.
func (c *conn) messageOf(ctx context.Context, e *events.Message) (channels.Message, bool) {
	if true {
		return channels.Message{}, false // STUB: no message is read yet.
	}

	info, msg := e.Info, e.Message
	if msg == nil || info.IsFromMe || info.ID == "" || info.Chat.Server == types.BroadcastServer ||
		info.Chat.Server == types.NewsletterServer {
		return channels.Message{}, false
	}

	m := channels.Message{ID: info.ID, ChatID: info.Chat.ToNonAD().String(), Direct: !info.IsGroup, FromPerson: true}

	var ci *waE2E.ContextInfo

	switch {
	case msg.GetConversation() != "":
		m.Text = msg.GetConversation()
	case msg.GetExtendedTextMessage() != nil:
		m.Text, ci = msg.GetExtendedTextMessage().GetText(), msg.GetExtendedTextMessage().GetContextInfo()
	case msg.GetImageMessage() != nil:
		img := msg.GetImageMessage()
		m.Text, ci = img.GetCaption(), img.GetContextInfo()
		m.Files = []channels.File{{Key: info.ID, Image: true}}
	case msg.GetDocumentMessage() != nil:
		doc := msg.GetDocumentMessage()
		m.Text, ci = doc.GetCaption(), doc.GetContextInfo()
		m.Files = []channels.File{{Key: info.ID, Name: doc.GetFileName()}}
	case msg.GetVideoMessage() != nil:
		video := msg.GetVideoMessage()
		m.Text, ci = video.GetCaption(), video.GetContextInfo()
		m.Files = []channels.File{{Key: info.ID}}
	case msg.GetAudioMessage().GetPTT():
		// A voice note, heard before the Bot reads it; an audio file is a file.
		m.Voice, ci = info.ID, msg.GetAudioMessage().GetContextInfo()
	case msg.GetAudioMessage() != nil:
		m.Files, ci = []channels.File{{Key: info.ID}}, msg.GetAudioMessage().GetContextInfo()
	default:
		return channels.Message{}, false
	}

	m.IsText = strings.TrimSpace(m.Text) != ""
	m.Sender = c.person(ctx, info.Sender, info.SenderAlt)

	for _, raw := range ci.GetMentionedJID() {
		jid, err := types.ParseJID(raw)
		if err != nil || jid.User == "" {
			continue
		}

		// WhatsApp writes a mention in the text as @ and the number, or the LID in a group that hides numbers.
		m.Mentions = append(m.Mentions, channels.Mention{Key: "@" + jid.User, PersonID: c.person(ctx, jid, types.EmptyJID)})
	}

	if ci.GetStanzaID() != "" {
		m.ReplyTo = ci.GetStanzaID()

		if quoted, err := types.ParseJID(ci.GetParticipant()); err == nil && quoted.User != "" {
			m.ReplyToSender = c.person(ctx, quoted, types.EmptyJID)
		}
	}

	c.keep(info.ID, keptMessage{chat: info.Chat.ToNonAD(), sender: info.Sender, msg: msg})

	return m, true
}

// person is the id the runtime knows a person by: their number, <digits>@s.whatsapp.net, which the owner names
// people by and which is their direct chat. A person named by a LID is named by the number the message gives
// beside it (whatsmeow's SenderAlt) or the device has learned; else by the LID. The account itself, by its number
// or its LID, is its number, so that a mention or a reply in a group that hides numbers is still one of it
// (OpenClaw compares the bot's identities, on-message.ts:436-439; Hermes its bot ids, whatsapp_common.py:221-238).
func (c *conn) person(ctx context.Context, jid, alt types.JID) string {
	jid, alt = jid.ToNonAD(), alt.ToNonAD()
	pn, lid := c.client.Own()

	if same(jid, pn.ToNonAD()) || same(jid, lid.ToNonAD()) {
		return pn.ToNonAD().String()
	}

	if jid.Server == types.HiddenUserServer {
		if alt.Server == types.DefaultUserServer && alt.User != "" {
			return alt.String()
		}

		if number, err := c.client.PNOf(ctx, jid); err == nil && number.User != "" {
			return number.ToNonAD().String()
		}
	}

	return jid.String()
}

// The Markdown a Bot writes, in WhatsApp's own marks: **bold** and __bold__ as *bold*, ~~struck~~ as ~struck~, a
// heading as a bold line and [a link](url) as "a link (url)", code kept as it is. It is Hermes' format_message
// (gateway/platforms/whatsapp_common.py:281-300, MIT), without its italic rule, which needs look-arounds Go's
// regexp has not.
var (
	codeFence    = regexp.MustCompile("(?s)```.*?```")
	codeSpan     = regexp.MustCompile("`[^`\n]+`")
	boldStars    = regexp.MustCompile(`\*\*(.+?)\*\*`)
	boldLines    = regexp.MustCompile(`__(.+?)__`)
	struck       = regexp.MustCompile(`~~(.+?)~~`)
	heading      = regexp.MustCompile(`(?m)^#{1,6}\s+(.+)$`)
	markdownLink = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
)

// formatted is a text in WhatsApp's marks.
func formatted(text string) string {
	var kept []string

	stash := func(re *regexp.Regexp, s string) string {
		return re.ReplaceAllStringFunc(s, func(code string) string {
			kept = append(kept, code)

			return "\x00" + strconv.Itoa(len(kept)-1) + "\x00"
		})
	}

	out := stash(codeSpan, stash(codeFence, text))
	out = boldStars.ReplaceAllString(out, "*$1*")
	out = boldLines.ReplaceAllString(out, "*$1*")
	out = struck.ReplaceAllString(out, "~$1~")
	out = heading.ReplaceAllStringFunc(out, func(line string) string {
		inner := strings.TrimSpace(heading.FindStringSubmatch(line)[1])
		for len(inner) > 1 && strings.HasPrefix(inner, "*") && strings.HasSuffix(inner, "*") {
			inner = strings.TrimSpace(inner[1 : len(inner)-1])
		}

		return "*" + inner + "*"
	})
	out = markdownLink.ReplaceAllString(out, "$1 ($2)")

	for i, code := range kept {
		out = strings.Replace(out, "\x00"+strconv.Itoa(i)+"\x00", code, 1)
	}

	return out
}
