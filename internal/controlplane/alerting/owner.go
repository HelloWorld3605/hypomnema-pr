package alerting

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// What the owner sees and sets of the alerting layer (issue #1757, plan step 5): each registered source with its
// settings and how its reads stand, switching a source on or off with its Connection and Bot, and the findings.

// Health is how a source's reads stand: Grafana's rule health, ok, error and nodata (state/manager.go
// StatesToRuleStatus), with Prometheus's unknown for a target not scraped yet (scrape/target.go HealthUnknown).
type Health string

// The healths.
const (
	// HealthOff is a source the owner switched off: it is never read.
	HealthOff Health = "off"
	// HealthUnknown is a source switched on that has not been read yet; its first read comes on its schedule.
	HealthUnknown Health = "unknown"
	// HealthOK is a source whose last read succeeded within StaleAfter of its interval.
	HealthOK Health = "ok"
	// HealthStale is a source with no read that succeeded for StaleAfter of its intervals.
	HealthStale Health = "stale"
	// HealthFailed is a source whose last read since the server started failed.
	HealthFailed Health = "failed"
)

// StaleAfter is how many of a source's intervals may go by without a read that succeeded before it is stale:
// Grafana's missing_series_evals_to_resolve, 2 by default (state/manager.go:641 stateIsStale,
// models/alert_rule_test.go:1042).
const StaleAfter = 2

// SourceStatus is a registered source as the owner sees it.
type SourceStatus struct {
	Name    string
	Enabled bool
	// Connection is the Connection it reads, such as "aws:main-read"; empty for none.
	Connection string
	// Integration is the Integration its Connection must be of; empty for a source that takes none.
	Integration string
	// Bot is the Bot a new or escalated finding wakes; empty for none.
	Bot string
	// Every is how often it is read.
	Every time.Duration
	// LastSuccess is the tick of its last read that got fresh data through Connection, kept in the store; nil for
	// none.
	LastSuccess *time.Time
	// LastAttempt is the tick of its last read since the server started, whatever its end, and LastError why it
	// failed, empty when it did not; nil and empty when it was not read since.
	LastAttempt *time.Time
	LastError   string
	// PaidToday is the paid requests made today (UTC) against PaidCap; PaidCap is 0 for a source that pays nothing.
	PaidToday int
	PaidCap   int
	Health    Health
}

// SourceChange is what the owner changes of a source. A nil field keeps what the source has; an empty Bot names none.
type SourceChange struct {
	Enabled    bool
	Connection *string
	Bot        *string
}

// Directory is what the owner's settings of a source are checked against: the Connections and the Bots.
type Directory interface {
	// Connection is nil when integration has a Connection label, and storeerr.ErrNotFound when it has none.
	Connection(ctx context.Context, integration, label string) error
	// Bot is nil when the Bot exists, and storeerr.ErrNotFound when it does not.
	Bot(ctx context.Context, id string) error
}

// ErrUnknownSource is a source no registry holds.
var ErrUnknownSource = fmt.Errorf("%w: no alerting source has this name", storeerr.ErrNotFound)

// Sources returns each registered source with its settings and how its reads stand, by name. A source the owner
// never set is off.
func (a *Alerting) Sources(ctx context.Context) ([]SourceStatus, error) {
	stored, err := a.store.ListSources(ctx)
	if err != nil {
		return nil, err
	}

	byName := make(map[string]alertingstore.Source, len(stored))
	for _, s := range stored {
		byName[s.Name] = s
	}

	now := time.Now()
	out := make([]SourceStatus, 0, len(stored))

	for _, r := range a.registry.list() {
		s, ok := byName[r.source.Name()]
		if !ok {
			s = alertingstore.Source{SourceSettings: alertingstore.SourceSettings{Name: r.source.Name()}}
		}

		out = append(out, a.status(r, s, now))
	}

	return out, nil
}

