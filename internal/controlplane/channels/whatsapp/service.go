package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging/whatsapp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// The owner's side of the WhatsApp Channels: what every kind has (channels.Service), and how a number is linked
// and a person named. A Channel is made by linking its number: the owner names it, gives his own number and the
// Bot it talks to, and scans a QR code with the bot's phone, as the owner's WhatsApp Integration links his
// (integration/device.go): the code changes about every 20 seconds, so a linking is followed in the background, its
// current code read (Code) while completing it waits (CompleteLink).

const (
	// linkTimeout bounds a linking, as a sign-in's (integration.signInTimeout).
	linkTimeout = 30 * time.Minute
	// firstCodeWait bounds how long a linking waits for WhatsApp's first code (integration.firstCodeWait).
	firstCodeWait = 30 * time.Second
	// maxField bounds what the owner types.
	maxField = 64
)

// Linker links and forgets the Channels' devices: messaging/whatsapp's Sessions.
type Linker interface {
	Link(ctx context.Context) (<-chan whatsapp.Pairing, error)
	Forget(ctx context.Context, device string) error
}

// Settings are what the owner sets of a WhatsApp Channel. A field left empty, or nil, keeps what the Channel had.
type Settings struct {
	// Owner is the owner's own WhatsApp number, with its country code; needed for a new Channel.
	Owner string
	// Bot is the Bot the Channel talks to; the main Bot for a new Channel that names none.
	Bot     string
	Mode    channelstore.ChannelMode
	Enabled *bool
	WebLink *bool
}

// Linking is a linking in progress as its page shows it: the code to scan now and until when, and how long the
// linking has left.
type Linking struct {
	ID        string
	Code      string
	Expires   time.Time
	ExpiresIn time.Duration
}

// Service is the owner's side of the WhatsApp Channels.
type Service struct {
	*channels.Service

	sessions Linker
	clock    platform.Clock
	newID    func(prefix string) string

	mu    sync.Mutex
	links map[string]*link
}

// link is one linking in progress, followed in the background.
type link struct {
	channel string
	set     Settings
	started time.Time
	ctx     context.Context //nolint:containedctx // The linking's own lifetime.
	cancel  context.CancelFunc
	done    chan struct{}

	mu      sync.Mutex
	code    string
	expires time.Time
	// status and err are the linking's end, set before done is closed.
	status channels.Status
	err    error
}

// NewService returns the settings of the WhatsApp Channels over the settings every kind shares; sessions links
// their numbers.
func NewService(shared *channels.Service, sessions Linker, clock platform.Clock, newID func(string) string,
) *Service {
	return &Service{
		Service: shared.Of(channelstore.KindWhatsApp), sessions: sessions, clock: clock, newID: newID,
		links: map[string]*link{},
	}
}

// PersonOf is the id of a person at WhatsApp by their number: digits after an optional +, spaces, dashes, dots
// and brackets left out, or the id itself.
func PersonOf(who string) (string, error) {
	who = strings.TrimSpace(who)
	if channelstore.ValidWhatsAppPerson(who) {
		return who, nil
	}

	digits := strings.Map(func(r rune) rune {
		switch {
		case r >= '0' && r <= '9':
			return r
		case r == ' ' || r == '-' || r == '.' || r == '(' || r == ')' || r == '+':
			return -1
		default:
			return 'x'
		}
	}, who)

	id := digits + channelstore.WhatsAppUserServer
	if len(who) > maxField || !channelstore.ValidWhatsAppPerson(id) {
		return "", fmt.Errorf("%w: name a person by their WhatsApp number with its country code, such as "+
			"+1 555 010 0000", orchestration.ErrInvalid)
	}

	return id, nil
}

// NumberOf is a person's or a device's number as people write it: +15550100000.
func NumberOf(id string) string {
	// A device's id is number[.agent][:device]@server (whatsmeow's types.JID.String).
	user, _, _ := strings.Cut(id, "@")
	user, _, _ = strings.Cut(user, ":")
	// STUB: a device's agent is kept yet.

	if user == "" {
		return ""
	}

	return "+" + user
}

// settled checks what the owner typed, and turns his number into his id.
func settled(set Settings) (Settings, error) {
	set.Bot = strings.TrimSpace(set.Bot)

	if set.Mode != "" && !channelstore.ValidChannelMode(set.Mode) {
		return Settings{}, fmt.Errorf("%w: the mode is owner, allowlist or everyone", orchestration.ErrInvalid)
	}

	if strings.TrimSpace(set.Owner) == "" {
		return set, nil
	}

	owner, err := PersonOf(set.Owner)
	if err != nil {
		return Settings{}, fmt.Errorf("%w: give your own WhatsApp number with its country code, such as "+
			"+1 555 010 0000", orchestration.ErrInvalid)
	}

	set.Owner = owner

	return set, nil
}

