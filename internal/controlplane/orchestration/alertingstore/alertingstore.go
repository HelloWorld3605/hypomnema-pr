// Package alertingstore keeps what the alerting layer found and read (issue #1757), a domain store of the
// orchestration database, as the other orchestration/*store packages are (docs/conventions.md, "Layout and
// boundaries"). It imports the generated store and never the root package, and holds no alerting logic: when a
// finding fires, resolves or is told is internal/controlplane/alerting's to decide; this package only keeps the rows
// and makes the writes that must be atomic.
//
// Three things are kept:
//   - Findings: one row per episode of a condition, keyed by its fingerprint (source, subject, rule), with at most
//     one open row per fingerprint, as Versus's vs_detection_episodes (pkg/storage/migrations/
//     013_detection_episodes.sql); a resolved row stays as history. Its states and times are Grafana's alert
//     state's (pkg/services/ngalert/state/state.go), its fields Robusta's Finding (core/reporting/base.py).
//   - A cost source's stored answers by day and service, reused by later reads and marked stale when a read fails
//     (decisions 6 and 8 of #1757).
//   - Each source's settings and counters: on or off, its Connection and Bot, the paid requests of a day and the
//     last wake-up of its Bot.
package alertingstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/storeutil"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Severity is how bad a finding is, Versus's three (pkg/kubernetes/issue_service.go: critical, warning, info).
type Severity string

// The severities, from the least.
const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityCritical Severity = "critical"
)

// Valid says whether s is a severity.
func (s Severity) Valid() bool {
	return s == SeverityInfo || s == SeverityWarning || s == SeverityCritical
}

// State is where a finding stands, Grafana's Pending, Alerting, Recovering and Normal
// (pkg/services/ngalert/state/state.go) named as #1757 decision 4 names them.
type State string

// The states of a finding. Every state but resolved is open.
const (
	StatePending    State = "pending"
	StateFiring     State = "firing"
	StateRecovering State = "recovering"
	StateResolved   State = "resolved"
)

// Open says whether s is an open state.
func (s State) Open() bool { return s == StatePending || s == StateFiring || s == StateRecovering }

// Fingerprint names one condition: what found it, what it is about and which rule it broke (Robusta's fingerprint
// of subject and aggregation key, core/reporting/base.py; Versus's fingerprint).
type Fingerprint struct {
	Source  string
	Subject string
	Rule    string
}

func (f Fingerprint) valid() bool { return f.Source != "" && f.Subject != "" && f.Rule != "" }

// BlockKind is what a block of a finding holds.
type BlockKind string

// The kinds of a block, after Robusta's MarkdownBlock, TableBlock, LinksBlock and FileBlock
// (core/reporting/blocks.py).
const (
	BlockText  BlockKind = "text"
	BlockTable BlockKind = "table"
	BlockLink  BlockKind = "link"
	BlockFile  BlockKind = "file"
)

// Block is one part of a finding's body. Only the fields of its kind are set: Text for text; Headers and Rows for a
// table; URL and Name for a link; Name and Content for a file.
type Block struct {
	Kind    BlockKind  `json:"kind"`
	Text    string     `json:"text,omitempty"`
	Headers []string   `json:"headers,omitempty"`
	Rows    [][]string `json:"rows,omitempty"`
	URL     string     `json:"url,omitempty"`
	Name    string     `json:"name,omitempty"`
	Content string     `json:"content,omitempty"`
}

func (b Block) valid() bool {
	switch b.Kind {
	case BlockText:
		return b.Text != ""
	case BlockTable:
		return len(b.Headers) > 0
	case BlockLink:
		return b.URL != ""
	case BlockFile:
		return b.Name != ""
	default:
		return false
	}
}

// Observation is what a rule saw of a condition: the fields of its finding that a later look may change.
type Observation struct {
	Fingerprint
	Title    string
	Severity Severity
	Labels   map[string]string
	Blocks   []Block
}

