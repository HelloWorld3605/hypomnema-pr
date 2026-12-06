// Package channels runs the Channels (issues #136, #169 and #404): the
// runtime every kind of messaging service shares. A Channel is a door to one
// Bot: an account at a service and who may talk through it. A person's
// direct message to the account becomes a message of a chat with the
// Channel's Bot, and what the Bot says in that chat is sent back as a reply
// that fills as the text is written. In a group the owner switched on, a
// message that mentions the account is a message of the group's one chat
// with the Bot (issue #246). Each Channel has its own connection; several
// Channels may talk to one Bot (OpenClaw's bindings).
//
// The runtime is shared and each kind's transport is its own, as MemoryOS
// splits its ChannelSupervisor and ChannelInboundService from each
// ChannelAdapter, OpenClaw its channel plugins from routing and DM policy,
// and Hermes its BasePlatformAdapter from the gateway (issue #404): this
// package holds who may talk, taking a message once, groups and mentions,
// /new and /stop, the reply relay and questions; a kind's Channel (Lark's in
// channels/lark) connects, maps its events and sends. Who may talk to a
// Channel is closed by default.
package channels

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Store is what the Channels keep (orchestration.Service).
type Store interface {
	Channel(ctx context.Context, name string) (channelstore.Channel, error)
	ListChannels(ctx context.Context) ([]channelstore.Channel, error)
	ChannelPerson(ctx context.Context, channel, personID string) (channelstore.ChannelPerson, error)
	KeepChannelMessage(ctx context.Context, channel, messageID string, payload []byte) (bool, error)
	PendingChannelMessage(ctx context.Context, channel, messageID string) ([]byte, error)
	PendingChannelMessages(ctx context.Context, channel string) ([]string, error)
	FinishChannelMessage(ctx context.Context, channel, messageID string) (bool, error)
	ForgetChannelMessagesBefore(ctx context.Context, before time.Time) error
	ChannelChatFor(ctx context.Context, channel, externalChatID, personID, title string,
	) (channelstore.ChannelChat, error)
	ChannelGroupChatFor(ctx context.Context, channel, externalChatID, title string) (channelstore.ChannelChat, error)
	ChannelChats(ctx context.Context, channel string) ([]channelstore.ChannelChat, error)
	ChannelGroup(ctx context.Context, channel, chatID string) (channelstore.ChannelGroup, error)
	JoinChannelGroup(ctx context.Context, channel, chatID, name string) error
	JoinChannelGroupFrom(ctx context.Context, channel, chatID, name, messageID string) error
	LeaveChannelGroup(ctx context.Context, channel, chatID string) error
	ListedChannelGroups(ctx context.Context, channel string, listed []channelstore.ChannelGroup,
		readAt time.Time) ([]string, error)
	AskedInChannelGroup(ctx context.Context, channel, chatID string) error
	ResetChannelChat(ctx context.Context, channel, externalChatID, title string, from *orchestration.ChannelMessageRef,
	) (channelstore.ChannelChat, error)
	MarkChannelSent(ctx context.Context, externalChatID string, seq int64) error
	RenameChannelChat(ctx context.Context, channel, oldID, newID string) error
	ListQuestions(ctx context.Context, f orchestration.QuestionFilter) ([]orchestration.Question, error)
	GetQuestion(ctx context.Context, id string) (orchestration.Question, error)
	AnswerQuestion(ctx context.Context, id string, by orchestration.Addressee, a orchestration.Answer,
	) (orchestration.Question, error)
	AnswerQuestionFrom(ctx context.Context, id string, by orchestration.Addressee, a orchestration.Answer,
		from *orchestration.ChannelMessageRef) (orchestration.Question, error)
	ChannelForRun(ctx context.Context, runID string) (string, error)
	RecordQuestionCard(ctx context.Context, c channelstore.QuestionCard) error
	QuestionCardOf(ctx context.Context, questionID string) (channelstore.QuestionCard, error)
	QuestionCardByMessage(ctx context.Context, channel, messageID string) (channelstore.QuestionCard, error)
	OpenQuestionCards(ctx context.Context, channel string) ([]channelstore.QuestionCard, error)
	CloseQuestionCard(ctx context.Context, questionID string, seq int) error
	AddChatMessage(ctx context.Context, chatID string, role orchestration.ChatRole, text string,
	) (orchestration.ChatMessage, error)
	SendOwnerMessage(ctx context.Context, chatID string, m orchestration.NewChatMessage, busy bool,
	) (*orchestration.ChatMessage, *orchestration.QueuedMessage, error)
	ListChatMessages(ctx context.Context, chatID string, after int64, limit int) ([]orchestration.ChatMessage, error)
	ArtifactsBeforeReply(ctx context.Context, chatID string, seq int64) ([]orchestration.ArtifactRef, error)
	ChatToolDisplay(ctx context.Context, chatID string) (orchestration.ToolDisplay, error)
	GetBot(ctx context.Context, id string) (orchestration.Bot, error)
	Subscribe(ctx context.Context) <-chan struct{}
}

