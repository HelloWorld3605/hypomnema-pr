package channels

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

const (
	// listEvery is how often a Channel reads the service's whole list of its
	// account's groups, besides when it connects (MemoryOS,
	// ChannelSupervisor.LISTING).
	listEvery = 10 * time.Minute
	// groupIdle is how long a group's conversation waits for a question
	// before the next one starts a new one (MemoryOS,
	// ChannelProperties.groupConversationIdle).
	groupIdle = 4 * time.Hour
)

// roster keeps the Channel's groups: the service's whole list of the
// account's groups is read when the Channel connects and every ten minutes
// after, which adds the groups the account was added to unseen and removes
// those it left (MemoryOS, ChannelGroupRoster.listed). It is the only way to
// know the groups for an account that is not told when it is added to one or
// leaves it.
func (cn *conn) roster(ctx context.Context) {
	every := time.NewTicker(listEvery)
	defer every.Stop()

	for {
		cn.list(ctx)

		select {
		case <-ctx.Done():
			return
		case <-every.C:
		}
	}
}

func (cn *conn) list(ctx context.Context) {
	readAt := cn.all.now()

	listCtx, cancel := context.WithTimeout(ctx, 5*sendTimeout)
	groups, err := cn.conn.Groups(listCtx)

	cancel()

	if err != nil {
		if ctx.Err() == nil {
			cn.all.logger.WarnContext(ctx, "a channel's groups were not listed",
				slog.String("event", "channels.groups_failed"), slog.String("channel", cn.name), slog.Any("error", err))
		}

		return
	}

	listed := make([]channelstore.ChannelGroup, 0, len(groups))
	for _, g := range groups {
		listed = append(listed, channelstore.ChannelGroup{ChatID: g.ChatID, Name: g.Name})
	}

	left, err := cn.all.store.ListedChannelGroups(ctx, cn.name, listed, readAt)
	if err != nil {
		cn.all.logger.WarnContext(ctx, "a channel's groups were not recorded",
			slog.String("event", "channels.groups_failed"), slog.String("channel", cn.name), slog.Any("error", err))

		return
	}

	if len(left) > 0 {
		cn.all.logger.InfoContext(ctx, "a channel's bot is no longer in groups",
			slog.String("event", "channels.groups_left"), slog.String("channel", cn.name), slog.Int("count", len(left)))
	}
}

// joined records a group the bot was added to; it is off until the owner
// switches it on, and the bot says nothing there (no greeting on join).
func (cn *conn) joined(ctx context.Context, g Group) {
	if err := cn.all.store.JoinChannelGroup(ctx, cn.name, g.ChatID, g.Name); err != nil {
		cn.all.logger.WarnContext(ctx, "a group was not recorded", slog.String("event", "channels.group_failed"),
			slog.String("channel", cn.name), slog.Any("error", err))
	}
}

// left forgets a group the bot left.
func (cn *conn) left(ctx context.Context, chatID string) {
	if err := cn.all.store.LeaveChannelGroup(ctx, cn.name, chatID); err != nil {
		cn.all.logger.WarnContext(ctx, "a group was not forgotten", slog.String("event", "channels.group_failed"),
			slog.String("channel", cn.name), slog.Any("error", err))
	}
}