// Finding is one episode of a condition.
type Finding struct {
	ID string
	Fingerprint
	Title    string
	Severity Severity
	Labels   map[string]string
	Blocks   []Block
	State    State
	// StartsAt is when the condition was first seen, LastSeenAt when it was last seen, EndsAt when the episode was
	// resolved (nil while it is open), StateChangedAt when its state last changed.
	StartsAt       time.Time
	LastSeenAt     time.Time
	EndsAt         *time.Time
	StateChangedAt time.Time
	// NotifiedAt and NotifiedSeverity are the last notice about the finding; nil and empty before the first.
	NotifiedAt       *time.Time
	NotifiedSeverity Severity
}

// Cost is a cost source's answer for one service on one day.
type Cost struct {
	// Day is an ISO date in UTC ("2026-12-02"), as Cost Explorer's TimePeriod.
	Day     string
	Service string
	Amount  float64
	Unit    string
	// ReadAt is when the answer was stored; Stale says a later read failed to refresh it.
	ReadAt time.Time
	Stale  bool
}

// SourceSettings is how the owner set a source.
type SourceSettings struct {
	Name    string
	Enabled bool
	// Connection is the Connection the source reads, such as "aws:main-read".
	Connection string
	// Bot is the Bot a new or escalated finding wakes; empty for none.
	Bot string
}

// Source is a source's settings and counters.
type Source struct {
	SourceSettings
	// PaidRequests counts the paid requests made on PaidDay.
	PaidRequests int
	PaidDay      string
	// LastWokeAt is the last time the source woke its Bot, LastCollectedAt the end of its last read; nil for never.
	LastWokeAt      *time.Time
	LastCollectedAt *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// MaxRecent bounds one listing of recent findings.
const MaxRecent = 500

// Store keeps the alerting layer's rows.
type Store struct {
	db     *sql.DB
	readDB *sql.DB
	clock  platform.Clock
	newID  func(prefix string) string
	// signal wakes the orchestration's event readers after each commit.
	signal func()
}

// New returns the Store over the orchestration database.
func New(db *sql.DB, clock platform.Clock, newID func(prefix string) string, signal func()) *Store {
	return &Store{db: db, readDB: db, clock: clock, newID: newID, signal: signal}
}

// WithReadDB routes read-only queries to db for WAL concurrency (issue #1895).
func (s *Store) WithReadDB(db *sql.DB) *Store {
	if db != nil {
		s.readDB = db
	}

	return s
}

func (s *Store) write(ctx context.Context, fn func(q *store.Queries, now int64) error) error {
	return storeutil.Write(ctx, s.db, s.clock, s.signal, fn)
}

func (s *Store) read() *store.Queries { return store.New(s.readDB) }

// Observe opens a finding for the observation's fingerprint in state, pending or firing, when none is open, and
// otherwise updates the open one's title, severity, labels, blocks and last seen, leaving its state. It says whether
// it opened one. Two concurrent calls for one fingerprint open one row: the write runs in one transaction that takes
// the write lock when it begins (internal/shared/sqlite), and the partial unique index refuses a second open row.
func (s *Store) Observe(ctx context.Context, o Observation, state State) (Finding, bool, error) {
	if !o.valid() || !o.Severity.Valid() || (state != StatePending && state != StateFiring) {
		return Finding{}, false, fmt.Errorf("%w: a finding needs a source, subject, rule and severity, and opens "+
			"pending or firing", storeerr.ErrInvalid)
	}

	labels, blocks, err := encode(o.Labels, o.Blocks)
	if err != nil {
		return Finding{}, false, err
	}

	var (
		row    store.AlertingFinding
		opened bool
	)

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		open, err := q.GetOpenAlertingFinding(ctx, openParams(o.Fingerprint))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			opened = true
			id := s.newID("fnd")
			if err := q.InsertAlertingFinding(ctx, store.InsertAlertingFindingParams{
				ID: id, Source: o.Source, Subject: o.Subject, Rule: o.Rule, Title: o.Title,
				Severity: string(o.Severity), Labels: labels, Blocks: blocks, State: string(state), Now: now,
			}); err != nil {
				return fmt.Errorf("opening the finding: %w", err)
			}

			row, err = q.GetAlertingFinding(ctx, id)

			return err
		case err != nil:
			return fmt.Errorf("reading the open finding: %w", err)
		}

		if err := q.UpdateOpenAlertingFinding(ctx, store.UpdateOpenAlertingFindingParams{
			Title: o.Title, Severity: string(o.Severity), Labels: labels, Blocks: blocks, Now: now, ID: open.ID,
		}); err != nil {
			return fmt.Errorf("updating the finding: %w", err)
		}

		row, err = q.GetAlertingFinding(ctx, open.ID)

		return err
	})
	if err != nil {
		return Finding{}, false, err
	}

	f, err := findingFromRow(row)

	return f, opened, err
}

