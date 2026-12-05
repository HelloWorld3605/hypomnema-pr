package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
)

// Sessions are the WhatsApp numbers of the Channels (issue #2153): a number of the bot's own, linked as a device by
// QR as the owner's is (Link, pairStep), so that the bot answers in WhatsApp as itself and never as the owner. Their
// keys are whatsmeow's tables in a SQLite file of their own, never whatsapp.db: a Channel cannot open, change or log
// out the owner's session, which only Service holds. Nothing is mirrored: what a Channel's bot is told goes to its
// chats with the Bot (internal/controlplane/channels).
type Sessions struct {
	closeDB   func() error
	container *sqlstore.Container
	log       *slog.Logger
	// connect connects a client; whatsmeow's own outside tests.
	connect func(context.Context, *whatsmeow.Client) error
}

// The sessions files beside the control plane's database: the owner's, which only Service opens, and the
// Channels', which only Sessions opens.
const (
	OwnerSessionsFile   = "whatsapp.db"
	ChannelSessionsFile = "whatsapp-channels.db"
)

// ErrNotLinked is a device the Channels' sessions file does not hold: never linked there, or logged out.
var ErrNotLinked = errors.New("whatsapp: the number is not linked; link the channel again")

// OpenSessions opens the Channels' sessions file at path, making it when it does not exist.
func OpenSessions(ctx context.Context, path string, logger *slog.Logger) (*Sessions, error) {
	// The owner's file is never a Channel's (issue #2153): a Channel would open his session as its own.
	if filepath.Base(path) == OwnerSessionsFile {
		return nil, fmt.Errorf("whatsapp: %s holds the owner's session, never a channel's", path)
	}

	// Nor under another name: a hard link to the owner's file beside it is the same file (a symlink is refused by
	// sqlite.Open). Inference, from PR #2184's review: no reference keeps two sessions files apart.
	same, err := sameFile(path, filepath.Join(filepath.Dir(path), OwnerSessionsFile))
	if err != nil {
		return nil, err
	}

	if same {
		return nil, fmt.Errorf("whatsapp: %s is the owner's %s, never a channel's", path, OwnerSessionsFile)
	}

	db, container, err := openSessions(ctx, path, logger)
	if err != nil {
		return nil, err
	}

	return &Sessions{
		closeDB: db.Close, container: container, log: logger,
		connect: func(ctx context.Context, c *whatsmeow.Client) error { return c.ConnectContext(ctx) },
	}, nil
}

// sameFile says whether a and b are one file; a file that does not exist is no other.
func sameFile(a, b string) (bool, error) {
	infos := make([]os.FileInfo, 0, 2)

	for _, p := range []string{a, b} {
		info, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}

		if err != nil {
			return false, fmt.Errorf("whatsapp: inspecting %s: %w", p, err)
		}

		infos = append(infos, info)
	}

	return os.SameFile(infos[0], infos[1]), nil
}

// Close closes the sessions file; disconnect the clients first.
func (s *Sessions) Close() error { return s.closeDB() }

// Pairing is one step of linking a Channel's number: a code to show until it expires, or the end, with the device
// linked and its number, or the error that ended it.
type Pairing struct {
	Code    string
	Expires time.Time
	Device  string
	Number  string
	Err     error
}

// Link starts linking a new device, as the owner's Service.Link does: a QR code at a time until the phone scans
// one. The client that paired it is let go of once it did: the Channel opens its own (Client). Canceling ctx ends a
// linking that has not finished, and a device paired that nobody takes is logged out.
func (s *Sessions) Link(ctx context.Context) (<-chan Pairing, error) {
	client := s.newClient(s.container.NewDevice())

	codes, err := client.GetQRChannel(ctx)
	if err != nil {
		return nil, fmt.Errorf("whatsapp: starting the link: %w", err)
	}

	if err := s.connect(context.WithoutCancel(ctx), client); err != nil {
		client.Disconnect()

		return nil, fmt.Errorf("whatsapp: reaching WhatsApp: %w", err)
	}

	steps := make(chan Pairing, 1)

	go func() {
		defer close(steps)

		for item := range codes {
			code, expires, paired, err := pairStep(client, item)

			step := Pairing{Code: code, Expires: expires, Err: err}
			if paired {
				id := client.Store.ID.ToNonAD()
				step = Pairing{Device: client.Store.ID.String(), Number: phoneOf(id)}

				client.Disconnect()
			}

			select {
			case steps <- step:
			case <-ctx.Done():
				client.Disconnect()

				if step.Device != "" {
					_ = s.Forget(context.WithoutCancel(ctx), step.Device)
				}

				return
			}

			if code == "" {
				return
			}
		}

		client.Disconnect()

		select {
		case steps <- Pairing{Err: errors.New("whatsapp: the link ended before a code was scanned")}:
		case <-ctx.Done():
		}
	}()

	return steps, nil
}

// Client returns a client of a device linked before, not connected; ErrNotLinked when the file does not hold it.
// A client opened while WhatsApp cannot be reached keeps trying, as the owner's session does (Service.Open).
func (s *Sessions) Client(ctx context.Context, device string) (*whatsmeow.Client, error) {
	jid, err := types.ParseJID(device)
	if err != nil {
		return nil, fmt.Errorf("whatsapp: device %q: %w", device, err)
	}

	stored, err := s.container.GetDevice(ctx, jid)
	if err != nil {
		return nil, fmt.Errorf("whatsapp: reading the session of %s: %w", device, err)
	}

	if stored == nil {
		return nil, ErrNotLinked
	}

	client := s.newClient(stored)
	client.InitialAutoReconnect = true

	return client, nil
}

// Forget logs a device out, which drops it from the phone's linked devices, and forgets its keys. One WhatsApp
// cannot be reached for is only forgotten here; one not held is nothing to forget.
func (s *Sessions) Forget(ctx context.Context, device string) error {
	client, err := s.Client(ctx, device)
	if errors.Is(err, ErrNotLinked) {
		return nil
	}

	if err != nil {
		return err
	}

	client.InitialAutoReconnect = false

	if s.connect(ctx, client) == nil && client.Logout(ctx) == nil {
		return nil
	}

	client.Disconnect()

	if err := client.Store.Delete(ctx); err != nil {
		return fmt.Errorf("whatsapp: forgetting device %s: %w", device, err)
	}

	return nil
}

func (s *Sessions) newClient(device *store.Device) *whatsmeow.Client {
	client := whatsmeow.NewClient(device, waLogger{s.log.With(slog.String("module", "whatsmeow"))})
	client.EnableAutoReconnect = true

	return client
}