// inGroup handles a message in a group (issue #246). It is served only when
// the owner switched the group on (OpenClaw's groupPolicy allowlist), the
// message mentions the bot or replies to it (issue #2153; OpenClaw
// docs/channels/whatsapp.md:310-322, Hermes whatsapp_common.py:255-274), @all
// being no mention (OpenClaw, MemoryOS), or the owner set the group to answer
// every message (OpenClaw's /activation always, docs/channels/groups.md:
// 671-676), and the Channel's mode lets its sender ask, applied to each sender
// before the mention is looked at (Hermes, OpenClaw's groupAllowFrom,
// whatsapp.md:300). In a group that is on, a message from someone the mode
// lets ask that is not served is kept as context for the next one that is,
// by a kind whose Capabilities say GroupContext (WhatsApp; OpenClaw's pending
// group history, whatsapp.md:407-414). Anything else is
// dropped without a word and is not written into a chat (Hermes, MemoryOS):
// only its id is kept, as every message's is, so a delivery again is not
// taken (issue #1171). A command needs the mention too (OpenClaw).
func (cn *conn) inGroup(ctx context.Context, out *said, ch channelstore.Channel, m Message, at int64) error {
	store := cn.all.store

	text, mentioned, err := cn.addressed(ctx, m)
	if err != nil {
		return err
	}

	g, err := store.ChannelGroup(ctx, cn.name, m.ChatID)
	if errors.Is(err, orchestration.ErrNotFound) && !mentioned {
		// A group the roster does not hold, where nobody asks the bot: nothing to record.
		return nil
	}

	if errors.Is(err, orchestration.ErrNotFound) {
		// A group the roster does not hold yet, as the bot was added since the last listing: it is put on the
		// owner's list, off, as MemoryOS lists a group that is not allowed when it is asked there. The message
		// is marked done in the same write (issue #1745), so a restart or resync right after cannot replay it
		// and re-add a group the bot has left.
		if err := store.JoinChannelGroupFrom(ctx, cn.name, m.ChatID, "", m.ID); err != nil {
			if errors.Is(err, orchestration.ErrChannelMessageDone) {
				return errHandled
			}

			return err
		}

		out.done = true

		return nil
	}

	if err != nil || !g.Enabled {
		return err
	}

	refusal := cn.refusalOf(ctx, ch, m.Sender)

	// Only a kind that takes every group message answers one without a mention (WhatsApp's /activation).
	always := g.Always && cn.caps.GroupContext

	if !mentioned && !always {
		// Not asked: kept as context only, from a sender the mode lets ask, by a kind that keeps a group's
		// context (OpenClaw stores it for context); a Lark group's is dropped, as before issue #2153.
		if refusal == "" && cn.caps.GroupContext {
			cn.remember(m.ChatID, at, "["+cn.nameOf(ctx, m.Sender)+"]: "+defuseLabels(contextText(text, m),
				cn.caps.Platform))
		}

		return nil
	}

	if refusal != "" {
		cn.all.logger.InfoContext(ctx, "a group message was refused", slog.String("event", "channels.refused"),
			slog.String("channel", cn.name), slog.String("sender", m.Sender), slog.String("reason", refusal))

		return nil
	}

	if !m.IsText && len(m.Files) == 0 {
		// A group answering every message says it cannot read one only to who asked the bot.
		if mentioned {
			out.notice(cn, m.ChatID, noticeTextOnly)
		}

		return nil
	}

	// Mentioning the bot with nothing to ask says nothing to answer (MemoryOS); a post with files asks about them.
	if strings.TrimSpace(text) == "" && len(m.Files) == 0 {
		return nil
	}

	title := cn.caps.Platform + ": " + g.ChatID
	if g.Name != "" {
		title = cn.caps.Platform + ": " + g.Name
	}

	if strings.ToLower(strings.TrimSpace(text)) == commandStop {
		return cn.stop(ctx, out, m)
	}

	// Which chat a group's message goes to, and whether that one is over, is decided for one message of the group
	// at a time: two messages after an idle spell would otherwise each start a new chat.
	turn := cn.turnOf(m.ChatID)
	turn.Lock()
	defer turn.Unlock()

	if strings.ToLower(strings.TrimSpace(text)) == commandNew {
		// The group's one conversation starts over for every member (OpenClaw's /new, MemoryOS).
		return cn.startOver(ctx, out, m, title)
	}

	if g, err = store.ChannelGroup(ctx, cn.name, m.ChatID); err != nil {
		return err
	}

	// A group's conversation idle for four hours is over: the next question starts a new one (MemoryOS). So is
	// the one of a group nobody asked in since it was added: the bot left it and came back, which starts as a
	// group never seen does (MemoryOS, ChannelGroupRoster).
	if g.AskedAt == nil || cn.all.now().Sub(*g.AskedAt) >= groupIdle {
		// It is not marked done here: the message goes on into the new chat. Handled again after a stop, it
		// starts the chat over once more only if the group was not marked asked, which comes before anything is
		// written into the chat this one made, so that chat is left empty and the message still goes in once.
		if _, err := cn.restart(ctx, m.ChatID, title, nil); err != nil {
			return err
		}
	}

	chat, err := store.ChannelGroupChatFor(ctx, cn.name, m.ChatID, title)
	if err != nil {
		return err
	}

	if err := store.AskedInChannelGroup(ctx, cn.name, m.ChatID); err != nil {
		return err
	}

	// Every message, the owner's too, opens with its sender's name, which the group's prompt says is the only
	// label Hypomnema adds (MemoryOS, ChannelInboundService.asked). A member who is not the owner is recorded as
	// its sender (issue #468), so the group's chat knows whose turn it is.
	name := cn.nameOf(ctx, m.Sender)

	var sender *orchestration.ChatSender
	if m.Sender != ch.OwnerID {
		sender = &orchestration.ChatSender{ID: m.Sender, Name: name}
	}

	files, unread := cn.received(ctx, chat.Bot, chat.ChatID, m)
	text = withUnread(text, unread)

	// What the group said since the bot last answered goes before the question, as OpenClaw injects its pending
	// group history; it is forgotten once the question is in the chat.
	body, shown := cn.withContext(m.ChatID, "["+name+"]: "+defuseLabels(text, cn.caps.Platform))

	if err := cn.deliver(ctx, out, m, chat, body, files, sender); err != nil {
		return err
	}

	if out.done {
		cn.forgetContext(m.ChatID, shown)
	}

	return nil
}