// OpenFinding returns the open finding of a fingerprint, or storeerr.ErrNotFound.
func (s *Store) OpenFinding(ctx context.Context, fp Fingerprint) (Finding, error) {
	row, err := s.read().GetOpenAlertingFinding(ctx, openParams(fp))
	if err != nil {
		return Finding{}, storeutil.NotFound(err, "open finding", fp.Source+"/"+fp.Subject+"/"+fp.Rule)
	}

	return findingFromRow(row)
}

// GetFinding returns a finding, open or resolved.
func (s *Store) GetFinding(ctx context.Context, id string) (Finding, error) {
	row, err := s.read().GetAlertingFinding(ctx, id)
	if err != nil {
		return Finding{}, storeutil.NotFound(err, "finding", id)
	}

	return findingFromRow(row)
}

// SetState moves an open finding from one open state to another, only while it is still in from:
// storeerr.ErrConflict when it is not (a concurrent move or a resolve came first). Resolving is Resolve.
func (s *Store) SetState(ctx context.Context, id string, from, to State) error {
	if !from.Open() || !to.Open() {
		return fmt.Errorf("%w: a finding moves between open states; resolving is Resolve", storeerr.ErrInvalid)
	}

	return s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.SetAlertingFindingState(ctx, store.SetAlertingFindingStateParams{
			ToState: string(to), Now: now, ID: id, FromState: string(from),
		})
		if err != nil {
			return fmt.Errorf("moving finding %s: %w", id, err)
		}

		if n == 0 {
			return s.missOrConflict(ctx, q, id, "is not "+string(from))
		}

		return nil
	})
}

// Resolve ends an open finding; it stays as history, and the next observation of its fingerprint opens a new one.
// storeerr.ErrConflict when it was already resolved.
func (s *Store) Resolve(ctx context.Context, id string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.ResolveAlertingFinding(ctx, store.ResolveAlertingFindingParams{Now: now, ID: id})
		if err != nil {
			return fmt.Errorf("resolving finding %s: %w", id, err)
		}

		if n == 0 {
			return s.missOrConflict(ctx, q, id, "is already resolved")
		}

		return nil
	})
}

// RecordNotice records that a notice about a finding was sent now at a severity (Grafana's LastSentAt, Versus's
// highest_notified_severity).
func (s *Store) RecordNotice(ctx context.Context, id string, severity Severity) error {
	if !severity.Valid() {
		return fmt.Errorf("%w: severity %q", storeerr.ErrInvalid, severity)
	}

	return s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.RecordAlertingNotice(ctx, store.RecordAlertingNoticeParams{
			Now: now, Severity: string(severity), ID: id,
		})
		if err != nil {
			return fmt.Errorf("recording the notice of finding %s: %w", id, err)
		}

		if n == 0 {
			return fmt.Errorf("%w: finding %s", storeerr.ErrNotFound, id)
		}

		return nil
	})
}

// ListOpen returns the open findings of a source, or of every source when source is empty, the oldest first.
func (s *Store) ListOpen(ctx context.Context, source string) ([]Finding, error) {
	rows, err := s.read().ListOpenAlertingFindings(ctx, source)
	if err != nil {
		return nil, fmt.Errorf("listing the open findings: %w", err)
	}

	return findingsFromRows(rows)
}

// ListRecent returns up to limit findings, open and resolved, of a source or of every source, the newest first.
// limit is held between 1 and MaxRecent.
func (s *Store) ListRecent(ctx context.Context, source string, limit int) ([]Finding, error) {
	rows, err := s.read().ListRecentAlertingFindings(ctx, store.ListRecentAlertingFindingsParams{
		Source: source, MaxRows: int64(min(max(limit, 1), MaxRecent)),
	})
	if err != nil {
		return nil, fmt.Errorf("listing the recent findings: %w", err)
	}

	return findingsFromRows(rows)
}