// Source returns a registered source as the owner sees it, or ErrUnknownSource.
func (a *Alerting) Source(ctx context.Context, name string) (SourceStatus, error) {
	r, ok := a.registry.get(name)
	if !ok {
		return SourceStatus{}, fmt.Errorf("%w: %q", ErrUnknownSource, name)
	}

	s, err := a.store.GetSource(ctx, name)
	switch {
	case errors.Is(err, storeerr.ErrNotFound):
		s = alertingstore.Source{SourceSettings: alertingstore.SourceSettings{Name: name}}
	case err != nil:
		return SourceStatus{}, err
	}

	return a.status(r, s, time.Now()), nil
}

// errConnectionChanged signals that an omitted Connection changed between pre-check and the write transaction.
var errConnectionChanged = errors.New("alerting source connection changed concurrently")

// SetSource switches a registered source on or off and names its Connection and Bot, after checking them: the
// Connection must exist and be of the source's Integration, and a source that takes one is on only with one; the Bot
// must exist. A Connection that is not changed is checked only when the source is switched on, so a source whose
// Connection was removed can still be switched off. Omitted fields are preserved inside the write transaction so
// concurrent updates do not overwrite each other. Switching a source on reads nothing at once: its first read comes on
// its schedule.
func (a *Alerting) SetSource(ctx context.Context, name string, change SourceChange) (SourceStatus, error) {
	r, ok := a.registry.get(name)
	if !ok {
		return SourceStatus{}, fmt.Errorf("%w: %q", ErrUnknownSource, name)
	}

	var connPtr *string
	if change.Connection != nil {
		c := strings.TrimSpace(*change.Connection)
		connPtr = &c
	}

	var botPtr *string
	if change.Bot != nil {
		b := strings.TrimSpace(*change.Bot)
		botPtr = &b
	}

	if connPtr != nil {
		if err := a.checkConnection(ctx, r.source, alertingstore.SourceSettings{
			Name: name, Enabled: change.Enabled, Connection: *connPtr,
		}); err != nil {
			return SourceStatus{}, err
		}
	}

	var (
		checkedConn bool
		validConn   string
	)

	if connPtr == nil && change.Enabled {
		current, err := a.store.GetSource(ctx, name)
		if err != nil && !errors.Is(err, storeerr.ErrNotFound) {
			return SourceStatus{}, err
		}

		if err := a.checkConnection(ctx, r.source, alertingstore.SourceSettings{
			Name: name, Enabled: true, Connection: current.Connection,
		}); err != nil {
			return SourceStatus{}, err
		}

		checkedConn, validConn = true, current.Connection
	}

	if botPtr != nil && *botPtr != "" {
		if err := a.checkBot(ctx, *botPtr); err != nil {
			return SourceStatus{}, err
		}
	}

	for {
		var observedConn string

		updated, err := a.store.UpdateSource(ctx, name, func(
			current alertingstore.SourceSettings,
		) (alertingstore.SourceSettings, error) {
			next := current
			next.Name, next.Enabled = name, change.Enabled

			if connPtr != nil {
				next.Connection = *connPtr
			}

			if botPtr != nil {
				next.Bot = *botPtr
			}

			if connPtr == nil && next.Enabled && (!checkedConn || next.Connection != validConn) {
				observedConn = next.Connection

				return alertingstore.SourceSettings{}, errConnectionChanged
			}

			return next, nil
		})
		if errors.Is(err, errConnectionChanged) {
			if err := ctx.Err(); err != nil {
				return SourceStatus{}, err
			}

			if err := a.checkConnection(ctx, r.source, alertingstore.SourceSettings{
				Name: name, Enabled: true, Connection: observedConn,
			}); err != nil {
				return SourceStatus{}, err
			}

			checkedConn, validConn = true, observedConn

			continue
		}

		if err != nil {
			return SourceStatus{}, err
		}

		return a.status(r, updated, time.Now()), nil
	}
}

