// Package whatsapp is WhatsAppChannel: the Channels of kind whatsapp (issue #2153), a WhatsApp number of the bot's
// own each, linked as a device by QR as the owner's WhatsApp is, beside channels/lark and on the same Channel and Conn
// contract. It is never the owner's number: that is the Integration whatsapp (messaging/whatsapp's Service, its
// session in whatsapp.db), which a Channel neither opens nor changes. A Channel's session is in the Channels' own
// sessions file (messaging/whatsapp's Sessions).
//
// It follows OpenClaw's WhatsApp channel (docs/channels/whatsapp.md, extensions/whatsapp) and Hermes'
// (gateway/platforms/whatsapp_common.py): who may talk is the Channel's mode (dmPolicy), a group answers only when
// the owner switched it on (groupPolicy allowlist, whatsapp.md:302), a mention or a reply to the bot asks it
// (whatsapp.md:310-322, whatsapp_common.py:224-274), a reply is plain text of at most 4000 characters a message
// (textChunkLimit, whatsapp.md:434), and a question is an ordinary message answered in plain text (whatsapp.md:
// 242-246). The runtime's rules are channels'; this package maps whatsmeow's events and sends.
package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging/whatsapp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

// textLimit is the most characters one message carries: OpenClaw's textChunkLimit for WhatsApp
// (docs/channels/whatsapp.md:434); Hermes' MAX_MESSAGE_LENGTH is 4096 (whatsapp_common.py:61).
const textLimit = 4000

// keptMessages is how many messages a connection remembers, to quote, mark and download one (OpenClaw quotes
// only a message it still has cached, whatsapp.md:476). OpenClaw's quoted-message cache keeps 500 entries for 10
// minutes (extensions/whatsapp/src/quoted-message.ts:39-40); this one keeps more and for no set time, as it also
// holds the message a long turn's mark is taken off at its end and the files it downloads.
const keptMessages = 1000

// The marks, as reactions: the eyes OpenClaw acknowledges a message with (messages.ackReaction,
// whatsapp.md:505-509), and a cross for a failure, as the Lark Channel marks one.
const (
	markWorking = "👀"
	markFailed  = "❌"
)

// Client is what a Channel uses of whatsmeow's client for one device: *whatsmeow.Client behind the Sessions, or
// a stand-in in tests.
type Client interface {
	// Connect connects the device; Disconnect lets it go.
	Connect(ctx context.Context) error
	Disconnect()
	AddEventHandler(handler func(evt any))
	// Own is the device's number and its LID, the two ids WhatsApp names the account by.
	Own() (pn, lid types.JID)
	// PNOf is the number of a person WhatsApp names by a LID, when the device has learned it.
	PNOf(ctx context.Context, lid types.JID) (types.JID, error)
	// Name is a person's name as the device knows it, or empty.
	Name(ctx context.Context, person types.JID) string
	// SendMessage sends a message and answers its id.
	SendMessage(ctx context.Context, to types.JID, msg *waE2E.Message) (string, error)
	JoinedGroups(ctx context.Context) ([]*types.GroupInfo, error)
	Upload(ctx context.Context, data []byte, kind whatsmeow.MediaType) (whatsmeow.UploadResponse, error)
	Download(ctx context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error)
}

// Clients opens the client of a Channel's device.
type Clients interface {
	Client(ctx context.Context, device string) (Client, error)
}

// WhatsAppChannel is the Channel of kind whatsapp.
type WhatsAppChannel struct {
	clients Clients
}

var (
	_ channels.Channel    = WhatsAppChannel{}
	_ channels.Recorder   = (*conn)(nil)
	_ channels.Downloader = (*conn)(nil)
)

// New returns the Channel of kind whatsapp, whose devices clients opens.
func New(clients Clients) WhatsAppChannel { return WhatsAppChannel{clients: clients} }

// Kind is whatsapp.
func (WhatsAppChannel) Kind() channels.Kind { return channelstore.KindWhatsApp }

// Capabilities are a WhatsApp chat's: plain messages of 4000 characters, and no organization, so that who may write
// is the Channel's mode alone.
func (WhatsAppChannel) Capabilities() channels.Capabilities {
	return channels.Capabilities{MaxText: textLimit, Platform: "WhatsApp", GroupContext: true, TextChoices: true}
}

// Open makes the connection of the Channel's device; it has no secret, its keys being in the sessions file.
func (c WhatsAppChannel) Open(ctx context.Context, channel channelstore.Channel, _ string) (channels.Conn, error) {
	if c.clients == nil {
		return nil, errors.New("this control plane links no WhatsApp channel")
	}

	client, err := c.clients.Client(ctx, channel.AppID)
	if err != nil {
		return nil, err
	}

	return &conn{client: client, kept: map[string]keptMessage{}}, nil
}