// botName is what a person is told a Bot is called: its name, read at each notice since it may change (issue
// #466), or its id when it cannot be read.
func botName(ctx context.Context, store Store, id string) string {
	b, err := store.GetBot(ctx, id)
	if err != nil {
		return id
	}

	return b.Name
}

// Coordinator is the part of the supervisor of the Bots' pi the Channels use.
type Coordinator interface {
	Enabled() bool
	Working(chatID string) bool
	Abort(ctx context.Context, chatID string) error
	Watch(chatID string) (frames <-chan coordinator.Frame, stop func())
}

// / What a Channel says in its own voice. English, as the web client is. To a
// person at the service the Channel's account is "this bot". The notices
// with %s name the Bot of the chat, except noticeOutsider, which names the
// service.
const (
	noticeOwnerOnly = "This bot takes messages from its owner only."
	noticeAllowlist = "This bot takes messages from its owner and the people he added."
	noticeOutsider  = "This bot serves members of its %s organization only."
	noticeTextOnly  = "This bot cannot read this kind of message: send text, a voice message, an image or a file."
	noticeNoAnswer  = "%s is not running, so nothing will answer. Your message is kept."
	noticeFailed    = "This message could not be taken. Try again."
	noticeQueued    = "⏳ Queued: %s is still working on the message before."
	noticeNew       = "A new conversation has started."
	noticeStopped   = "Stopped."
	noticeIdle      = "Nothing is running."
	noticeNoReply   = "%s could not answer this. Try again."
	writing         = "…"
)

// The commands a person can type, as OpenClaw, Hermes and MemoryOS have /new
// and Hermes /stop.
const (
	commandNew  = "/new"
	commandStop = "/stop"
	// commandMenu opens what a press of the account's menu says to the Bot:
	// /menu and the item's key (OpenClaw, monitor.account.ts handleBotMenu).
	commandMenu = "/menu"
)

const (
	// forgetAfter is how long a taken message is remembered: a service
	// delivers an event again for hours (Lark's last delivery comes about
	// seven hours after the first).
	forgetAfter = 24 * time.Hour
	// retryEvery is how often the Channels are looked at again, for one that
	// could not connect.
	retryEvery  = 30 * time.Second
	sendTimeout = 30 * time.Second
	// mediaTimeout is how long sending a file may take (OpenClaw
	// extensions/feishu/src/media.ts, FEISHU_MEDIA_HTTP_TIMEOUT_MS).
	mediaTimeout = 2 * time.Minute
)

// Channels runs the Channels: one connection for each.
type Channels struct {
	store    Store
	coord    Coordinator
	registry Registry
	vault    *vault.Service
	logger   *slog.Logger
	now      func() time.Time
	// webURL is the web client's address, for the link under a reply.
	webURL string
	// files reads the Bots' folders, for the files a Bot sends; nil when
	// they cannot be read.
	files Files
	// hearer hears a voice message; nil refuses one (issue #723).
	hearer Hearer
	// look asks Run to look at the Channels now: one was set up or changed.
	look chan struct{}

	mu sync.Mutex
	// conns are the connections that were opened, by their Channel's name;
	// starting the Channels whose connection is being opened; failures why a
	// Channel's last attempt to connect failed.
	conns    map[string]*conn
	starting map[string]bool
	failures map[string]string
}

// conn is one Channel's connection and the chats it answers in.
type conn struct {
	all *Channels
	// name is the Channel's; appID the account the connection was opened as.
	name  string
	appID string
	conn  Conn
	// caps are what the Channel's kind can do.
	caps Capabilities

	mu     sync.Mutex
	relays map[string]*relay
	// selfID is the account's own id, read once it is first needed.
	selfID string
	// turns let one message of each group at a time choose its chat.
	turns map[string]*sync.Mutex
	// handling are the messages being handled, so that one is handled by one
	// goroutine at a time: the one it came to, or the one that drains those a
	// restart left.
	handling map[string]bool
	// history is what each group said that the bot did not answer, kept as
	// context for its next answer there (history.go); lastLine numbers them.
	history  map[string][]contextLine
	lastLine int64
}

// WithWebURL sets the web client's address; a reply then ends with a link to
// its chat there (MemoryOS's "Continue in MemoryOS", after Dust).
func (c *Channels) WithWebURL(url string) *Channels {
	c.webURL = strings.TrimSuffix(url, "/")

	return c
}

// WithFiles sets how the Bots' folders are read, for the files a Bot sends
// into its chat at the service (issue #312). Without it a file a Bot asks to send is
// refused.
func (c *Channels) WithFiles(files Files) *Channels {
	c.files = files

	return c
}

