package alerting_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// paidSource is a source that reads through an AWS Connection and pays for its reads, as the AWS cost source: a
// read that fails still returns what it judged over the last good data, with Failed set.
type paidSource struct {
	mu     sync.Mutex
	failed error
	reads  int
}

func (s *paidSource) Name() string        { return "aws-cost" }
func (s *paidSource) Integration() string { return "aws" }
func (s *paidSource) DailyPaidCap() int   { return 20 }

func (s *paidSource) Collect(context.Context, alerting.Read) (alerting.Collected, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.reads++

	return alerting.Collected{Failed: s.failed}, nil
}

func (s *paidSource) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.failed = err
}

func (s *paidSource) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.reads
}

// directory checks Connections and Bots in the orchestration database, as the control plane's does.
type directory struct{ svc *orchestration.Service }

func (d directory) Connection(ctx context.Context, integration, label string) error {
	_, err := d.svc.ConnectionOf(ctx, integration, label)

	return err
}

func (d directory) Bot(ctx context.Context, id string) error {
	_, err := d.svc.GetBot(ctx, id)

	return err
}

// layer builds the alerting layer over the world's store with the source registered every hour.
func (w *world) layer(source alerting.Source) *alerting.Alerting {
	w.t.Helper()

	registry := alerting.NewRegistry()
	require.NoError(w.t, registry.Register(source, alerting.Timing{Every: time.Hour}))

	return alerting.New(alerting.Config{
		Store: w.store, Registry: registry, Directory: directory{svc: w.svc}, Logger: slog.New(slog.DiscardHandler),
	})
}

// connect records an AWS role Connection, as `hypomnema integrations connect aws` does.
func (w *world) connect(integration, label string) {
	w.t.Helper()

	_, err := w.svc.SaveServiceConnection(w.t.Context(), orchestration.Connection{
		Integration: integration, Label: label, Account: "123456789012", Secret: "integration-" + label,
	}, nil)
	require.NoError(w.t, err)
}

// Scenario: the owner names the AWS cost source's Connection and Bot. A source no code registered is not found. On
// without a Connection, with a Connection of another Integration, with one that does not exist, or with a Bot that
// does not exist, is refused and nothing is kept. A role of the AWS Integration and a Bot by its id are kept; the
// source is on, not read yet, and pays nothing at once. A Bot left out stays; an empty one names none. A source whose
// Connection was removed can still be switched off, but not on.
func TestTheOwnerSetsASourcesConnectionAndBot(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	source := &paidSource{}
	a := w.layer(source)

	w.connect("aws", "main-read")
	w.connect("google", "work")

	vmap, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "vmap"})
	require.NoError(t, err)

	_, err = a.SetSource(ctx, "servers", alerting.SourceChange{Enabled: true})
	require.ErrorIs(t, err, storeerr.ErrNotFound, "no code registered it")

	refused := map[string]alerting.SourceChange{
		"no Connection":                  {Enabled: true},
		"a Connection of another kind":   {Enabled: true, Connection: new("google:work")},
		"a Connection that is not there": {Enabled: true, Connection: new("aws:nobody")},
		"not a Connection":               {Enabled: true, Connection: new("main-read")},
		"a Bot that is not there":        {Enabled: true, Connection: new("aws:main-read"), Bot: new("bot_nobody")},
	}
	for why, change := range refused {
		_, err := a.SetSource(ctx, "aws-cost", change)
		require.ErrorIs(t, err, storeerr.ErrInvalid, why)
	}

	_, err = w.store.GetSource(ctx, "aws-cost")
	require.ErrorIs(t, err, storeerr.ErrNotFound, "nothing refused was kept")

	on, err := a.SetSource(ctx, "aws-cost", alerting.SourceChange{
		Enabled: true, Connection: new("aws:main-read"), Bot: new(vmap.ID),
	})
	require.NoError(t, err)
	assert.Equal(t, alerting.SourceStatus{
		Name: "aws-cost", Enabled: true, Connection: "aws:main-read", Integration: "aws", Bot: vmap.ID,
		Every: time.Hour, PaidCap: 20, Health: alerting.HealthUnknown,
	}, on)
	assert.Zero(t, source.readCount(), "switching on reads and pays nothing")

	kept, err := a.SetSource(ctx, "aws-cost", alerting.SourceChange{Enabled: true})
	require.NoError(t, err)
	assert.Equal(t, vmap.ID, kept.Bot, "a Bot left out stays")
	assert.Equal(t, "aws:main-read", kept.Connection, "a Connection left out stays")

	noBot, err := a.SetSource(ctx, "aws-cost", alerting.SourceChange{Enabled: true, Bot: new("")})
	require.NoError(t, err)
	assert.Empty(t, noBot.Bot)

	_, err = w.svc.RemoveConnection(ctx, "aws", "main-read")
	require.NoError(t, err)

	_, err = a.SetSource(ctx, "aws-cost", alerting.SourceChange{Enabled: true})
	require.ErrorIs(t, err, storeerr.ErrInvalid, "its Connection is gone")

	off, err := a.SetSource(ctx, "aws-cost", alerting.SourceChange{Enabled: false})
	require.NoError(t, err)
	assert.Equal(t, alerting.HealthOff, off.Health)

	listed, err := a.Sources(ctx)
	require.NoError(t, err)
	assert.Equal(t, []alerting.SourceStatus{off}, listed)
}