// conn is a Channel's device, connected once it listens.
type conn struct {
	client Client

	mu sync.Mutex
	// kept are the messages seen and sent lately, by id, and order the ids, the oldest first.
	kept  map[string]keptMessage
	order []string
}

// keptMessage is what quoting, marking or downloading a message needs of it.
type keptMessage struct {
	chat, sender types.JID
	msg          *waE2E.Message
}

func (c *conn) keep(id string, k keptMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.kept[id]; !ok {
		c.order = append(c.order, id)
	}

	c.kept[id] = k

	for len(c.order) > keptMessages {
		delete(c.kept, c.order[0])
		c.order = c.order[1:]
	}
}

func (c *conn) lookup(id string) (keptMessage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	k, ok := c.kept[id]

	return k, ok
}

// Listen connects the device and gives each message a person sent, and the groups it joins and leaves, to on. A
// connection that fails is let go of, so that the next attempt is the only client of the device.
func (c *conn) Listen(ctx context.Context, on channels.Events) error {
	c.client.AddEventHandler(func(evt any) {
		switch e := evt.(type) {
		case *events.Message:
			if m, ok := c.messageOf(ctx, e); ok {
				on.Message(m)
			}
		case *events.JoinedGroup:
			if on.Joined != nil {
				on.Joined(channels.Group{ChatID: e.JID.String(), Name: e.Name})
			}
		case *events.GroupInfo:
			if on.Left != nil && c.leftIn(e) {
				on.Left(e.JID.String())
			}
		}
	})

	if err := c.client.Connect(ctx); err != nil {
		c.client.Disconnect()

		return fmt.Errorf("connecting the WhatsApp number: %w", err)
	}

	return nil
}

// leftIn says whether a group's change took the account out of it.
func (c *conn) leftIn(e *events.GroupInfo) bool {
	pn, lid := c.client.Own()

	for _, who := range e.Leave {
		if same(who, pn) || same(who, lid) {
			return true
		}
	}

	return false
}

// same says whether two ids name one account, whatever device.
func same(a, b types.JID) bool {
	return a.User != "" && a.User == b.User && a.Server == b.Server
}

// Self is the account's number, by which the runtime knows a mention of it or a reply to it.
func (c *conn) Self(context.Context) (string, error) {
	pn, _ := c.client.Own()
	if pn.User == "" {
		return "", whatsapp.ErrNotLinked
	}

	return pn.ToNonAD().String(), nil
}

// Groups lists the groups the number is in.
func (c *conn) Groups(ctx context.Context) ([]channels.Group, error) {
	joined, err := c.client.JoinedGroups(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the WhatsApp groups: %w", err)
	}

	out := make([]channels.Group, 0, len(joined))
	for _, g := range joined {
		if g != nil {
			out = append(out, channels.Group{ChatID: g.JID.String(), Name: g.Name})
		}
	}

	return out, nil
}

// Notice sends a line as a message.
func (c *conn) Notice(ctx context.Context, chatID, text string) error {
	_, err := c.sendText(ctx, chatID, "", text)

	return err
}

// sendText sends a text, quoting the message replyTo when it is still kept, and answers its id. One no longer kept
// goes as a plain message, as OpenClaw sends a reply whose original is not cached (whatsapp.md:476).
func (c *conn) sendText(ctx context.Context, chatID, replyTo, text string) (string, error) {
	chat, err := chatOf(chatID)
	if err != nil {
		return "", err
	}

	text = formatted(text)
	msg := &waE2E.Message{Conversation: new(text)}

	if quoted, ok := c.lookup(replyTo); ok && replyTo != "" {
		msg = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: new(text),
			ContextInfo: &waE2E.ContextInfo{
				StanzaID: new(replyTo), Participant: new(quoted.sender.ToNonAD().String()), QuotedMessage: quoted.msg,
			},
		}}
	}

	id, err := c.client.SendMessage(ctx, chat, msg)
	if err != nil {
		return "", fmt.Errorf("sending a WhatsApp message: %w", err)
	}

	pn, _ := c.client.Own()
	c.keep(id, keptMessage{chat: chat, sender: pn, msg: msg})

	return id, nil
}

// chatOf reads a chat's id.
func chatOf(chatID string) (types.JID, error) {
	chat, err := types.ParseJID(chatID)
	if err != nil || chat.User == "" {
		return types.JID{}, fmt.Errorf("%q is not a WhatsApp chat", chatID)
	}

	return chat, nil
}

