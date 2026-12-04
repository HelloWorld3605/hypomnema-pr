// Package statedb is the node's own SQLite state (issue #32): the Dispatches
// it holds and an outbox of reports the control plane has not acknowledged,
// replayed after every reconnect (Omnara internal/machinedaemon/statedb and
// report_outbox.go at 0ef1711). It is the only package of the node tree that
// uses database/sql.
package statedb

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

// ErrNotFound is returned when the node holds no such Dispatch or report.
var ErrNotFound = errors.New("not found")

// State is how far the node got with a Dispatch.
type State string

// States.
const (
	// StateOffered: the accept report is queued; the worker must not run yet.
	StateOffered State = "offered"
	// StateAccepted: the control plane accepted; the worker may run.
	StateAccepted State = "accepted"
	// StateEnded: the worker ended and its final report is queued.
	StateEnded State = "ended"
)

// Dispatch is one Dispatch the node holds.
type Dispatch struct {
	ID         string
	State      State
	Epoch      int
	Offer      nodeproto.Offer
	Accepted   *nodeproto.Accepted
	ProcessRef string
	// StartQueued says the start report was queued with ProcessRef, in one transaction; an older node wrote the
	// reference alone first (issue #1444).
	StartQueued bool
}

// DB is the node's state.
type DB struct {
	db  *sql.DB
	now func() time.Time
}

// Open opens and migrates the state database at path.
func Open(ctx context.Context, path string, now func() time.Time) (*DB, error) {
	db, err := sqlite.Open(ctx, sqlite.Config{Path: path})
	if err != nil {
		return nil, err
	}

	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return nil, errors.Join(fmt.Errorf("reading migrations: %w", err), db.Close())
	}

	p, err := goose.NewProvider(goose.DialectSQLite3, db, sub)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("loading migrations: %w", err), db.Close())
	}

	if _, err := p.Up(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("migrating the node state: %w", err), db.Close())
	}

	return &DB{db: db, now: now}, nil
}

// Close closes the database.
func (s *DB) Close() error { return s.db.Close() }