// Scenario: the AWS cost source is read every hour. Its first read succeeds; its second fails and returns its findings
// over the last good data. The list shows the last read that succeeded, the first, apart from the last attempt, the
// second, with its error, and the source as failed; today's paid requests against the cap. After a restart nothing
// is known of the last attempt, and once two of its intervals went by without a read that succeeded it is stale.
func TestTheSourceListShowsTheLastReadThatSucceededApartFromTheLastAttempt(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		ctx := t.Context()
		source := &paidSource{}
		a := w.layer(source)
		w.connect("aws", "main-read")

		_, err := a.SetSource(ctx, "aws-cost", alerting.SourceChange{Enabled: true, Connection: new("aws:main-read")})
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})

		go func() {
			defer close(done)

			a.Run(ctx)
		}()

		w.at(time.Hour)
		require.Equal(t, 1, source.readCount())

		for range 2 {
			taken, err := w.store.TakePaidRequest(t.Context(), "aws-cost", 20)
			require.NoError(t, err)
			require.True(t, taken)
		}

		read := status(t, a)
		require.NotNil(t, read.LastSuccess)
		require.NotNil(t, read.LastAttempt)
		assert.WithinDuration(t, *read.LastSuccess, *read.LastAttempt, 0, "the one read succeeded")
		assert.Empty(t, read.LastError)
		assert.Equal(t, alerting.HealthOK, read.Health)
		assert.Equal(t, 2, read.PaidToday)
		assert.Equal(t, 20, read.PaidCap)

		source.fail(errors.New("AccessDeniedException: not authorized to perform ce:GetCostAndUsage"))
		w.at(2 * time.Hour)
		require.Equal(t, 2, source.readCount())

		failed := status(t, a)
		require.NotNil(t, failed.LastAttempt)
		assert.Equal(t, read.LastSuccess, failed.LastSuccess, "the failed read is not the last that succeeded")
		assert.WithinDuration(t, read.LastSuccess.Add(time.Hour), *failed.LastAttempt, 0, "the second read")
		assert.Equal(t, "AccessDeniedException: not authorized to perform ce:GetCostAndUsage", failed.LastError)
		assert.Equal(t, alerting.HealthFailed, failed.Health)

		cancel()
		<-done

		restarted := w.layer(source)
		time.Sleep(time.Until(read.LastSuccess.Add(90 * time.Minute)))

		forgot := status(t, restarted)
		assert.Equal(t, read.LastSuccess, forgot.LastSuccess, "the store keeps the last read that succeeded")
		assert.Nil(t, forgot.LastAttempt, "the attempts are kept in memory")
		assert.Equal(t, alerting.HealthOK, forgot.Health, "within two hours of it")

		time.Sleep(time.Until(read.LastSuccess.Add(2 * time.Hour)))
		assert.Equal(t, alerting.HealthStale, status(t, restarted).Health, "two hours without one")
	})
}

func status(t *testing.T, a *alerting.Alerting) alerting.SourceStatus {
	t.Helper()

	listed, err := a.Sources(t.Context())
	require.NoError(t, err)
	require.Len(t, listed, 1)

	return listed[0]
}

// blockingDirectory wraps directory and pauses one named Bot or Connection lookup so a concurrency test can complete a
// second SetSource deterministically while the first is in flight.
type blockingDirectory struct {
	base      directory
	onBot     string
	onConn    string
	entered   chan struct{}
	release   chan struct{}
	enterOnce sync.Once
}

