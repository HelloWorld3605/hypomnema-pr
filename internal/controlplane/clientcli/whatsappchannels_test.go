package clientcli

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	wachannel "github.com/kl3inIT/hypomnema/internal/controlplane/channels/whatsapp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

// whatsAppChannelSettings stands in for the WhatsApp Channels' settings: one Channel, linked when the phone has
// read the code twice, and one group. Its numbers are fake ones.
type whatsAppChannelSettings struct {
	mu     sync.Mutex
	st     *channels.Status
	read   chan struct{}
	reads  int
	people []channelstore.ChannelPerson
}

func (s *whatsAppChannelSettings) List(context.Context) ([]channels.Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.st == nil {
		return nil, nil
	}

	return []channels.Status{*s.st}, nil
}

func (s *whatsAppChannelSettings) Status(_ context.Context, channel string) (channels.Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.st == nil || s.st.Channel.Name != channel {
		return channels.Status{}, orchestration.ErrNotFound
	}

	st := *s.st
	st.People = s.people

	return st, nil
}

func (s *whatsAppChannelSettings) Set(ctx context.Context, channel string, set wachannel.Settings,
) (channels.Status, error) {
	if _, err := s.Status(ctx, channel); err != nil {
		return channels.Status{}, err
	}

	s.mu.Lock()
	if set.Enabled != nil {
		s.st.Channel.Enabled, s.st.State.Connected = *set.Enabled, *set.Enabled
	}
	s.mu.Unlock()

	return s.Status(ctx, channel)
}

func (s *whatsAppChannelSettings) Remove(context.Context, string) error { return nil }

func (s *whatsAppChannelSettings) BeginLink(_ context.Context, channel string, set wachannel.Settings,
) (wachannel.Linking, error) {
	if set.Owner == "" {
		return wachannel.Linking{}, orchestration.ErrInvalid
	}

	return wachannel.Linking{ID: "walink_1", Code: "2@first-fake-code", ExpiresIn: 30 * time.Minute}, nil
}

func (s *whatsAppChannelSettings) Code(context.Context, string, string) (wachannel.Linking, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// The phone scans once the CLI read the code a second time: it reads again only after it drew the first
	// answer, so the new code is on the screen before completing the linking stops the reading.
	s.reads++
	if s.reads == 2 {
		close(s.read)
	}

	return wachannel.Linking{ID: "walink_1", Code: "2@second-fake-code", ExpiresIn: 29 * time.Minute}, nil
}

func (s *whatsAppChannelSettings) CompleteLink(ctx context.Context, channel, _ string) (channels.Status, error) {
	select {
	case <-s.read:
	case <-time.After(10 * time.Second):
		return channels.Status{}, orchestration.ErrUnavailable
	}

	s.mu.Lock()
	s.st = &channels.Status{
		Channel: channelstore.Channel{
			Name: channel, Kind: channelstore.KindWhatsApp, Bot: orchestration.DefaultBotID,
			AppID: "15550100000:7@s.whatsapp.net", OwnerID: "15550100001@s.whatsapp.net",
			Mode: channelstore.ChannelOwner,
		},
		Groups: []channelstore.ChannelGroup{{ChatID: "120363000000000001@g.us", Name: "Support desk"}},
	}
	s.mu.Unlock()

	return s.Status(ctx, channel)
}

func (s *whatsAppChannelSettings) AddPerson(_ context.Context, _, who string) (channelstore.ChannelPerson, error) {
	id, err := wachannel.PersonOf(who)
	if err != nil {
		return channelstore.ChannelPerson{}, err
	}

	p := channelstore.ChannelPerson{PersonID: id}

	s.mu.Lock()
	s.people = append(s.people, p)
	s.mu.Unlock()

	return p, nil
}

func (s *whatsAppChannelSettings) RemovePerson(context.Context, string, string) error { return nil }

func (s *whatsAppChannelSettings) SetGroup(_ context.Context, _, chatID string, enabled, always *bool,
) (channelstore.ChannelGroup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	g := &s.st.Groups[0]
	if g.ChatID != chatID {
		return channelstore.ChannelGroup{}, orchestration.ErrNotFound
	}

	if enabled != nil {
		g.Enabled = *enabled
	}

	if always != nil {
		g.Always = *always
	}

	return *g, nil
}

// Scenario (issue #2153): the owner links the bot's own WhatsApp number from the terminal. He is shown a QR code
// to scan with the bot's phone, and the new one when WhatsApp changes it; once the phone scanned it, the Channel is
// printed, answering him alone, its group off. He switches the group on, which answers a mention, then sets it to
// answer every message, and lets someone in by their number. A coordinator cannot link a number.
func TestLinkingAWhatsAppChannelFromTheCLI(t *testing.T) {
	t.Parallel()

	settings := &whatsAppChannelSettings{read: make(chan struct{})}
	w := newWorldWith(t, nil, func(s *clientapi.Server) { s.WithWhatsAppChannels(settings) })
	w.login(t, bearertoken.Owner)

	_, err := w.cmd(t, "channels", "whatsapp", "link", "support")
	require.Error(t, err, "a new Channel needs the owner's number")

	out, err := w.cmd(t, "channels", "whatsapp", "link", "support", "--owner", "+1 555 010 0001")
	require.NoError(t, err)
	assert.Contains(t, out, "Linked devices › Link a device")
	assert.Equal(t, terminalQR("2@first-fake-code"), between(out, "within 30 minutes:\n\n", "\n"),
		"the code is drawn")
	assert.Contains(t, out, "WhatsApp changed the code; scan this one:\n\n"+terminalQR("2@second-fake-code"))
	assert.True(t, strings.HasSuffix(out, "WhatsApp channel support is linked to +15550100000\n"+
		"support\tbot coordinator\tnumber +15550100000\toff\tmode owner\tweb link off\towner +15550100001\n"+
		"group 120363000000000001@g.us\tSupport desk\toff\n"), out)

	_, err = w.cmd(t, "channels", "whatsapp", "group", "support", "120363000000000001@g.us")
	require.ErrorContains(t, err, "--on or --off")

	out, err = w.cmd(t, "channels", "whatsapp", "group", "support", "120363000000000001@g.us", "--on")
	require.NoError(t, err)
	assert.Equal(t, "group 120363000000000001@g.us\tSupport desk\ton, answers a mention or a reply\n", out)

	out, err = w.cmd(t, "channels", "whatsapp", "group", "support", "120363000000000001@g.us", "--always")
	require.NoError(t, err)
	assert.Equal(t, "group 120363000000000001@g.us\tSupport desk\ton, answers every message\n", out)

	out, err = w.cmd(t, "channels", "whatsapp", "allow", "support", "+1 555 010 0002")
	require.NoError(t, err)
	assert.Equal(t, "+15550100002 may talk through WhatsApp channel support\n", out)

	w.login(t, bearertoken.Coordinator)

	_, err = w.cmd(t, "channels", "whatsapp", "link", "other", "--owner", "+1 555 010 0001")
	require.Error(t, err, "only the owner links a number")
}

// between is what out has after the first from, up to the next blank line.
func between(out, from, to string) string {
	_, rest, _ := strings.Cut(out, from)
	drawn, _, _ := strings.Cut(rest, "\n"+to)

	return drawn + "\n"
}