// AddOffer records an offered Dispatch and queues its accept report, in one
// transaction. It reports false when the Dispatch is already held.
func (s *DB) AddOffer(ctx context.Context, o nodeproto.Offer, accept nodeproto.Report) (bool, error) {
	offer, err := json.Marshal(o)
	if err != nil {
		return false, fmt.Errorf("encoding offer: %w", err)
	}

	added := false

	err = s.tx(ctx, func(tx *sql.Tx, now int64) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO dispatches (id, state, offer, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT (id) DO NOTHING`, o.DispatchID, string(StateOffered), string(offer), now, now)
		if err != nil {
			return fmt.Errorf("recording offer %s: %w", o.DispatchID, err)
		}

		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}

		added = true

		return enqueue(ctx, tx, now, accept)
	})

	return added, err
}

// Accept records the control plane's accept or reattach response. A Dispatch whose worker ended meanwhile stays
// ended, and its final report, queued at the epoch held before, is queued again at the new epoch, in the same
// transaction: the reattach proved the same process, and a report at the old epoch would be refused as stale (issue
// #1497). With moveAsks, which the daemon gives for a reattach's answer from a control plane that said
// asks_across_epochs at hello, every question and answer-ack still queued for the Dispatch at an earlier epoch takes
// the new one in the same transaction, keeping its report id and its place in the queue (issue #1553, Q1 and Q6;
// Omnara keeps a report's one id, statedb/report.go:204-226, and Kafka's producer an attempt's identity,
// RecordAccumulator.java:1036-1048). It returns the reports moved and the reports queued again, in queue order, for
// the caller to send.
func (s *DB) Accept(ctx context.Context, id string, a nodeproto.Accepted, moveAsks bool) ([]nodeproto.Report, error) {
	raw, err := json.Marshal(a)
	if err != nil {
		return nil, fmt.Errorf("encoding accepted: %w", err)
	}

	var again []nodeproto.Report

	err = s.tx(ctx, func(tx *sql.Tx, now int64) error {
		var state string

		err := tx.QueryRowContext(ctx, `UPDATE dispatches
			SET state = CASE WHEN state = 'ended' THEN 'ended' ELSE 'accepted' END, epoch = ?, accepted = ?,
			    updated_at = ?
			WHERE id = ? RETURNING state`, a.Epoch, string(raw), now, id).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: dispatch %s", ErrNotFound, id)
		}

		if err != nil {
			return fmt.Errorf("recording the accept of %s: %w", id, err)
		}

		if moveAsks {
			if again, err = moveQueuedAsks(ctx, tx, id, a.Epoch); err != nil {
				return err
			}
		}

		if State(state) != StateEnded {
			return nil
		}

		finals, err := requeueFinal(ctx, tx, now, id, a.Epoch)
		again = append(again, finals...)

		return err
	})

	return again, err
}

// askKinds are the reports of a worker's questions that a reattach moves to its epoch (issue #1553, Q1).
var askKinds = []string{nodeproto.ReportQuestion, nodeproto.ReportAnswerAck}

// moveQueuedAsks gives every question and answer-ack of a Dispatch queued at an epoch before epoch that epoch, in
// place: the same report id and the same place in the queue, so a control plane that kept one at the earlier epoch
// finds it by its id (issue #1553, Q1 and Q3).
func moveQueuedAsks(ctx context.Context, tx *sql.Tx, id string, epoch int) ([]nodeproto.Report, error) {
	rows, err := tx.QueryContext(ctx, `SELECT seq, report FROM outbox
		WHERE json_extract(report, '$.dispatch_id') = ? AND json_extract(report, '$.kind') IN (?, ?)
		  AND json_extract(report, '$.epoch') < ?
		ORDER BY seq`, id, askKinds[0], askKinds[1], epoch)
	if err != nil {
		return nil, fmt.Errorf("reading the questions queued for %s: %w", id, err)
	}

	defer func() { _ = rows.Close() }()

	var (
		seqs  []int64
		moved []nodeproto.Report
	)

	for rows.Next() {
		var (
			seq int64
			raw string
		)

		if err := rows.Scan(&seq, &raw); err != nil {
			return nil, err
		}

		var r nodeproto.Report
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, fmt.Errorf("decoding a queued report: %w", err)
		}

		r.Epoch = epoch
		seqs, moved = append(seqs, seq), append(moved, r)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the questions queued for %s: %w", id, err)
	}

	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("reading the questions queued for %s: %w", id, err)
	}

	for i, r := range moved {
		raw, err := json.Marshal(r)
		if err != nil {
			return nil, fmt.Errorf("encoding report %s: %w", r.ReportID, err)
		}

		if _, err := tx.ExecContext(ctx, `UPDATE outbox SET report = ? WHERE seq = ?`, string(raw), seqs[i]); err != nil {
			return nil, fmt.Errorf("moving report %s to epoch %d: %w", r.ReportID, epoch, err)
		}
	}

	return moved, nil
}

// finalKinds are the reports that end a Dispatch (End).
var finalKinds = []string{
	nodeproto.ReportFinished, nodeproto.ReportExited, nodeproto.ReportStopped, nodeproto.ReportLowDisk,
}

// requeueFinal moves the queued final report of an ended Dispatch to epoch, under an id derived from its own (a
// repeat gives the same one, as Orca derives the ids of reports that may repeat): a copy already sent at the old
// epoch is refused as stale, and its answer then finds no report to act on.
func requeueFinal(ctx context.Context, tx *sql.Tx, now int64, id string, epoch int) ([]nodeproto.Report, error) {
	rows, err := tx.QueryContext(ctx, `SELECT report FROM outbox
		WHERE json_extract(report, '$.dispatch_id') = ? AND json_extract(report, '$.kind') IN (?, ?, ?, ?)
		  AND json_extract(report, '$.epoch') < ?
		ORDER BY seq`, id, finalKinds[0], finalKinds[1], finalKinds[2], finalKinds[3], epoch)
	if err != nil {
		return nil, fmt.Errorf("reading the final report of %s: %w", id, err)
	}

	defer func() { _ = rows.Close() }()

	var old []nodeproto.Report

	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}

		var r nodeproto.Report
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, fmt.Errorf("decoding a queued report: %w", err)
		}

		old = append(old, r)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the final report of %s: %w", id, err)
	}

	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("reading the final report of %s: %w", id, err)
	}

	again := make([]nodeproto.Report, 0, len(old))

	for _, r := range old {
		if _, err := tx.ExecContext(ctx, `DELETE FROM outbox WHERE report_id = ?`, r.ReportID); err != nil {
			return nil, fmt.Errorf("removing report %s: %w", r.ReportID, err)
		}

		r.ReportID, r.Epoch = fmt.Sprintf("%s.e%d", r.ReportID, epoch), epoch
		if err := enqueue(ctx, tx, now, r); err != nil {
			return nil, err
		}

		again = append(again, r)
	}

	return again, nil
}

// Start records the process reference and queues its start report in the same transaction.
func (s *DB) Start(ctx context.Context, ref string, report nodeproto.Report) error {
	return s.tx(ctx, func(tx *sql.Tx, now int64) error {
		res, err := tx.ExecContext(ctx, `UPDATE dispatches SET process_ref = ?, start_queued = 1, updated_at = ?
			WHERE id = ?`,
			ref, now, report.DispatchID)
		if err != nil {
			return fmt.Errorf("recording the start of %s: %w", report.DispatchID, err)
		}

		if n, _ := res.RowsAffected(); n != 1 {
			return fmt.Errorf("%w: dispatch %s", ErrNotFound, report.DispatchID)
		}

		return enqueue(ctx, tx, now, report)
	})
}

// End marks a Dispatch ended and queues its final report, in one transaction. The report carries the epoch the
// node holds as it ends, read in that transaction, so an accept or a reattach answered meanwhile is never missed
// (issue #1497). It returns the report as queued.
func (s *DB) End(ctx context.Context, id string, final nodeproto.Report) (nodeproto.Report, error) {
	err := s.tx(ctx, func(tx *sql.Tx, now int64) error {
		err := tx.QueryRowContext(ctx, `UPDATE dispatches SET state = 'ended', updated_at = ? WHERE id = ?
			RETURNING epoch`, now, id).Scan(&final.Epoch)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: dispatch %s", ErrNotFound, id)
		}

		if err != nil {
			return fmt.Errorf("ending %s: %w", id, err)
		}

		return enqueue(ctx, tx, now, final)
	})

	return final, err
}

// Remove forgets a Dispatch.
func (s *DB) Remove(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM dispatches WHERE id = ?`, id); err != nil {
		return fmt.Errorf("removing %s: %w", id, err)
	}

	return nil
}

// Get returns one Dispatch.
func (s *DB) Get(ctx context.Context, id string) (Dispatch, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, state, epoch, offer, accepted, process_ref, start_queued FROM dispatches
		WHERE id = ?`, id)

	d, err := scanDispatch(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Dispatch{}, fmt.Errorf("%w: dispatch %s", ErrNotFound, id)
	}

	return d, err
}

// List returns every Dispatch the node holds, oldest first.
func (s *DB) List(ctx context.Context) ([]Dispatch, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, state, epoch, offer, accepted, process_ref, start_queued
		FROM dispatches ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("listing dispatches: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Dispatch

	for rows.Next() {
		d, err := scanDispatch(rows.Scan)
		if err != nil {
			return nil, err
		}

		out = append(out, d)
	}

	return out, rows.Err()
}

func scanDispatch(scan func(...any) error) (Dispatch, error) {
	var (
		d                 Dispatch
		state, offer      string
		accepted, process sql.NullString
	)

	if err := scan(&d.ID, &state, &d.Epoch, &offer, &accepted, &process, &d.StartQueued); err != nil {
		return Dispatch{}, err
	}

	d.State, d.ProcessRef = State(state), process.String

	if err := json.Unmarshal([]byte(offer), &d.Offer); err != nil {
		return Dispatch{}, fmt.Errorf("decoding the offer of %s: %w", d.ID, err)
	}

	if accepted.Valid {
		var a nodeproto.Accepted
		if err := json.Unmarshal([]byte(accepted.String), &a); err != nil {
			return Dispatch{}, fmt.Errorf("decoding the accept of %s: %w", d.ID, err)
		}

		d.Accepted = &a
	}

	return d, nil
}

// Enqueue adds a report to the outbox.
func (s *DB) Enqueue(ctx context.Context, r nodeproto.Report) error {
	return s.tx(ctx, func(tx *sql.Tx, now int64) error { return enqueue(ctx, tx, now, r) })
}

// EnqueueHeld queues a report of a Dispatch the node holds, at the epoch it holds it at, read in the same
// transaction, as End does (issue #1497): an accept or a reattach answered meanwhile is never missed (issue #1553,
// Q1). A report already queued under its id stays as it was queued and is returned, so a question relayed again
// after a restart is the same report (Q5). It returns the report as queued.
func (s *DB) EnqueueHeld(ctx context.Context, r nodeproto.Report) (nodeproto.Report, error) {
	err := s.tx(ctx, func(tx *sql.Tx, now int64) error {
		err := tx.QueryRowContext(ctx, `SELECT epoch FROM dispatches WHERE id = ?`, r.DispatchID).Scan(&r.Epoch)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: dispatch %s", ErrNotFound, r.DispatchID)
		}

		if err != nil {
			return fmt.Errorf("reading the epoch of %s: %w", r.DispatchID, err)
		}

		if err := enqueue(ctx, tx, now, r); err != nil {
			return err
		}

		var raw string
		if err := tx.QueryRowContext(ctx, `SELECT report FROM outbox WHERE report_id = ?`, r.ReportID).
			Scan(&raw); err != nil {
			return fmt.Errorf("reading report %s: %w", r.ReportID, err)
		}

		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return fmt.Errorf("decoding report %s: %w", r.ReportID, err)
		}

		return nil
	})

	return r, err
}

func enqueue(ctx context.Context, tx *sql.Tx, now int64, r nodeproto.Report) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("encoding report %s: %w", r.ReportID, err)
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO outbox (report_id, report, created_at) VALUES (?, ?, ?)
		ON CONFLICT (report_id) DO NOTHING`, r.ReportID, string(raw), now); err != nil {
		return fmt.Errorf("queuing report %s: %w", r.ReportID, err)
	}

	return nil
}