// addressed is a group message's text without the account's own mentions,
// and whether it mentions the account. Another person's mention stays, by
// name rather than by the placeholder the service writes for it (MemoryOS,
// LarkChannelAdapter.withoutBotMentions). A mention of everyone names
// nobody, so it is not one of the account.
func (cn *conn) addressed(ctx context.Context, m Message) (string, bool, error) {
	bot, err := cn.self(ctx)
	if err != nil {
		return "", false, err
	}

	// A reply to the account's own message is a mention of it (OpenClaw whatsapp.md:316 and 322, Hermes
	// whatsapp_common.py:224-226 and 270).
	mentioned := m.ReplyToSender != "" && m.ReplyToSender == bot
	mentions := make([]Mention, 0, len(m.Mentions))

	for _, at := range m.Mentions {
		if at.PersonID != "" && at.PersonID == bot {
			mentioned = true
		}

		if at.Key != "" {
			mentions = append(mentions, at)
		}
	}

	// The placeholders are replaced in one pass, the longest first, so that @_user_1 is not taken out of
	// @_user_10.
	sort.SliceStable(mentions, func(i, j int) bool { return len(mentions[i].Key) > len(mentions[j].Key) })

	pairs := make([]string, 0, 2*len(mentions))

	for _, at := range mentions {
		switch {
		case at.PersonID != "" && at.PersonID == bot:
			pairs = append(pairs, at.Key, "")
		case at.Name != "":
			pairs = append(pairs, at.Key, "@"+at.Name)
		}
	}

	return strings.TrimSpace(strings.NewReplacer(pairs...).Replace(m.Text)), mentioned, nil
}

// turnOf is what lets one message of a group at a time choose the group's
// chat.
func (cn *conn) turnOf(externalChatID string) *sync.Mutex {
	cn.mu.Lock()
	defer cn.mu.Unlock()

	turn := cn.turns[externalChatID]
	if turn == nil {
		turn = &sync.Mutex{}
		cn.turns[externalChatID] = turn
	}

	return turn
}

// self is the account's own id, read from the service the first time it is
// needed and kept; a failed read is tried again with the next message.
func (cn *conn) self(ctx context.Context) (string, error) {
	cn.mu.Lock()
	id := cn.selfID
	cn.mu.Unlock()

	if id != "" {
		return id, nil
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	id, err := cn.conn.Self(ctx)
	if err != nil {
		return "", err
	}

	cn.mu.Lock()
	cn.selfID = id
	cn.mu.Unlock()

	return id, nil
}
