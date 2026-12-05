// Package whatsapp is the owner's WhatsApp account linked as a device of his (issue #615, step 1 of #612), on
// whatsmeow in the control plane's own process: Go needs no bridge, which MemoryOS runs only because the JVM has no
// WhatsApp Web library (MemoryOS ADR 0031). Its sessions are whatsmeow's own tables, in a SQLite file of their own
// beside the control plane's database, which keeps a single connection (internal/shared/sqlite); the file is private
// as every database is, since a copy of it can take over the number (ADR 0031).
//
// The client's settings and the session's states are MemoryOS's (memoryos-integration-whatsapp/bridge/bots.go:
// open, pair, handle). No message is kept yet: step 2 of #612 does.
package whatsapp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	signallog "go.mau.fi/libsignal/logger"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"

	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
)

// deviceName is what the phone's Linked devices list shows, as MemoryOS's shows "MemoryOS" (runbook, Linking).
const deviceName = "Hypomnema"

// maxConns lets whatsmeow's event handlers and a request share the file; WAL and the busy timeout of
// internal/shared/sqlite serialize their writes.
const maxConns = 4

// Service links and opens WhatsApp accounts.
type Service struct {
	closeDB   func() error
	container *sqlstore.Container
	mirror    *mirror
	// mediaDir holds the kept files, beside the database (issue #634).
	mediaDir string
	log      *slog.Logger
	// connect connects a client; whatsmeow's own outside tests.
	connect func(context.Context, *whatsmeow.Client) error
}

// Open opens the sessions' database at path, making it when it does not exist, and brings whatsmeow's tables to
// its version.
func Open(ctx context.Context, path string, logger *slog.Logger) (*Service, error) {
	db, container, err := openSessions(ctx, path, logger)
	if err != nil {
		return nil, err
	}

	kept, err := openMirror(ctx, db)
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}

	return &Service{
		closeDB: db.Close, container: container, mirror: kept, log: logger,
		mediaDir: filepath.Join(filepath.Dir(path), "whatsapp-media"),
		connect:  func(ctx context.Context, c *whatsmeow.Client) error { return c.ConnectContext(ctx) },
	}, nil
}

// openSessions opens whatsmeow's sessions' tables in the SQLite file at path, making it when it does not exist and
// bringing the tables to whatsmeow's version: the owner's whatsapp.db (Open), or a Channel's file of its own
// (OpenSessions, issue #2153).
func openSessions(ctx context.Context, path string, logger *slog.Logger) (*sql.DB, *sqlstore.Container, error) {
	db, err := sqlite.Open(ctx, sqlite.Config{Path: path})
	if err != nil {
		return nil, nil, fmt.Errorf("whatsapp: %w", err)
	}

	db.SetMaxOpenConns(maxConns)
	db.SetMaxIdleConns(maxConns)

	// whatsmeow names SQLite "sqlite3" whatever the driver; the probe of #615 ran it on modernc.org/sqlite.
	container := sqlstore.NewWithDB(db, "sqlite3", waLogger{logger.With(slog.String("module", "whatsmeow/store"))})
	if err := container.Upgrade(ctx); err != nil {
		return nil, nil, errors.Join(fmt.Errorf("whatsapp: preparing the sessions' tables: %w", err), db.Close())
	}

	// The device's name is whatsmeow's package-wide setting, written once: two Opens at a time, as tests do, would
	// write it together.
	osInfo.Do(func() {
		store.SetOSInfo(deviceName, [3]uint32{1, 0, 0})
		// libsignal makes its package-wide logger on first use, which two new devices at a time race on: it is
		// set here, once, before any device is made.
		var quiet signallog.Loggable = signalLogger{}
		signallog.Setup(&quiet)
	})

	return db, container, nil
}

// signalLogger is libsignal's log in the control plane's: its debug and info lines are left out.
type signalLogger struct{}

func (signalLogger) Debug(string, string) {}
func (signalLogger) Info(string, string)  {}
func (signalLogger) Configure(string)     {}
func (signalLogger) Warning(caller, msg string) {
	slog.Warn("libsignal: "+msg, slog.String("caller", caller))
}
func (signalLogger) Error(caller, msg string) {
	slog.Error("libsignal: "+msg, slog.String("caller", caller))
}

// osInfo writes the device's name into whatsmeow once for the process, and libsignal's logger.
var osInfo sync.Once