// Pending returns the reports not yet acknowledged, in the order queued.
func (s *DB) Pending(ctx context.Context) ([]nodeproto.Report, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT report FROM outbox ORDER BY seq`)
	if err != nil {
		return nil, fmt.Errorf("listing the outbox: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []nodeproto.Report

	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}

		var r nodeproto.Report
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, fmt.Errorf("decoding a queued report: %w", err)
		}

		out = append(out, r)
	}

	return out, rows.Err()
}

// StartPending says the start report of a Dispatch waits in the outbox, unacknowledged.
func (s *DB) StartPending(ctx context.Context, dispatchID string) (bool, error) {
	var pending bool

	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM outbox
		WHERE json_extract(report, '$.dispatch_id') = ? AND json_extract(report, '$.kind') = ?)`,
		dispatchID, nodeproto.ReportStarted).Scan(&pending)
	if err != nil {
		return false, fmt.Errorf("reading the start of %s: %w", dispatchID, err)
	}

	return pending, nil
}

// ReattachPending says a reattach of a Dispatch waits in the outbox that is not older than the epoch the Dispatch is
// held at: its answer has not been applied yet (the daemon's staleReattach is the other side; issue #1548). A
// question waits behind it (issue #1553, Q2).
func (s *DB) ReattachPending(ctx context.Context, dispatchID string) (bool, error) {
	var pending bool

	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM outbox o
		WHERE json_extract(o.report, '$.dispatch_id') = ? AND json_extract(o.report, '$.kind') = ?
		  AND NOT EXISTS (SELECT 1 FROM dispatches d
			WHERE d.id = json_extract(o.report, '$.dispatch_id') AND json_extract(o.report, '$.epoch') < d.epoch))`,
		dispatchID, nodeproto.ReportReattach).Scan(&pending)
	if err != nil {
		return false, fmt.Errorf("reading the reattach of %s: %w", dispatchID, err)
	}

	return pending, nil
}

// QueuedQuestions returns the questions of a Dispatch that wait in the outbox, in the order queued.
func (s *DB) QueuedQuestions(ctx context.Context, dispatchID string) ([]nodeproto.Report, error) {
	pending, err := s.Pending(ctx)
	if err != nil {
		return nil, err
	}

	var out []nodeproto.Report

	for _, r := range pending {
		if r.DispatchID == dispatchID && r.Kind == nodeproto.ReportQuestion {
			out = append(out, r)
		}
	}

	return out, nil
}

// DropQuestion takes a question of a Dispatch out of the outbox, if it waits there: its ask was withdrawn (issue
// #1553, Q4).
func (s *DB) DropQuestion(ctx context.Context, dispatchID, reportID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM outbox WHERE report_id = ?
		AND json_extract(report, '$.dispatch_id') = ? AND json_extract(report, '$.kind') = ?`,
		reportID, dispatchID, nodeproto.ReportQuestion); err != nil {
		return fmt.Errorf("removing question %s: %w", reportID, err)
	}

	return nil
}