// Hearer turns a voice message's recording into what the Bot reads of it
// (issue #723): its transcript, recorded on the chat's gateway key, or why
// there is none. err, when set, is why the recording could not be read, and
// the Hearer says only that the message could not be heard.
type Hearer interface {
	Hear(ctx context.Context, chatID string, recording []byte, err error) string
}

// MaxVoiceBytes bounds a voice message's recording: the speech service's
// own bound (speech.MaxAudioBytes).
const MaxVoiceBytes = 128 << 20

// WithHearer sets how a voice message is heard, as Hermes and OpenClaw
// transcribe one before the turn (gateway/config.py:635;
// src/media-understanding/audio-preflight.ts). Without it a voice message is
// refused as any message that is not text is.
func (c *Channels) WithHearer(h Hearer) *Channels {
	c.hearer = h

	return c
}

// WithClock sets the clock that decides when a group's conversation is over;
// the wall clock by default.
func (c *Channels) WithClock(clock platform.Clock) *Channels {
	c.now = clock.Now

	return c
}

// New returns the Channels' runner. registry finds each Channel's kind, and
// the vault holds each account's secret, which is opened to connect.
func New(store Store, coord Coordinator, registry Registry, secrets *vault.Service, logger *slog.Logger) *Channels {
	return &Channels{
		store: store, coord: coord, registry: registry, vault: secrets, logger: logger, now: time.Now,
		look: make(chan struct{}, 1), conns: map[string]*conn{}, starting: map[string]bool{},
		failures: map[string]string{},
	}
}

// Capabilities are what the chats of a kind can do; an error when no Channel
// of that kind is registered.
func (c *Channels) Capabilities(kind Kind) (Capabilities, error) {
	ch, err := c.registry.Lookup(kind)
	if err != nil {
		return Capabilities{}, err
	}

	return ch.Capabilities(), nil
}

// Connect makes a Channel's connection with its account's secret, through
// the Channel of its kind. It is not listened to.
func (c *Channels) Connect(ctx context.Context, channel channelstore.Channel, secret string) (Conn, error) {
	kind, err := c.registry.Lookup(channel.Kind)
	if err != nil {
		return nil, err
	}

	return kind.Open(ctx, channel, secret)
}

// Open makes a Channel's connection from what the owner set up: its
// account's secret is opened from the vault for this call only.
func (c *Channels) Open(ctx context.Context, channel channelstore.Channel) (Conn, error) {
	if _, err := c.registry.Lookup(channel.Kind); err != nil {
		return nil, err
	}

	// A kind whose account keeps its keys elsewhere (WhatsApp's sessions file, issue #2153) has no secret in the
	// vault.
	if channel.Secret == "" {
		return c.Connect(ctx, channel, "")
	}

	opened, err := c.vault.Open(ctx, channel.Secret)
	if err != nil {
		return nil, fmt.Errorf("opening the secret of channel %s: %w", channel.Name, err)
	}

	return c.Connect(ctx, channel, opened.Payload[vault.KeyValue])
}

// State is whether a Channel is connected.
type State struct {
	// Connected says the connection was opened; AppID is the account it was
	// opened as, which a later change of the Channel's account does not
	// replace until the control plane starts again.
	Connected bool
	AppID     string
	// LastError is why the last attempt to connect failed.
	LastError string
}

// State returns a Channel's state.
func (c *Channels) State(channel string) State {
	c.mu.Lock()
	defer c.mu.Unlock()

	if cn := c.conns[channel]; cn != nil {
		return State{Connected: true, AppID: cn.appID}
	}

	return State{LastError: c.failures[channel]}
}

// Look has Run look at the Channels now, so that one the owner just set up
// or switched on connects at once.
func (c *Channels) Look() {
	select {
	case c.look <- struct{}{}:
	default:
	}
}

// Run connects each Channel that is set up and switched on, and keeps them.
// The Channels are looked at again when one is set (Look) and every half
// minute, so a new Channel needs no restart and one that could not connect
// is tried again (MemoryOS, ChannelSupervisor). A connection once opened
// stays until the process ends, as Lark's SDK cannot close one: a Channel
// that is switched off or removed takes no message, and another account is
// used from the next start.
func (c *Channels) Run(ctx context.Context) error {
	retry := time.NewTicker(retryEvery)
	defer retry.Stop()

	forget := time.NewTicker(time.Hour)
	defer forget.Stop()

	for {
		c.connect(ctx)

		select {
		case <-ctx.Done():
			return nil
		case <-c.look:
		case <-retry.C:
		case <-forget.C:
			if err := c.store.ForgetChannelMessagesBefore(ctx, c.now().Add(-forgetAfter)); err != nil {
				c.logger.WarnContext(ctx, "old channel messages were not forgotten",
					slog.String("event", "channels.forget_failed"), slog.Any("error", err))
			}
		}
	}
}