// Close closes the sessions' database; close the accounts first.
func (s *Service) Close() error { return s.closeDB() }

// Link starts linking a new device: a QR code at a time until the phone scans one, as MemoryOS's bridge pairs
// (bots.go, open and pair).
func (s *Service) Link(ctx context.Context) (<-chan messaging.LinkStep, error) {
	device := s.container.NewDevice()
	acc := s.newAccount(ctx, device)

	codes, err := acc.client.GetQRChannel(ctx)
	if err != nil {
		return nil, fmt.Errorf("whatsapp: starting the link: %w", err)
	}

	// The session outlives the request that linked it: only the QR codes end with ctx.
	if err := s.connect(context.WithoutCancel(ctx), acc.client); err != nil {
		acc.client.Disconnect()

		return nil, fmt.Errorf("whatsapp: reaching WhatsApp: %w", err)
	}

	steps := make(chan messaging.LinkStep, 1)

	go func() {
		defer close(steps)

		for item := range codes {
			step, last := s.linkStep(acc, item)

			select {
			case steps <- step:
			case <-ctx.Done():
				// Nobody takes the step any more: a device linked meanwhile must not stay on the phone.
				if step.Account != nil {
					_ = step.Account.Logout(context.WithoutCancel(ctx))
				}

				acc.client.Disconnect()

				return
			}

			if last {
				return
			}
		}

		acc.client.Disconnect()

		select {
		case steps <- messaging.LinkStep{Err: errors.New("whatsapp: the link ended before a code was scanned")}:
		case <-ctx.Done():
		}
	}()

	return steps, nil
}

// linkStep turns one item of whatsmeow's QR channel into a step, and says whether it is the last.
func (s *Service) linkStep(acc *account, item whatsmeow.QRChannelItem) (messaging.LinkStep, bool) {
	code, expires, paired, err := pairStep(acc.client, item)

	switch {
	case code != "":
		return messaging.LinkStep{Code: code, Expires: expires}, false
	case paired:
		acc.setState(messaging.State{Status: messaging.StatusConnected})

		return messaging.LinkStep{Account: acc}, true
	}

	return messaging.LinkStep{Err: err}, true
}

// pairStep reads one item of whatsmeow's QR channel: a code to show until it expires, the phone having paired the
// device, or the error that ended the pairing, after which the client is disconnected. The owner's link (linkStep)
// and a Channel's (Sessions.Link) read it the same way.
func pairStep(client *whatsmeow.Client, item whatsmeow.QRChannelItem) (string, time.Time, bool, error) {
	switch {
	case item.Event == whatsmeow.QRChannelEventCode:
		return item.Code, time.Now().Add(item.Timeout), false, nil
	case item == whatsmeow.QRChannelSuccess:
		// The device's JID is set once the phone paired it (whatsmeow's handlePairSuccess).
		if client.Store.ID == nil {
			client.Disconnect()

			return "", time.Time{}, false, errors.New("whatsapp: the phone paired a device that has no id")
		}

		return "", time.Time{}, true, nil
	}

	client.Disconnect()

	switch item {
	case whatsmeow.QRChannelTimeout:
		return "", time.Time{}, false, errors.New("whatsapp: no code was scanned in time; link again")
	case whatsmeow.QRChannelClientOutdated:
		return "", time.Time{}, false, errors.New("whatsapp: WhatsApp refuses this client's version; " +
			"whatsmeow must be updated")
	case whatsmeow.QRChannelScannedWithoutMultidevice:
		return "", time.Time{}, false, errors.New("whatsapp: the phone scanned without multi-device; " +
			"update WhatsApp on the phone")
	}

	if item.Error != nil {
		return "", time.Time{}, false, fmt.Errorf("whatsapp: the link failed: %w", item.Error)
	}

	return "", time.Time{}, false, fmt.Errorf("whatsapp: the link ended: %s", item.Event)
}

