package clientapi

import (
	"context"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	wachannel "github.com/kl3inIT/hypomnema/internal/controlplane/channels/whatsapp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

// The WhatsApp Channels (issue #2153): a number of the bot's own each, linked by QR. Only the owner reads or changes
// them, as the Lark Channels: an answer names the people who may talk through a Channel and his own number.

// WhatsAppChannels is what the API asks of the WhatsApp Channels' settings.
type WhatsAppChannels interface {
	List(ctx context.Context) ([]channels.Status, error)
	Status(ctx context.Context, channel string) (channels.Status, error)
	Set(ctx context.Context, channel string, set wachannel.Settings) (channels.Status, error)
	Remove(ctx context.Context, channel string) error
	BeginLink(ctx context.Context, channel string, set wachannel.Settings) (wachannel.Linking, error)
	Code(ctx context.Context, channel, id string) (wachannel.Linking, error)
	CompleteLink(ctx context.Context, channel, id string) (channels.Status, error)
	AddPerson(ctx context.Context, channel, who string) (channelstore.ChannelPerson, error)
	RemovePerson(ctx context.Context, channel, who string) error
	SetGroup(ctx context.Context, channel, chatID string, enabled, always *bool) (channelstore.ChannelGroup, error)
}

// WithWhatsAppChannels sets the WhatsApp Channels' settings.
func (s *Server) WithWhatsAppChannels(c WhatsAppChannels) *Server {
	s.whatsAppChannels = c

	return s
}

// errNoWhatsAppChannels answers when the control plane wired no WhatsApp Channels.
var errNoWhatsAppChannels = fmt.Errorf("%w: this control plane runs no WhatsApp channels",
	orchestration.ErrUnavailable)

func toWhatsAppChannelPerson(p channelstore.ChannelPerson) openapi.WhatsAppChannelPerson {
	return openapi.WhatsAppChannelPerson{Number: wachannel.NumberOf(p.PersonID), Name: p.Name, CreatedAt: p.CreatedAt}
}

func toWhatsAppChannelGroup(g channelstore.ChannelGroup) openapi.WhatsAppChannelGroup {
	return openapi.WhatsAppChannelGroup{
		ChatId: g.ChatID, Name: g.Name, Enabled: g.Enabled, Always: g.Always, AskedAt: g.AskedAt, CreatedAt: g.CreatedAt,
	}
}

func toWhatsAppChannel(st channels.Status) openapi.WhatsAppChannel {
	out := openapi.WhatsAppChannel{
		Name: st.Channel.Name, Bot: st.Channel.Bot, Number: wachannel.NumberOf(st.Channel.AppID),
		Mode: openapi.WhatsAppChannelMode(st.Channel.Mode), Owner: wachannel.NumberOf(st.Channel.OwnerID),
		Enabled: st.Channel.Enabled, WebLink: st.Channel.WebLink, Connected: st.State.Connected,
		CreatedAt: st.Channel.CreatedAt, UpdatedAt: st.Channel.UpdatedAt,
		People: make([]openapi.WhatsAppChannelPerson, 0, len(st.People)),
		Groups: make([]openapi.WhatsAppChannelGroup, 0, len(st.Groups)),
	}

	if st.State.Connected && st.State.AppID != st.Channel.AppID {
		connected := wachannel.NumberOf(st.State.AppID)
		out.ConnectedNumber = &connected
	}

	if st.State.LastError != "" {
		out.LastError = &st.State.LastError
	}

	for _, p := range st.People {
		out.People = append(out.People, toWhatsAppChannelPerson(p))
	}

	for _, g := range st.Groups {
		out.Groups = append(out.Groups, toWhatsAppChannelGroup(g))
	}

	return out
}

func toWhatsAppChannelLink(l wachannel.Linking) openapi.WhatsAppChannelLink {
	out := openapi.WhatsAppChannelLink{Id: l.ID, ExpiresInSeconds: int(l.ExpiresIn / time.Second)}
	if l.Code != "" {
		out.QrCode, out.QrExpiresAt = &l.Code, &l.Expires
	}

	return out
}

func whatsAppSettings(body *openapi.WhatsAppChannelSettings) wachannel.Settings {
	if body == nil {
		return wachannel.Settings{}
	}

	set := wachannel.Settings{
		Owner: val(body.Owner), Bot: val(body.Bot), Enabled: body.Enabled, WebLink: body.WebLink,
	}
	if body.Mode != nil {
		set.Mode = channelstore.ChannelMode(*body.Mode)
	}

	return set
}

// ListWhatsAppChannels returns the WhatsApp Channels.
func (s *Server) ListWhatsAppChannels(ctx context.Context, _ openapi.ListWhatsAppChannelsRequestObject,
) (openapi.ListWhatsAppChannelsResponseObject, error) {
	if s.whatsAppChannels == nil {
		return nil, errNoWhatsAppChannels
	}

	all, err := s.whatsAppChannels.List(ctx)
	if err != nil {
		return nil, err
	}

	out := openapi.WhatsAppChannelList{Data: make([]openapi.WhatsAppChannel, 0, len(all))}
	for _, st := range all {
		out.Data = append(out.Data, toWhatsAppChannel(st))
	}

	return openapi.ListWhatsAppChannels200JSONResponse(out), nil
}

// GetWhatsAppChannel returns one WhatsApp Channel.
func (s *Server) GetWhatsAppChannel(ctx context.Context, req openapi.GetWhatsAppChannelRequestObject,
) (openapi.GetWhatsAppChannelResponseObject, error) {
	if s.whatsAppChannels == nil {
		return nil, errNoWhatsAppChannels
	}

	st, err := s.whatsAppChannels.Status(ctx, req.Channel)
	if err != nil {
		return nil, err
	}

	return openapi.GetWhatsAppChannel200JSONResponse(toWhatsAppChannel(st)), nil
}

// PutWhatsAppChannel changes a WhatsApp Channel that was linked.
func (s *Server) PutWhatsAppChannel(ctx context.Context, req openapi.PutWhatsAppChannelRequestObject,
) (openapi.PutWhatsAppChannelResponseObject, error) {
	if s.whatsAppChannels == nil {
		return nil, errNoWhatsAppChannels
	}

	st, err := s.whatsAppChannels.Set(ctx, req.Channel, whatsAppSettings(req.Body))
	if err != nil {
		return nil, err
	}

	return openapi.PutWhatsAppChannel200JSONResponse(toWhatsAppChannel(st)), nil
}

// DeleteWhatsAppChannel forgets a WhatsApp Channel.
func (s *Server) DeleteWhatsAppChannel(ctx context.Context, req openapi.DeleteWhatsAppChannelRequestObject,
) (openapi.DeleteWhatsAppChannelResponseObject, error) {
	if s.whatsAppChannels == nil {
		return nil, errNoWhatsAppChannels
	}

	if err := s.whatsAppChannels.Remove(ctx, req.Channel); err != nil {
		return nil, err
	}

	return openapi.DeleteWhatsAppChannel204Response{}, nil
}

// BeginWhatsAppChannelLink starts linking a WhatsApp Channel's number.
func (s *Server) BeginWhatsAppChannelLink(ctx context.Context, req openapi.BeginWhatsAppChannelLinkRequestObject,
) (openapi.BeginWhatsAppChannelLinkResponseObject, error) {
	if s.whatsAppChannels == nil {
		return nil, errNoWhatsAppChannels
	}

	l, err := s.whatsAppChannels.BeginLink(ctx, req.Channel, whatsAppSettings(req.Body))
	if err != nil {
		return nil, err
	}

	return openapi.BeginWhatsAppChannelLink200JSONResponse(toWhatsAppChannelLink(l)), nil
}

// GetWhatsAppChannelLink answers a linking's current code.
func (s *Server) GetWhatsAppChannelLink(ctx context.Context, req openapi.GetWhatsAppChannelLinkRequestObject,
) (openapi.GetWhatsAppChannelLinkResponseObject, error) {
	if s.whatsAppChannels == nil {
		return nil, errNoWhatsAppChannels
	}

	l, err := s.whatsAppChannels.Code(ctx, req.Channel, req.Link)
	if err != nil {
		return nil, err
	}

	return openapi.GetWhatsAppChannelLink200JSONResponse(toWhatsAppChannelLink(l)), nil
}

// CompleteWhatsAppChannelLink waits until the phone scanned the code.
func (s *Server) CompleteWhatsAppChannelLink(ctx context.Context,
	req openapi.CompleteWhatsAppChannelLinkRequestObject,
) (openapi.CompleteWhatsAppChannelLinkResponseObject, error) {
	if s.whatsAppChannels == nil {
		return nil, errNoWhatsAppChannels
	}

	st, err := s.whatsAppChannels.CompleteLink(ctx, req.Channel, req.Link)
	if err != nil {
		return nil, err
	}

	return openapi.CompleteWhatsAppChannelLink200JSONResponse(toWhatsAppChannel(st)), nil
}

// AddWhatsAppChannelPerson adds someone who may talk through a WhatsApp Channel.
func (s *Server) AddWhatsAppChannelPerson(ctx context.Context, req openapi.AddWhatsAppChannelPersonRequestObject,
) (openapi.AddWhatsAppChannelPersonResponseObject, error) {
	if s.whatsAppChannels == nil {
		return nil, errNoWhatsAppChannels
	}

	p, err := s.whatsAppChannels.AddPerson(ctx, req.Channel, req.Body.Who)
	if err != nil {
		return nil, err
	}

	return openapi.AddWhatsAppChannelPerson200JSONResponse(toWhatsAppChannelPerson(p)), nil
}

// RemoveWhatsAppChannelPerson takes someone off a WhatsApp Channel's list.
func (s *Server) RemoveWhatsAppChannelPerson(ctx context.Context,
	req openapi.RemoveWhatsAppChannelPersonRequestObject,
) (openapi.RemoveWhatsAppChannelPersonResponseObject, error) {
	if s.whatsAppChannels == nil {
		return nil, errNoWhatsAppChannels
	}

	if err := s.whatsAppChannels.RemovePerson(ctx, req.Channel, req.Person); err != nil {
		return nil, err
	}

	return openapi.RemoveWhatsAppChannelPerson204Response{}, nil
}

// SetWhatsAppChannelGroup switches a group on or off and sets when the bot answers there.
func (s *Server) SetWhatsAppChannelGroup(ctx context.Context, req openapi.SetWhatsAppChannelGroupRequestObject,
) (openapi.SetWhatsAppChannelGroupResponseObject, error) {
	if s.whatsAppChannels == nil {
		return nil, errNoWhatsAppChannels
	}

	g, err := s.whatsAppChannels.SetGroup(ctx, req.Channel, req.Group, req.Body.Enabled, req.Body.Always)
	if err != nil {
		return nil, err
	}

	return openapi.SetWhatsAppChannelGroup200JSONResponse(toWhatsAppChannelGroup(g)), nil
}