// Set changes a Channel that was linked. A new Channel is made by linking its number (BeginLink).
func (s *Service) Set(ctx context.Context, name string, set Settings) (channels.Status, error) {
	ch, fresh, err := s.Load(ctx, name)
	if err != nil {
		return channels.Status{}, err
	}

	if fresh {
		return channels.Status{}, fmt.Errorf("%w: no WhatsApp channel is named %q; link its number first",
			orchestration.ErrNotFound, name)
	}

	if set, err = settled(set); err != nil {
		return channels.Status{}, err
	}

	if set.Bot != "" {
		ch.Bot = set.Bot
	}

	if set.Owner != "" {
		ch.OwnerID = set.Owner
	}

	if err := s.Refused(ctx, ch, ""); err != nil {
		return channels.Status{}, err
	}

	return s.Save(ctx, ch, false, channels.Settings{Mode: set.Mode, Enabled: set.Enabled, WebLink: set.WebLink}, "")
}

// BeginLink starts linking a Channel's number and answers its first code. A new Channel needs the owner's number;
// one that exists is linked again, and its new device replaces the old one, which is logged out, once the phone
// scanned a code. The settings given are kept with the linking and saved with the Channel when it ends; nothing is
// kept before. A linking of the same Channel still waiting is ended.
func (s *Service) BeginLink(ctx context.Context, name string, set Settings) (Linking, error) {
	if !channelstore.ValidChannelName(name) {
		return Linking{}, fmt.Errorf("%w: a channel's name is lowercase letters, digits and dashes, starting with "+
			"a letter, at most %d characters", orchestration.ErrInvalid, channelstore.MaxChannelName)
	}

	ch, fresh, err := s.Load(ctx, name)
	if err != nil {
		return Linking{}, err
	}

	if set, err = settled(set); err != nil {
		return Linking{}, err
	}

	if fresh && set.Owner == "" {
		return Linking{}, fmt.Errorf("%w: a new WhatsApp channel needs your own WhatsApp number, to know your "+
			"messages", orchestration.ErrInvalid)
	}

	if fresh {
		ch = channelstore.Channel{Name: name, Kind: channelstore.KindWhatsApp, Bot: orchestration.DefaultBotID}
	}

	if set.Bot != "" {
		ch.Bot = set.Bot
	}

	if err := s.Refused(ctx, ch, ""); err != nil {
		return Linking{}, err
	}

	s.endLinks(name)

	linkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), linkTimeout)

	steps, err := s.sessions.Link(linkCtx)
	if err != nil {
		cancel()

		return Linking{}, fmt.Errorf("%w: %w", orchestration.ErrUnavailable, err)
	}

	var first whatsapp.Pairing

	select {
	case first = <-steps:
	case <-ctx.Done():
		cancel()

		return Linking{}, ctx.Err()
	case <-time.After(firstCodeWait):
		cancel()

		return Linking{}, fmt.Errorf("%w: WhatsApp sent no code in %s", orchestration.ErrUnavailable, firstCodeWait)
	}

	if first.Code == "" {
		cancel()

		if first.Err == nil {
			first.Err = errors.New("the link ended at once")
		}

		return Linking{}, fmt.Errorf("%w: %w", orchestration.ErrUnavailable, first.Err)
	}

	l := &link{
		channel: name, set: set, started: s.clock.Now(), ctx: linkCtx, cancel: cancel, done: make(chan struct{}),
		code: first.Code, expires: first.Expires,
	}

	go s.follow(linkCtx, l, steps)

	id := s.newID("walink")

	s.mu.Lock()
	s.dropExpired()
	s.links[id] = l
	s.mu.Unlock()

	return s.view(id, l), nil
}

// view is a linking as its page shows it now.
func (s *Service) view(id string, l *link) Linking {
	l.mu.Lock()
	defer l.mu.Unlock()

	return Linking{ID: id, Code: l.code, Expires: l.expires, ExpiresIn: max(linkTimeout-s.clock.Now().Sub(l.started), 0)}
}

// follow keeps a linking's current code and saves its Channel once the phone scanned one; ctx is the linking's.
func (s *Service) follow(ctx context.Context, l *link, steps <-chan whatsapp.Pairing) {
	defer l.cancel()

	var (
		status channels.Status
		err    = errors.New("the link ended")
	)

	for step := range steps {
		if step.Code != "" {
			l.mu.Lock()
			l.code, l.expires = step.Code, step.Expires
			l.mu.Unlock()

			continue
		}

		if step.Device != "" {
			status, err = s.save(context.WithoutCancel(ctx), l, step.Device)
		} else if step.Err != nil {
			err = step.Err
		}

		break
	}

	l.mu.Lock()
	l.code, l.status = "", status
	if err != nil {
		l.err = fmt.Errorf("%w: %w", orchestration.ErrUnavailable, err)
	}
	l.mu.Unlock()
	close(l.done)
}