func (d *blockingDirectory) Connection(ctx context.Context, integration, label string) error {
	if d.onConn != "" && label == d.onConn {
		d.enterOnce.Do(func() { close(d.entered) })
		select {
		case <-d.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	return d.base.Connection(ctx, integration, label)
}

func (d *blockingDirectory) Bot(ctx context.Context, id string) error {
	if d.onBot != "" && id == d.onBot {
		d.enterOnce.Do(func() { close(d.entered) })
		select {
		case <-d.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	return d.base.Bot(ctx, id)
}

func (w *world) layerWithDirectory(source alerting.Source, dir alerting.Directory) *alerting.Alerting {
	w.t.Helper()

	registry := alerting.NewRegistry()
	require.NoError(w.t, registry.Register(source, alerting.Timing{Every: time.Hour}))

	return alerting.New(alerting.Config{
		Store: w.store, Registry: registry, Directory: dir, Logger: slog.New(slog.DiscardHandler),
	})
}

// Scenario: two concurrent SetSource calls change disjoint fields of the same source — one changes only the Bot while
// the other changes only the Connection — and neither overwrites the field it omitted. When a concurrent update clears
// the Connection and disables the source, an in-flight enable that omitted Connection is refused rather than writing an
// enabled source with no Connection.
func TestConcurrentSetSourcePreservesOmittedFields(t *testing.T) {
	t.Parallel()

	t.Run("bot update does not overwrite concurrent connection update", func(t *testing.T) {
		t.Parallel()

		w := newWorld(t)
		ctx := t.Context()
		w.connect("aws", "main-read")
		w.connect("aws", "other-read")

		botA, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "bot-a"})
		require.NoError(t, err)
		botB, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "bot-b"})
		require.NoError(t, err)

		dir := &blockingDirectory{
			base:    directory{svc: w.svc},
			onBot:   botB.ID,
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		a := w.layerWithDirectory(&paidSource{}, dir)

		_, err = a.SetSource(ctx, "aws-cost", alerting.SourceChange{
			Enabled: true, Connection: new("aws:main-read"), Bot: new(botA.ID),
		})
		require.NoError(t, err)

		botDone := make(chan error, 1)

		go func() {
			_, err := a.SetSource(ctx, "aws-cost", alerting.SourceChange{
				Enabled: true, Bot: new(botB.ID),
			})
			botDone <- err
		}()

		<-dir.entered

		connUpdated, err := a.SetSource(ctx, "aws-cost", alerting.SourceChange{
			Enabled: true, Connection: new("aws:other-read"),
		})
		require.NoError(t, err)
		assert.Equal(t, "aws:other-read", connUpdated.Connection)
		assert.Equal(t, botA.ID, connUpdated.Bot)

		close(dir.release)
		require.NoError(t, <-botDone)

		got, err := a.Source(ctx, "aws-cost")
		require.NoError(t, err)
		assert.Equal(t, "aws:other-read", got.Connection, "omitted Connection must not be overwritten")
		assert.Equal(t, botB.ID, got.Bot)
	})

	t.Run("connection update does not overwrite concurrent bot update", func(t *testing.T) {
		t.Parallel()

		w := newWorld(t)
		ctx := t.Context()
		w.connect("aws", "main-read")
		w.connect("aws", "other-read")

		botA, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "bot-a"})
		require.NoError(t, err)
		botB, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "bot-b"})
		require.NoError(t, err)

		dir := &blockingDirectory{
			base:    directory{svc: w.svc},
			onConn:  "other-read",
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		a := w.layerWithDirectory(&paidSource{}, dir)

		_, err = a.SetSource(ctx, "aws-cost", alerting.SourceChange{
			Enabled: true, Connection: new("aws:main-read"), Bot: new(botA.ID),
		})
		require.NoError(t, err)

		connDone := make(chan error, 1)

		go func() {
			_, err := a.SetSource(ctx, "aws-cost", alerting.SourceChange{
				Enabled: true, Connection: new("aws:other-read"),
			})
			connDone <- err
		}()

		<-dir.entered

		botUpdated, err := a.SetSource(ctx, "aws-cost", alerting.SourceChange{
			Enabled: true, Bot: new(botB.ID),
		})
		require.NoError(t, err)
		assert.Equal(t, "aws:main-read", botUpdated.Connection)
		assert.Equal(t, botB.ID, botUpdated.Bot)

		close(dir.release)
		require.NoError(t, <-connDone)

		got, err := a.Source(ctx, "aws-cost")
		require.NoError(t, err)
		assert.Equal(t, "aws:other-read", got.Connection)
		assert.Equal(t, botB.ID, got.Bot, "omitted Bot must not be overwritten")
	})

	t.Run("enable omitting connection is refused when concurrent update clears connection", func(t *testing.T) {
		t.Parallel()

		w := newWorld(t)
		ctx := t.Context()
		w.connect("aws", "main-read")

		botA, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "bot-a"})
		require.NoError(t, err)
		botB, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "bot-b"})
		require.NoError(t, err)

		dir := &blockingDirectory{
			base:    directory{svc: w.svc},
			onBot:   botB.ID,
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		a := w.layerWithDirectory(&paidSource{}, dir)

		_, err = a.SetSource(ctx, "aws-cost", alerting.SourceChange{
			Enabled: true, Connection: new("aws:main-read"), Bot: new(botA.ID),
		})
		require.NoError(t, err)

		botDone := make(chan error, 1)

		go func() {
			_, err := a.SetSource(ctx, "aws-cost", alerting.SourceChange{
				Enabled: true, Bot: new(botB.ID),
			})
			botDone <- err
		}()

		<-dir.entered

		cleared, err := a.SetSource(ctx, "aws-cost", alerting.SourceChange{
			Enabled: false, Connection: new(""),
		})
		require.NoError(t, err)
		assert.False(t, cleared.Enabled)
		assert.Empty(t, cleared.Connection)

		close(dir.release)
		require.ErrorIs(t, <-botDone, storeerr.ErrInvalid)

		got, err := a.Source(ctx, "aws-cost")
		require.NoError(t, err)
		assert.False(t, got.Enabled)
		assert.Empty(t, got.Connection)
		assert.Equal(t, botA.ID, got.Bot)
	})
}