// UpsertCosts stores a source's answers, replacing the rows of the same day and service and clearing their stale
// mark, all in one transaction; storing the same answer twice leaves the same rows.
func (s *Store) UpsertCosts(ctx context.Context, source string, costs []Cost) error {
	if source == "" {
		return fmt.Errorf("%w: a cost needs its source", storeerr.ErrInvalid)
	}

	for _, c := range costs {
		if !validDay(c.Day) || c.Service == "" || c.Unit == "" {
			return fmt.Errorf("%w: cost of %q on %q", storeerr.ErrInvalid, c.Service, c.Day)
		}
	}

	return s.write(ctx, func(q *store.Queries, now int64) error {
		for _, c := range costs {
			if err := q.UpsertAlertingCost(ctx, store.UpsertAlertingCostParams{
				Source: source, Day: c.Day, Service: c.Service, Amount: c.Amount, Unit: c.Unit, Now: now,
			}); err != nil {
				return fmt.Errorf("storing the cost of %s on %s: %w", c.Service, c.Day, err)
			}
		}

		return nil
	})
}

// Costs returns a source's stored answers for the days from first to last, both included, by day and service.
func (s *Store) Costs(ctx context.Context, source, first, last string) ([]Cost, error) {
	if !validDay(first) || !validDay(last) {
		return nil, fmt.Errorf("%w: days %q to %q", storeerr.ErrInvalid, first, last)
	}

	rows, err := s.read().ListAlertingCosts(ctx, store.ListAlertingCostsParams{
		Source: source, FirstDay: first, LastDay: last,
	})
	if err != nil {
		return nil, fmt.Errorf("reading the costs: %w", err)
	}

	costs := make([]Cost, 0, len(rows))
	for _, r := range rows {
		costs = append(costs, Cost{
			Day: r.Day, Service: r.Service, Amount: r.Amount, Unit: r.Unit, ReadAt: storeutil.Millis(r.ReadAt),
			Stale: r.Stale != 0,
		})
	}

	return costs, nil
}

// LatestCostDay returns the last day a source has an answer stored for, and false when it has none.
func (s *Store) LatestCostDay(ctx context.Context, source string) (string, bool, error) {
	day, err := s.read().LatestAlertingCostDay(ctx, source)
	if err != nil {
		return "", false, fmt.Errorf("reading the last cost day: %w", err)
	}

	return day, day != "", nil
}

// MarkCostsStale marks a source's stored answers for the days from first to last stale, after a read that could not
// refresh them, and says how many rows it marked.
func (s *Store) MarkCostsStale(ctx context.Context, source, first, last string) (int, error) {
	if !validDay(first) || !validDay(last) {
		return 0, fmt.Errorf("%w: days %q to %q", storeerr.ErrInvalid, first, last)
	}

	var marked int64

	err := s.write(ctx, func(q *store.Queries, _ int64) error {
		var err error

		marked, err = q.MarkAlertingCostsStale(ctx, store.MarkAlertingCostsStaleParams{
			Source: source, FirstDay: first, LastDay: last,
		})
		if err != nil {
			return fmt.Errorf("marking the costs stale: %w", err)
		}

		return nil
	})

	return int(marked), err
}

// SetSource writes a source's settings, making the source when it has none; its counters stay.
func (s *Store) SetSource(ctx context.Context, set SourceSettings) error {
	if set.Name == "" {
		return fmt.Errorf("%w: a source needs its name", storeerr.ErrInvalid)
	}

	return s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.UpsertAlertingSource(ctx, store.UpsertAlertingSourceParams{
			Name: set.Name, Enabled: boolInt(set.Enabled), Connection: set.Connection,
			Bot: sql.NullString{String: set.Bot, Valid: set.Bot != ""}, Now: now,
		}); err != nil {
			return fmt.Errorf("setting source %s: %w", set.Name, err)
		}

		return nil
	})
}