func (a *Alerting) checkConnection(ctx context.Context, s Source, set alertingstore.SourceSettings) error {
	connected, ok := s.(Connected)
	if !ok {
		if set.Connection != "" {
			return fmt.Errorf("%w: source %s reads through no Connection", storeerr.ErrInvalid, s.Name())
		}

		return nil
	}

	integration := connected.Integration()

	if set.Connection == "" {
		if set.Enabled {
			return fmt.Errorf("%w: source %s reads through a Connection of %s, such as %s:main-read; name one with "+
				"--connection", storeerr.ErrInvalid, s.Name(), integration, integration)
		}

		return nil
	}

	of, label, found := strings.Cut(set.Connection, ":")
	if !found || of != integration || label == "" {
		return fmt.Errorf("%w: source %s reads through a Connection of %s, such as %s:main-read, not %q",
			storeerr.ErrInvalid, s.Name(), integration, integration, set.Connection)
	}

	if a.directory == nil {
		return fmt.Errorf("%w: this server checks no Connection", storeerr.ErrInvalid)
	}

	if err := a.directory.Connection(ctx, of, label); err != nil {
		if errors.Is(err, storeerr.ErrNotFound) {
			return fmt.Errorf("%w: there is no Connection %s; `hypomnema integrations list` shows them",
				storeerr.ErrInvalid, set.Connection)
		}

		return err
	}

	return nil
}

func (a *Alerting) checkBot(ctx context.Context, bot string) error {
	if a.directory == nil {
		return fmt.Errorf("%w: this server checks no Bot", storeerr.ErrInvalid)
	}

	if err := a.directory.Bot(ctx, bot); err != nil {
		if errors.Is(err, storeerr.ErrNotFound) {
			return fmt.Errorf("%w: there is no Bot %s; `hypomnema bots list` shows them", storeerr.ErrInvalid, bot)
		}

		return err
	}

	return nil
}

// status is a source as the owner sees it at now.
func (a *Alerting) status(r registered, s alertingstore.Source, now time.Time) SourceStatus {
	out := SourceStatus{
		Name: s.Name, Enabled: s.Enabled, Connection: s.Connection, Bot: s.Bot, Every: r.timing.Every,
		LastSuccess: s.LastCollectedAt,
	}

	if c, ok := r.source.(Connected); ok {
		out.Integration = c.Integration()
	}

	if p, ok := r.source.(Paid); ok {
		out.PaidCap = p.DailyPaidCap()
		if s.PaidDay == now.UTC().Format(time.DateOnly) {
			out.PaidToday = s.PaidRequests
		}
	}

	a.mu.Lock()
	last, attempted := a.attempts[s.Name]
	a.mu.Unlock()

	// An attempt of another Connection, set before, is not this one's.
	if attempted && last.connection == s.Connection {
		out.LastAttempt = &last.at
		if last.err != nil {
			out.LastError = last.err.Error()
		}
	}

	out.Health = health(out, s.UpdatedAt, now)

	return out
}

// health is how a source's reads stand at now. A source never read that succeeded is stale once StaleAfter of its
// intervals went by since the owner last set it.
func health(s SourceStatus, setAt, now time.Time) Health {
	stale := StaleAfter * s.Every

	switch {
	case !s.Enabled:
		return HealthOff
	case s.LastError != "":
		return HealthFailed
	case s.LastSuccess != nil && now.Sub(*s.LastSuccess) >= stale:
		return HealthStale
	case s.LastSuccess != nil:
		return HealthOK
	case !setAt.IsZero() && now.Sub(setAt) >= stale:
		return HealthStale
	default:
		return HealthUnknown
	}
}

// FindingsQuery is which findings the owner lists.
type FindingsQuery struct {
	// All lists the resolved ones too, up to alertingstore.MaxRecent, the newest first; otherwise only the open
	// ones, the oldest first.
	All bool
	// Source is one source's; empty for every source's.
	Source string
}

// Findings returns the findings the query names.
func (a *Alerting) Findings(ctx context.Context, q FindingsQuery) ([]alertingstore.Finding, error) {
	if q.All {
		return a.store.ListRecent(ctx, q.Source, alertingstore.MaxRecent)
	}

	return a.store.ListOpen(ctx, q.Source)
}
