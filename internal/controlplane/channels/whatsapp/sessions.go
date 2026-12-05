package whatsapp

import (
	"context"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"

	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging/whatsapp"
)

// Sessions opens the Channels' devices from their own sessions file (messaging/whatsapp's Sessions), never the
// owner's whatsapp.db.
type Sessions struct {
	*whatsapp.Sessions
}

// Client returns whatsmeow's client of a Channel's device.
func (s Sessions) Client(ctx context.Context, device string) (Client, error) { //nolint:ireturn // Clients' own.
	c, err := s.Sessions.Client(ctx, device)
	if err != nil {
		return nil, err
	}

	return meow{c: c}, nil
}

// meow is whatsmeow's client as a Channel uses it.
type meow struct {
	c *whatsmeow.Client
}

func (m meow) Connect(ctx context.Context) error { return m.c.ConnectContext(ctx) }
func (m meow) Disconnect()                       { m.c.Disconnect() }

func (m meow) AddEventHandler(handler func(evt any)) {
	m.c.AddEventHandler(handler)
}

func (m meow) Own() (types.JID, types.JID) {
	if m.c.Store.ID == nil {
		return types.EmptyJID, types.EmptyJID
	}

	return *m.c.Store.ID, m.c.Store.LID
}

func (m meow) PNOf(ctx context.Context, lid types.JID) (types.JID, error) {
	return m.c.Store.LIDs.GetPNForLID(ctx, lid)
}

func (m meow) Name(ctx context.Context, person types.JID) string {
	contact, err := m.c.Store.Contacts.GetContact(ctx, person)
	if err != nil {
		return ""
	}

	for _, name := range []string{contact.FullName, contact.PushName, contact.BusinessName} {
		if name != "" {
			return name
		}
	}

	return ""
}

func (m meow) SendMessage(ctx context.Context, to types.JID, msg *waE2E.Message) (string, error) {
	resp, err := m.c.SendMessage(ctx, to, msg)

	return resp.ID, err
}

func (m meow) JoinedGroups(ctx context.Context) ([]*types.GroupInfo, error) {
	return m.c.GetJoinedGroups(ctx)
}

func (m meow) Upload(ctx context.Context, data []byte, kind whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	return m.c.Upload(ctx, data, kind)
}

func (m meow) Download(ctx context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error) {
	return m.c.Download(ctx, msg)
}