// UpdateSource reads and writes a source's settings in one transaction so concurrent updates preserve omitted fields.
// When the source was never set, fn receives SourceSettings{Name: name}. Returning an error from fn aborts without
// writing. fn runs under the SQLite write lock and must not access the database.
func (s *Store) UpdateSource(
	ctx context.Context, name string, fn func(current SourceSettings) (SourceSettings, error),
) (Source, error) {
	if name == "" {
		return Source{}, fmt.Errorf("%w: a source needs its name", storeerr.ErrInvalid)
	}

	var updated store.AlertingSource

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		current := SourceSettings{Name: name}

		row, err := q.GetAlertingSource(ctx, name)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return fmt.Errorf("reading source %s: %w", name, err)
		default:
			current = sourceFromRow(row).SourceSettings
		}

		next, err := fn(current)
		if err != nil {
			return err
		}

		next.Name = name

		if err := q.UpsertAlertingSource(ctx, store.UpsertAlertingSourceParams{
			Name: next.Name, Enabled: boolInt(next.Enabled), Connection: next.Connection,
			Bot: sql.NullString{String: next.Bot, Valid: next.Bot != ""}, Now: now,
		}); err != nil {
			return fmt.Errorf("setting source %s: %w", name, err)
		}

		updated, err = q.GetAlertingSource(ctx, name)
		if err != nil {
			return fmt.Errorf("reading updated source %s: %w", name, err)
		}

		return nil
	})
	if err != nil {
		return Source{}, err
	}

	return sourceFromRow(updated), nil
}

// GetSource returns a source, or storeerr.ErrNotFound when it was never set.
func (s *Store) GetSource(ctx context.Context, name string) (Source, error) {
	row, err := s.read().GetAlertingSource(ctx, name)
	if err != nil {
		return Source{}, storeutil.NotFound(err, "alerting source", name)
	}

	return sourceFromRow(row), nil
}

// ListSources returns every source that was set, by name.
func (s *Store) ListSources(ctx context.Context) ([]Source, error) {
	rows, err := s.read().ListAlertingSources(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the alerting sources: %w", err)
	}

	sources := make([]Source, 0, len(rows))
	for _, r := range rows {
		sources = append(sources, sourceFromRow(r))
	}

	return sources, nil
}

// TakePaidRequest counts one paid request of a source on the day it is made, the UTC date of the store's clock taken
// inside the write, when fewer than limit were made that day, and says whether it was counted; concurrent calls
// never count past limit. The day is the write's, not the caller's, so a call that waited past midnight counts on
// the new day; a day earlier than the one counted, after the clock stepped back, is refused rather than resetting
// the count. A source that was never set is storeerr.ErrNotFound.
func (s *Store) TakePaidRequest(ctx context.Context, name string, limit int) (bool, error) {
	return s.take(ctx, name, func(q *store.Queries, now int64) (int64, error) {
		return q.TakeAlertingPaidRequest(ctx, store.TakeAlertingPaidRequestParams{
			Day: time.UnixMilli(now).UTC().Format(time.DateOnly), Name: name, MaxRequests: int64(limit),
		})
	})
}

// TakeWake records a wake-up of a source's Bot now when the last was at least every ago, or there was none, and
// says whether it recorded one; of concurrent calls within every, one is recorded.
func (s *Store) TakeWake(ctx context.Context, name string, every time.Duration) (bool, error) {
	return s.take(ctx, name, func(q *store.Queries, now int64) (int64, error) {
		return q.TakeAlertingWake(ctx, store.TakeAlertingWakeParams{
			Now: now, Name: name, NotAfter: now - every.Milliseconds(),
		})
	})
}

// RecordCollected records the end of a source's last read through connection, the `since` of its next. It belongs
// to that Connection: SetSource with another one forgets it, and a read of a Connection the source no longer reads,
// after the owner switched it during the read, records nothing.
func (s *Store) RecordCollected(ctx context.Context, name, connection string, at time.Time) error {
	return s.write(ctx, func(q *store.Queries, _ int64) error {
		n, err := q.RecordAlertingCollected(ctx, store.RecordAlertingCollectedParams{
			At: at.UnixMilli(), Name: name, Connection: connection,
		})
		if err != nil {
			return fmt.Errorf("recording the read of source %s: %w", name, err)
		}

		if n == 0 {
			if _, err := q.GetAlertingSource(ctx, name); err != nil {
				return storeutil.NotFound(err, "alerting source", name)
			}
		}

		return nil
	})
}