// SendFile sends a file: an image as an image, anything else as a document with its name, as OpenClaw sends
// images and documents (whatsapp.md:440-447).
func (c *conn) SendFile(ctx context.Context, chatID string, a channels.Attachment) error {
	chat, err := chatOf(chatID)
	if err != nil {
		return err
	}

	mime := http.DetectContentType(a.Data)
	image := strings.HasPrefix(mime, "image/") && mime != "image/gif"

	kind := whatsmeow.MediaDocument
	if image {
		kind = whatsmeow.MediaImage
	}

	up, err := c.client.Upload(ctx, a.Data, kind)
	if err != nil {
		return fmt.Errorf("uploading a file to WhatsApp: %w", err)
	}

	size := uint64(len(a.Data))

	var msg *waE2E.Message

	if image {
		msg = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			URL: new(up.URL), DirectPath: new(up.DirectPath), MediaKey: up.MediaKey, Mimetype: new(mime),
			FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: new(size),
		}}
	} else {
		msg = &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
			URL: new(up.URL), DirectPath: new(up.DirectPath), MediaKey: up.MediaKey, Mimetype: new(mime),
			FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: new(size),
			FileName: new(a.Name), Title: new(a.Name),
		}}
	}

	if _, err := c.client.SendMessage(ctx, chat, msg); err != nil {
		return fmt.Errorf("sending a file to WhatsApp: %w", err)
	}

	return nil
}

// reply is a reply sent once, when it ends: a message is not edited as it is written, as Hermes sends a
// platform that edits nothing anew (gateway/platforms/base.py:2602-2608) and OpenClaw's WhatsApp shows no reply
// being written (whatsapp.md:430-437). What the Bot does meanwhile is not shown.
type reply struct {
	conn    *conn
	chat    string
	replyTo string

	once sync.Once
}

// OpenReply opens a reply that is sent when it is closed.
func (c *conn) OpenReply(_ context.Context, chatID, replyTo, _ string) (channels.Reply, string, error) {
	if _, err := chatOf(chatID); err != nil {
		return nil, "", err
	}

	return &reply{conn: c, chat: chatID, replyTo: replyTo}, chatID, nil
}

// Update shows nothing: the reply is sent once.
func (*reply) Update(context.Context, string) error { return nil }

// Close sends the reply's final text, once.
func (r *reply) Close(ctx context.Context, text string) error {
	var err error

	r.once.Do(func() { _, err = r.conn.sendText(ctx, r.chat, r.replyTo, text) })

	return err
}

// SendQuestion sends a card as an ordinary message: its title, its text and its choices in words, answered by a
// reply in plain text, as OpenClaw's WhatsApp asks (whatsapp.md:242-246). The card's id names its chat too, so that
// replacing it after a restart still finds where to say so.
func (c *conn) SendQuestion(ctx context.Context, personID string, card channels.Card) (channels.QuestionRef, error) {
	id, err := c.sendText(ctx, personID, "", cardText(card))
	if err != nil {
		return channels.QuestionRef{}, err
	}

	return channels.QuestionRef{ID: personID + " " + id, MessageID: id}, nil
}

// ReplaceQuestion says how a question ended in a message of its own that quotes it: a message is not edited, as
// Hermes sends anew where a platform edits nothing (base.py:2602-2608).
func (c *conn) ReplaceQuestion(ctx context.Context, ref channels.QuestionRef, card channels.Card,
) (channels.QuestionRef, error) {
	chat, _, ok := strings.Cut(ref.ID, " ")
	if !ok {
		return channels.QuestionRef{}, fmt.Errorf("%q names no WhatsApp message", ref.ID)
	}

	if _, err := c.sendText(ctx, chat, ref.MessageID, cardText(card)); err != nil {
		return channels.QuestionRef{}, err
	}

	ref.Seq++

	return ref, nil
}

// cardText is a card in a message's words.
func cardText(card channels.Card) string {
	parts := []string{"*" + card.Title + "*"}

	if strings.TrimSpace(card.Text) != "" {
		parts = append(parts, card.Text)
	}

	if len(card.Buttons) > 0 {
		lines := make([]string, 0, len(card.Buttons))
		for i, b := range card.Buttons {
			lines = append(lines, fmt.Sprintf("%d. %s", i+1, b.Label))
		}

		parts = append(parts, strings.Join(lines, "\n"))
	}

	if card.Note != "" {
		parts = append(parts, "_"+card.Note+"_")
	}

	return strings.Join(parts, "\n\n")
}