// save keeps the Channel of a device the phone linked, with the settings of its linking. A device nobody keeps is
// logged out, and a device the Channel had before is logged out once the new one is kept: the phone keeps one.
func (s *Service) save(ctx context.Context, l *link, device string) (channels.Status, error) {
	forget := func(err error) (channels.Status, error) {
		return channels.Status{}, errors.Join(err, s.sessions.Forget(ctx, device))
	}

	if l.ctx.Err() != nil {
		return forget(errors.New("the link was given up before the phone scanned the code"))
	}

	ch, fresh, err := s.Load(ctx, l.channel)
	if err != nil {
		return forget(err)
	}

	if fresh {
		ch = channelstore.Channel{
			Name: l.channel, Kind: channelstore.KindWhatsApp, Bot: orchestration.DefaultBotID,
			Mode: channelstore.ChannelOwner,
		}
	}

	if l.set.Bot != "" {
		ch.Bot = l.set.Bot
	}

	if l.set.Owner != "" {
		ch.OwnerID = l.set.Owner
	}

	old := ch.AppID
	ch.AppID = device

	if err := s.Refused(ctx, ch, device); err != nil {
		return forget(err)
	}

	st, err := s.Save(ctx, ch, fresh,
		channels.Settings{Mode: l.set.Mode, Enabled: l.set.Enabled, WebLink: l.set.WebLink}, "")
	if err != nil {
		return forget(err)
	}

	if old != "" && old != device {
		_ = s.sessions.Forget(ctx, old)
	}

	return st, nil
}

// Code answers a linking's current code. A linking that ended answers no code: completing it answers how it ended.
func (s *Service) Code(_ context.Context, channel, id string) (Linking, error) {
	l, err := s.linkOf(channel, id)
	if err != nil {
		return Linking{}, err
	}

	return s.view(id, l), nil
}

// CompleteLink waits until the phone scanned a code and answers the Channel. A wait given up before the linking
// ended can be waited for again.
func (s *Service) CompleteLink(ctx context.Context, channel, id string) (channels.Status, error) {
	l, err := s.linkOf(channel, id)
	if err != nil {
		return channels.Status{}, err
	}

	select {
	case <-l.done:
	case <-ctx.Done():
		return channels.Status{}, ctx.Err()
	}

	s.mu.Lock()
	delete(s.links, id)
	s.mu.Unlock()

	l.mu.Lock()
	defer l.mu.Unlock()

	return l.status, l.err
}

func (s *Service) linkOf(channel, id string) (*link, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	l, ok := s.links[id]
	if !ok || l.channel != channel {
		return nil, fmt.Errorf("%w: no link %q of channel %s is waiting; it was completed, is older than %d minutes, "+
			"or the control plane restarted. Start it again", orchestration.ErrNotFound, id, channel,
			int(linkTimeout.Minutes()))
	}

	return l, nil
}

// endLinks ends the linkings of a Channel still waiting.
func (s *Service) endLinks(channel string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, l := range s.links {
		if l.channel == channel {
			l.cancel()
		}
	}
}

// dropExpired forgets the linkings older than any can be; s.mu is held.
func (s *Service) dropExpired() {
	for id, l := range s.links {
		if s.clock.Now().Sub(l.started) > linkTimeout {
			l.cancel()
			delete(s.links, id)
		}
	}
}

// Remove forgets a Channel and logs its device out, which drops it from the bot's phone. The chats stay.
func (s *Service) Remove(ctx context.Context, name string) error {
	st, err := s.Status(ctx, name)
	if err != nil {
		return err
	}

	s.endLinks(name)

	if err := s.Service.Remove(ctx, name); err != nil {
		return err
	}

	if err := s.sessions.Forget(ctx, st.Channel.AppID); err != nil {
		return fmt.Errorf("the channel is forgotten, but its number was not logged out; remove the device in "+
			"WhatsApp › Linked devices: %w", err)
	}

	return nil
}

// AddPerson adds someone who may talk through a Channel when its mode is the allowlist, by their number. Their
// name is the one the bot's phone knows, if any.
func (s *Service) AddPerson(ctx context.Context, channel, who string) (channelstore.ChannelPerson, error) {
	id, err := PersonOf(who)
	if err != nil {
		return channelstore.ChannelPerson{}, err
	}

	_, conn, err := s.Open(ctx, channel)
	if err != nil {
		return channelstore.ChannelPerson{}, err
	}

	return s.Service.AddPerson(ctx, channel, conn, id, "")
}

// RemovePerson takes someone off a Channel's list, by their number.
func (s *Service) RemovePerson(ctx context.Context, channel, who string) error {
	id, err := PersonOf(who)
	if err != nil {
		return err
	}

	return s.Service.RemovePerson(ctx, channel, id)
}

// SetGroup switches a group on or off and sets whether it answers every message; nil keeps what it has.
func (s *Service) SetGroup(ctx context.Context, channel, chatID string, enabled, always *bool,
) (channelstore.ChannelGroup, error) {
	if enabled == nil && always == nil {
		return channelstore.ChannelGroup{}, fmt.Errorf("%w: say whether the group is on, or whether it answers "+
			"every message", orchestration.ErrInvalid)
	}

	var (
		g   channelstore.ChannelGroup
		err error
	)

	if enabled != nil {
		if g, err = s.Service.SetGroup(ctx, channel, chatID, *enabled); err != nil {
			return channelstore.ChannelGroup{}, err
		}
	}

	if always != nil {
		if g, err = s.SetGroupAlways(ctx, channel, chatID, *always); err != nil {
			return channelstore.ChannelGroup{}, err
		}
	}

	return g, nil
}