// Open opens a device linked before and connects it. One whatsmeow forgot, because WhatsApp logged it out,
// opens logged out (MemoryOS bots.go, device).
func (s *Service) Open(ctx context.Context, id string) (messaging.Account, error) {
	jid, err := types.ParseJID(id)
	if err != nil {
		return nil, fmt.Errorf("whatsapp: device %q: %w", id, err)
	}

	device, err := s.container.GetDevice(ctx, jid)
	if err != nil {
		return nil, fmt.Errorf("whatsapp: reading the session of %s: %w", id, err)
	}

	if device == nil {
		return &gone{id: id, name: phoneOf(jid), account: jid.User, mirror: s.mirror, mediaDir: s.mediaDir}, nil
	}

	acc := s.newAccount(ctx, device)
	// A session opened while WhatsApp cannot be reached keeps trying, as one that was connected does.
	acc.client.InitialAutoReconnect = true

	if err := s.connect(context.WithoutCancel(ctx), acc.client); err != nil {
		// whatsmeow keeps trying a connection that failed for a reason worth retrying (InitialAutoReconnect).
		acc.setState(messaging.State{Status: messaging.StatusDisconnected, Reason: err.Error()})
		s.log.WarnContext(ctx, "whatsapp: the session could not connect", slog.String("device", id),
			slog.String("error", err.Error()))
	}

	return acc, nil
}

func (s *Service) newAccount(ctx context.Context, device *store.Device) *account {
	client := whatsmeow.NewClient(device, waLogger{s.log.With(slog.String("module", "whatsmeow"))})
	client.EnableAutoReconnect = true

	acc := &account{
		client: client, mirror: s.mirror, log: s.log, state: messaging.State{Status: messaging.StatusConnecting},
		mediaDir: s.mediaDir, jobs: make(chan mediaJob, mediaQueueSize), stop: make(chan struct{}),
		waiting: map[string]chan backfilled{}, retrying: map[string]chan *events.MediaRetry{},
		groupModes: map[types.JID]types.AddressingMode{},
	}
	acc.startMedia(context.WithoutCancel(ctx))
	client.AddEventHandler(acc.handle)

	return acc
}

// account is one device's live session.
type account struct {
	client *whatsmeow.Client
	mirror *mirror
	log    *slog.Logger

	// mediaDir, jobs and stop are the downloads of its files (media.go); stop ends them with the session.
	mediaDir string
	jobs     chan mediaJob
	stop     chan struct{}
	stopOnce sync.Once

	// retrying is the download waiting for the phone to upload each message's file again, and groupModes how
	// each group addresses its members (retry.go).
	retryMu    sync.Mutex
	retrying   map[string]chan *events.MediaRetry
	groupModes map[types.JID]types.AddressingMode

	// waiting is the Backfill waiting for each chat's older messages (backfill.go).
	waitMu  sync.Mutex
	waiting map[string]chan backfilled

	mu    sync.Mutex
	state messaging.State
}

func (a *account) ID() string {
	if id := a.client.Store.ID; id != nil {
		return id.String()
	}

	return ""
}

func (a *account) Name() string {
	if id := a.client.Store.ID; id != nil {
		return phoneOf(*id)
	}

	return ""
}

func (a *account) State() messaging.State {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.state
}

func (a *account) setState(st messaging.State) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.state = st
}

// handle follows the session's state from whatsmeow's events, as MemoryOS's bridge does (bots.go, handle).
func (a *account) handle(evt any) {
	switch e := evt.(type) {
	case *events.Message:
		a.keepLive(e)
	case *events.MediaRetry:
		a.retried(e)
	case *events.HistorySync:
		a.keepHistory(e)
	case *events.JoinedGroup:
		a.nameGroup(e.JID, e.Name)
	case *events.GroupInfo:
		if e.Name != nil {
			a.nameGroup(e.JID, e.Name.Name)
		}
	case *events.Connected:
		a.setState(messaging.State{Status: messaging.StatusConnected})
		// Group names come with the groups list, not with their messages (wacli group_info.go, --refresh-groups).
		go a.nameGroups()
		go a.backfillMedia()
	case *events.Disconnected:
		// A session logged out, banned or replaced is not merely disconnected. whatsmeow calls handlers from
		// several goroutines, so the check and the change are one step.
		a.mu.Lock()
		if a.state.Status == messaging.StatusConnected {
			a.state = messaging.State{Status: messaging.StatusDisconnected}
		}
		a.mu.Unlock()
	case *events.LoggedOut:
		a.setState(messaging.State{Status: messaging.StatusLoggedOut, Reason: e.Reason.String()})
	case *events.StreamReplaced:
		a.setState(messaging.State{Status: messaging.StatusReplaced})
	case *events.TemporaryBan:
		st := messaging.State{Status: messaging.StatusBanned, Reason: e.Code.String()}
		if e.Expire > 0 {
			st.Until = time.Now().Add(e.Expire)
		}

		a.setState(st)
	case *events.ClientOutdated:
		a.setState(messaging.State{Status: messaging.StatusOutdated})
	}
}

