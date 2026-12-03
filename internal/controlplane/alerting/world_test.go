package alerting_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// The tests run in a synctest bubble: time.Now, the timers and the store's clock (the system clock, which the
// bubble fakes) all read the bubble's time, which moves only when every goroutine in it waits. The store is the real
// one over a migrated SQLite database; the source and the owner's Channels are fakes at their interfaces.

const mainBot = "bot_main"

// world is the store, a fake source and the owner's fake Channels.
type world struct {
	t     *testing.T
	start time.Time
	svc   *orchestration.Service
	store *alertingstore.Store
	owner *channelsSink
	bots  *botsSink
	// logs is what the layer logged, from info up (the server's default level), as JSON lines.
	logs *syncBuffer
}

func newWorld(t *testing.T) *world {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	var ids atomic.Int64

	svc := orchestration.New(db, platform.SystemClock{}, func(prefix string) string {
		return fmt.Sprintf("%s_%04d", prefix, ids.Add(1))
	})

	return &world{t: t, start: time.Now(), svc: svc, store: svc.Alerting(), owner: &channelsSink{}, bots: &botsSink{},
		logs: &syncBuffer{},
	}
}

// switchOn switches a source on in the store, as the owner will.
func (w *world) switchOn(name string) {
	w.t.Helper()

	require.NoError(w.t, w.store.SetSource(w.t.Context(), alertingstore.SourceSettings{Name: name, Enabled: true}))
}

// run starts the alerting layer with the sources and destinations, and returns what stops it and waits for it.
func (w *world) run(destinations []alerting.Destination, sources ...registration) (stop func()) {
	w.t.Helper()

	registry := alerting.NewRegistry()
	for _, s := range sources {
		require.NoError(w.t, registry.Register(s.source, s.timing))
	}

	a := alerting.New(alerting.Config{Store: w.store, Registry: registry, Destinations: destinations, Bots: w.bots,
		Logger: slog.New(slog.NewJSONHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
	})

	ctx, cancel := context.WithCancel(w.t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		a.Run(ctx)
	}()

	return func() {
		cancel()
		<-done
	}
}

// runToOwner runs the layer with the owner's card as its one destination, for every finding.
func (w *world) runToOwner(sources ...registration) (stop func()) {
	return w.run([]alerting.Destination{alerting.NewOwnerCard(w.owner, mainBot, nil)}, sources...)
}

type registration struct {
	source alerting.Source
	timing alerting.Timing
}

// at waits until d after the world began, and until every goroutine waits.
func (w *world) at(d time.Duration) {
	time.Sleep(time.Until(w.start.Add(d)))
	synctest.Wait()
}

// open returns the open findings of a source.
func (w *world) open(source string) []alertingstore.Finding {
	w.t.Helper()

	open, err := w.store.ListOpen(w.t.Context(), source)
	require.NoError(w.t, err)

	return open
}

// recent returns every finding of a source, the newest first.
func (w *world) recent(source string) []alertingstore.Finding {
	w.t.Helper()

	recent, err := w.store.ListRecent(w.t.Context(), source, alertingstore.MaxRecent)
	require.NoError(w.t, err)

	return recent
}

// fakeSource returns what the test set, and records when it was read and its since.
type fakeSource struct {
	name string

	mu       sync.Mutex
	findings []alerting.Finding
	err      error
	reads    []time.Time
	sinces   []time.Time
	// hold, when set, makes a read wait for its context to end, then for hold, before it returns.
	hold time.Duration
	// ended records how a held read ended.
	ended error
	// scope is the Scope of what a read covers.
	scope map[string]string
}

func (s *fakeSource) Name() string { return s.name }

func (s *fakeSource) Collect(ctx context.Context, r alerting.Read) (alerting.Collected, error) {
	found, err := s.collect(ctx, r.Since)

	s.mu.Lock()
	scope := s.scope
	s.mu.Unlock()

	return alerting.Collected{Findings: found, Scope: scope}, err
}

func (s *fakeSource) collect(ctx context.Context, since time.Time) ([]alerting.Finding, error) {
	s.mu.Lock()
	s.reads = append(s.reads, time.Now())
	s.sinces = append(s.sinces, since)
	findings, err, hold := append([]alerting.Finding(nil), s.findings...), s.err, s.hold
	s.mu.Unlock()

	if hold > 0 {
		<-ctx.Done()
		time.Sleep(hold)

		s.mu.Lock()
		s.ended = ctx.Err()
		s.mu.Unlock()

		return nil, ctx.Err()
	}

	return findings, err
}

func (s *fakeSource) set(findings ...alerting.Finding) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.findings = findings
}

// covers sets the Scope of the next reads.
func (s *fakeSource) covers(scope map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.scope = scope
}

func (s *fakeSource) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.err = err
}

func (s *fakeSource) readTimes() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]time.Time(nil), s.reads...)
}

// channelsSink is the owner's Channels: it keeps the cards it was asked to send.
type channelsSink struct {
	mu    sync.Mutex
	cards []sentCard
}

type sentCard struct {
	bot, chatID, title, text string
}

func (c *channelsSink) TellOwner(_ context.Context, bot, chatID, title, text string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.cards = append(c.cards, sentCard{bot: bot, chatID: chatID, title: title, text: text})
}

func (c *channelsSink) titles() []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	titles := make([]string, 0, len(c.cards))
	for _, card := range c.cards {
		titles = append(titles, card.title)
	}

	return titles
}

func (c *channelsSink) sent() []sentCard {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]sentCard(nil), c.cards...)
}

// ec2 is a made-up cost finding.
func ec2(severity alerting.Severity) alerting.Finding {
	return alerting.Finding{
		Fingerprint: alerting.Fingerprint{Subject: "Amazon EC2", Rule: "daily-rise"},
		Title:       "Amazon EC2 costs more", Severity: severity,
		Labels: map[string]string{"service": "Amazon EC2"},
		Blocks: []alerting.Block{{Kind: alerting.BlockText, Text: "Daily cost rose for 3 days."}},
	}
}

func every10s(t alerting.Timing) alerting.Timing {
	t.Every = 10 * time.Second

	return t
}

// botsSink is the Bots' main chats: it keeps the wake-ups it was asked to write.
type botsSink struct {
	mu    sync.Mutex
	wakes []sentWake
}

type sentWake struct {
	bot, text string
}

func (b *botsSink) WakeMainChat(_ context.Context, bot, text string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.wakes = append(b.wakes, sentWake{bot: bot, text: text})

	return "chat_" + bot, nil
}

func (b *botsSink) woken() []sentWake {
	b.mu.Lock()
	defer b.mu.Unlock()

	return append([]sentWake(nil), b.wakes...)
}

// syncBuffer is a buffer the layer's goroutines write to and the test reads.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}