// take runs a guarded counter update and tells a refused one from a missing source.
func (s *Store) take(
	ctx context.Context, name string, update func(q *store.Queries, now int64) (int64, error),
) (bool, error) {
	var taken bool

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := update(q, now)
		if err != nil {
			return fmt.Errorf("updating source %s: %w", name, err)
		}

		if n > 0 {
			taken = true

			return nil
		}

		if _, err := q.GetAlertingSource(ctx, name); err != nil {
			return storeutil.NotFound(err, "alerting source", name)
		}

		return nil
	})
	if err != nil {
		// A count whose write did not commit was not taken.
		return false, err
	}

	return taken, nil
}

// missOrConflict tells a guarded update that changed nothing for a missing finding from one in another state.
func (s *Store) missOrConflict(ctx context.Context, q *store.Queries, id, why string) error {
	if _, err := q.GetAlertingFinding(ctx, id); err != nil {
		return storeutil.NotFound(err, "finding", id)
	}

	return fmt.Errorf("%w: finding %s %s", storeerr.ErrConflict, id, why)
}

func openParams(fp Fingerprint) store.GetOpenAlertingFindingParams {
	return store.GetOpenAlertingFindingParams{Source: fp.Source, Subject: fp.Subject, Rule: fp.Rule}
}

func encode(labels map[string]string, blocks []Block) (string, string, error) {
	for _, b := range blocks {
		if !b.valid() {
			return "", "", fmt.Errorf("%w: a %q block without its content", storeerr.ErrInvalid, b.Kind)
		}
	}

	if labels == nil {
		labels = map[string]string{}
	}

	if blocks == nil {
		blocks = []Block{}
	}

	l, err := json.Marshal(labels)
	if err != nil {
		return "", "", fmt.Errorf("encoding the labels: %w", err)
	}

	b, err := json.Marshal(blocks)
	if err != nil {
		return "", "", fmt.Errorf("encoding the blocks: %w", err)
	}

	return string(l), string(b), nil
}

func findingFromRow(r store.AlertingFinding) (Finding, error) {
	f := Finding{
		ID:          r.ID,
		Fingerprint: Fingerprint{Source: r.Source, Subject: r.Subject, Rule: r.Rule},
		Title:       r.Title, Severity: Severity(r.Severity), State: State(r.State),
		StartsAt: storeutil.Millis(r.StartsAt), LastSeenAt: storeutil.Millis(r.LastSeenAt),
		EndsAt: storeutil.OptionalMillis(r.EndsAt), StateChangedAt: storeutil.Millis(r.StateChangedAt),
		NotifiedAt: storeutil.OptionalMillis(r.NotifiedAt), NotifiedSeverity: Severity(r.NotifiedSeverity.String),
	}

	if err := json.Unmarshal([]byte(r.Labels), &f.Labels); err != nil {
		return Finding{}, fmt.Errorf("reading the labels of finding %s: %w", r.ID, err)
	}

	if err := json.Unmarshal([]byte(r.Blocks), &f.Blocks); err != nil {
		return Finding{}, fmt.Errorf("reading the blocks of finding %s: %w", r.ID, err)
	}

	return f, nil
}

func findingsFromRows(rows []store.AlertingFinding) ([]Finding, error) {
	out := make([]Finding, 0, len(rows))

	for _, r := range rows {
		f, err := findingFromRow(r)
		if err != nil {
			return nil, err
		}

		out = append(out, f)
	}

	return out, nil
}

func sourceFromRow(r store.AlertingSource) Source {
	return Source{
		SourceSettings: SourceSettings{
			Name: r.Name, Enabled: r.Enabled != 0, Connection: r.Connection, Bot: r.BotID.String,
		},
		PaidRequests: int(r.PaidRequests), PaidDay: r.PaidDay,
		LastWokeAt: storeutil.OptionalMillis(r.LastWokeAt), LastCollectedAt: storeutil.OptionalMillis(r.LastCollectedAt),
		CreatedAt: storeutil.Millis(r.CreatedAt), UpdatedAt: storeutil.Millis(r.UpdatedAt),
	}
}

func validDay(day string) bool {
	_, err := time.Parse(time.DateOnly, day)

	return err == nil
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}

	return 0
}