// Logout ends the link on WhatsApp, which drops the device from the phone and makes whatsmeow forget it. A session
// WhatsApp already logged out is only forgotten here. Any other failure keeps the session, to try again: the
// device may still be linked on the phone (review of #622).
func (a *account) Logout(ctx context.Context) error {
	err := a.client.Logout(ctx)
	if err == nil {
		a.forgetMirror(ctx)

		return nil
	}

	if !a.State().NeedsLink() {
		return fmt.Errorf("whatsapp: logging the device out: %w", err)
	}

	defer a.forgetMirror(ctx)

	a.client.Disconnect()

	if a.client.Store.ID == nil {
		return nil
	}

	if delErr := a.client.Store.Delete(ctx); delErr != nil {
		return fmt.Errorf("whatsapp: forgetting a session WhatsApp logged out: %w", delErr)
	}

	return nil
}

func (a *account) Close() {
	a.stopOnce.Do(func() { close(a.stop) })
	a.client.Disconnect()
}

// gone is a device whatsmeow no longer holds: it was logged out while the control plane was not running. What was
// kept of it is still read, until it is disconnected.
type gone struct {
	id, name, account string
	mirror            *mirror
	mediaDir          string
}

func (g *gone) ID() string   { return g.id }
func (g *gone) Name() string { return g.name }
func (g *gone) State() messaging.State {
	return messaging.State{Status: messaging.StatusLoggedOut, Reason: "the session is no longer kept"}
}
func (g *gone) Logout(ctx context.Context) error {
	return errors.Join(g.mirror.forget(ctx, g.account),
		os.RemoveAll(filepath.Join(g.mediaDir, unsafeName.ReplaceAllString(g.account, "_"))))
}

// Send cannot send through a session the phone logged out.
func (g *gone) Send(context.Context, messaging.Outgoing) (messaging.Message, error) {
	return messaging.Message{}, errors.New("whatsapp: the session is logged out; link it again to send")
}

// Backfill cannot ask a phone that logged the device out.
func (g *gone) Backfill(context.Context, string, int) (messaging.Backfilled, error) {
	return messaging.Backfilled{}, errors.New("whatsapp: the session is logged out; link it again to ask the " +
		"phone for older messages")
}

// Media is a file kept before the logout; nothing more can be downloaded.
func (g *gone) Media(ctx context.Context, chat, id string) (messaging.Media, error) {
	row, err := g.mirror.mediaOf(ctx, g.account, chat, id)
	if err != nil {
		return messaging.Media{}, err
	}

	if row.localPath == "" {
		return messaging.Media{}, fmt.Errorf("whatsapp: the file of message %s was not kept, and the session is "+
			"logged out", id)
	}

	return messaging.Media{Path: row.localPath, MimeType: row.mime, FileName: row.fileName}, nil
}
func (g *gone) Close() {}

func (g *gone) Chats(ctx context.Context, limit int) ([]messaging.Chat, error) {
	return g.mirror.chats(ctx, g.account, limit)
}

func (g *gone) Messages(ctx context.Context, q messaging.Query) ([]messaging.Message, error) {
	return g.mirror.messages(ctx, g.account, q)
}

// phoneOf is a number as people write it: +84912345678.
func phoneOf(jid types.JID) string { return "+" + jid.User }

// waLogger writes whatsmeow's log to the control plane's; its debug lines are left out.
type waLogger struct{ l *slog.Logger }

func (w waLogger) Errorf(msg string, args ...any) { w.l.Error(fmt.Sprintf(msg, args...)) }
func (w waLogger) Warnf(msg string, args ...any)  { w.l.Warn(fmt.Sprintf(msg, args...)) }
func (w waLogger) Infof(msg string, args ...any)  { w.l.Info(fmt.Sprintf(msg, args...)) }
func (w waLogger) Debugf(string, ...any)          {}

func (w waLogger) Sub(module string) waLog.Logger { //nolint:ireturn // whatsmeow's interface.
	return waLogger{w.l.With(slog.String("module", module))}
}