// connect opens the connection of every Channel that is on and has none.
// Each is opened on its own goroutine: one that its service keeps waiting
// does not hold the others back.
func (c *Channels) connect(ctx context.Context) {
	channels, err := c.store.ListChannels(ctx)
	if err != nil {
		if ctx.Err() == nil {
			c.logger.WarnContext(ctx, "the channels were not read", slog.String("event", "channels.channels_failed"),
				slog.Any("error", err))
		}

		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	for _, ch := range channels {
		if !ch.Enabled || c.conns[ch.Name] != nil || c.starting[ch.Name] {
			continue
		}

		c.starting[ch.Name] = true

		go c.start(ctx, ch)
	}
}

// start opens one Channel's connection. A Channel whose kind is not
// registered does not connect, and says why.
func (c *Channels) start(ctx context.Context, ch channelstore.Channel) {
	cn := &conn{
		all: c, name: ch.Name, appID: ch.AppID, relays: map[string]*relay{}, turns: map[string]*sync.Mutex{},
		handling: map[string]bool{}, history: map[string][]contextLine{},
	}

	caps, err := c.Capabilities(ch.Kind)
	if err == nil {
		cn.caps = caps
		cn.conn, err = c.Open(ctx, ch)
	}

	if err == nil {
		err = cn.conn.Listen(ctx, Events{
			Message: func(m Message) { cn.take(ctx, m) },
			Press:   func(p Press) string { return cn.press(ctx, p) },
			Menu:    func(p MenuPress) { cn.menu(ctx, p) },
			Joined:  func(g Group) { go cn.joined(ctx, g) },
			Left:    func(chatID string) { go cn.left(ctx, chatID) },
		})
	}

	c.mu.Lock()
	delete(c.starting, ch.Name)

	if err != nil {
		c.failures[ch.Name] = err.Error()
		c.mu.Unlock()
		c.logger.WarnContext(ctx, "a channel did not connect", slog.String("event", "channels.connect_failed"),
			slog.String("channel", ch.Name), slog.String("kind", string(ch.Kind)), slog.Any("error", err))

		return
	}

	c.conns[ch.Name] = cn
	delete(c.failures, ch.Name)
	c.mu.Unlock()

	c.logger.InfoContext(ctx, "a channel is connected", slog.String("event", "channels.connected"),
		slog.String("channel", ch.Name), slog.String("kind", string(ch.Kind)), slog.String("app_id", ch.AppID))

	chats, err := c.store.ChannelChats(ctx, ch.Name)
	if err != nil {
		c.logger.WarnContext(ctx, "a channel's chats were not read", slog.String("event", "channels.chats_failed"),
			slog.String("channel", ch.Name), slog.Any("error", err))
	}

	cn.mu.Lock()
	for _, chat := range chats {
		cn.relayLocked(ctx, chat)
	}
	cn.mu.Unlock()

	go cn.questions(ctx)
	go cn.roster(ctx)
	go cn.drain(ctx)
}

// TellOwner sends the owner a card through every Channel of a Bot that is on
// and connected: what a Routine of the Bot has to tell him when nobody is in
// a chat (issue #211; OpenClaw sends a failure alert to the job's owner). A
// Channel through which he already reads the chat named is left out, so he
// is told once.
func (c *Channels) TellOwner(ctx context.Context, bot, chatID, title, text string) {
	channels, err := c.store.ListChannels(ctx)
	if err != nil {
		c.logger.WarnContext(ctx, "the channels were not read", slog.String("event", "channels.channels_failed"),
			slog.Any("error", err))

		return
	}

	for _, ch := range channels {
		c.mu.Lock()
		cn := c.conns[ch.Name]
		c.mu.Unlock()

		if ch.Bot != bot || !ch.Enabled || cn == nil || ch.OwnerID == "" || cn.reads(ctx, chatID) {
			continue
		}

		sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
		_, err := cn.conn.SendQuestion(sendCtx, ch.OwnerID, Card{Title: title, Tone: ToneAlert, Text: text})

		cancel()

		if err != nil {
			c.logger.WarnContext(ctx, "the owner was not told", slog.String("event", "channels.notice_failed"),
				slog.String("channel", ch.Name), slog.Any("error", err))
		}
	}
}

// reads reports whether a chat is one of the Channel's: what is said in it
// reaches the service already.
func (cn *conn) reads(ctx context.Context, chatID string) bool {
	if chatID == "" {
		return false
	}

	chats, err := cn.all.store.ChannelChats(ctx, cn.name)
	if err != nil {
		return false
	}

	return slices.ContainsFunc(chats, func(c channelstore.ChannelChat) bool { return c.ChatID == chatID })
}