// Report returns one queued report.
func (s *DB) Report(ctx context.Context, reportID string) (nodeproto.Report, error) {
	var raw string

	err := s.db.QueryRowContext(ctx, `SELECT report FROM outbox WHERE report_id = ?`, reportID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nodeproto.Report{}, fmt.Errorf("%w: report %s", ErrNotFound, reportID)
	}

	if err != nil {
		return nodeproto.Report{}, fmt.Errorf("reading report %s: %w", reportID, err)
	}

	var r nodeproto.Report
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return nodeproto.Report{}, fmt.Errorf("decoding report %s: %w", reportID, err)
	}

	return r, nil
}

// Done removes an acknowledged report.
func (s *DB) Done(ctx context.Context, reportID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM outbox WHERE report_id = ?`, reportID); err != nil {
		return fmt.Errorf("removing report %s: %w", reportID, err)
	}

	return nil
}

func (s *DB) update(ctx context.Context, query string, args ...any) error {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("updating the node state: %w", err)
	}

	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("%w: dispatch", ErrNotFound)
	}

	return nil
}

func (s *DB) tx(ctx context.Context, fn func(tx *sql.Tx, now int64) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning a transaction: %w", err)
	}

	if err := fn(tx, s.now().UnixMilli()); err != nil {
		return errors.Join(err, tx.Rollback())
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing: %w", err)
	}

	return nil
}