// Mark reacts to a message, and answers what takes the reaction off. A message no longer kept is not marked.
func (c *conn) Mark(ctx context.Context, messageID string, mark channels.Mark) (func(context.Context) error, error) {
	k, ok := c.lookup(messageID)
	if !ok {
		return func(context.Context) error { return nil }, nil
	}

	emoji := markWorking
	if mark == channels.MarkFailed {
		emoji = markFailed
	}

	if err := c.react(ctx, k, messageID, emoji); err != nil {
		return nil, err
	}

	return func(ctx context.Context) error { return c.react(ctx, k, messageID, "") }, nil
}

// react puts an emoji on a message, or takes the account's off with none, keyed as whatsmeow's BuildMessageKey
// keys a message of someone else (send.go:511-524).
func (c *conn) react(ctx context.Context, k keptMessage, id, emoji string) error {
	key := &waCommon.MessageKey{FromMe: new(false), ID: new(id), RemoteJID: new(k.chat.String())}
	if k.chat.Server == types.GroupServer {
		key.Participant = new(k.sender.ToNonAD().String())
	}

	_, err := c.client.SendMessage(ctx, k.chat, &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
		Key: key, Text: new(emoji), SenderTimestampMS: new(time.Now().UnixMilli()),
	}})
	if err != nil {
		return fmt.Errorf("reacting to a WhatsApp message: %w", err)
	}

	return nil
}

// errNoEmail is WhatsApp naming nobody by email.
var errNoEmail = errors.New("WhatsApp names a person by their phone number, not by email")

// PersonByEmail finds nobody: WhatsApp names a person by their number.
func (*conn) PersonByEmail(context.Context, string) (string, error) { return "", errNoEmail }

// NameOf is a person's name as the device knows it (whatsmeow keeps the name a sender's messages carry), else
// their number, +15550100000: OpenClaw names a sender by their push name or their number
// (extensions/whatsapp/src/inbound/message-delivery.ts:348, identity.ts:95).
func (c *conn) NameOf(ctx context.Context, personID string) (string, error) {
	jid, err := types.ParseJID(personID)
	if err != nil || jid.User == "" {
		return "", fmt.Errorf("%q is not a WhatsApp person", personID)
	}

	if name := c.client.Name(ctx, jid); name != "" {
		return name, nil
	}

	return NumberOf(personID), nil
}

// Recording downloads a voice message's recording, of a message still kept.
func (c *conn) Recording(ctx context.Context, messageID, _ string, limit int64) ([]byte, error) {
	k, ok := c.lookup(messageID)
	if !ok || k.msg.GetAudioMessage() == nil {
		return nil, fmt.Errorf("the recording of message %s is no longer at hand", messageID)
	}

	return c.download(ctx, k.msg.GetAudioMessage(), k.msg.GetAudioMessage().GetFileLength(), limit)
}

// Download downloads the file a message carries, of a message still kept.
func (c *conn) Download(ctx context.Context, messageID string, _ channels.File, limit int64) ([]byte, error) {
	k, ok := c.lookup(messageID)
	if !ok {
		return nil, fmt.Errorf("the file of message %s is no longer at hand", messageID)
	}

	switch {
	case k.msg.GetImageMessage() != nil:
		return c.download(ctx, k.msg.GetImageMessage(), k.msg.GetImageMessage().GetFileLength(), limit)
	case k.msg.GetDocumentMessage() != nil:
		return c.download(ctx, k.msg.GetDocumentMessage(), k.msg.GetDocumentMessage().GetFileLength(), limit)
	case k.msg.GetVideoMessage() != nil:
		return c.download(ctx, k.msg.GetVideoMessage(), k.msg.GetVideoMessage().GetFileLength(), limit)
	case k.msg.GetAudioMessage() != nil:
		return c.download(ctx, k.msg.GetAudioMessage(), k.msg.GetAudioMessage().GetFileLength(), limit)
	}

	return nil, fmt.Errorf("message %s carries no file", messageID)
}

func (c *conn) download(ctx context.Context, m whatsmeow.DownloadableMessage, size uint64, limit int64,
) ([]byte, error) {
	if limit >= 0 && size > uint64(limit) {
		return nil, fmt.Errorf("the file is %d bytes, more than %d", size, limit)
	}

	data, err := c.client.Download(ctx, m)
	if err != nil {
		return nil, fmt.Errorf("downloading a WhatsApp file: %w", err)
	}

	if int64(len(data)) > limit {
		return nil, fmt.Errorf("the file is %d bytes, more than %d", len(data), limit)
	}

	return data, nil
}
