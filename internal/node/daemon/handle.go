package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func (d *Daemon) handle(ctx context.Context, msg nodeproto.Message) error {
	switch msg.Type {
	case nodeproto.TypeOffer:
		var o nodeproto.Offer
		if err := json.Unmarshal(msg.Payload, &o); err != nil {
			return fmt.Errorf("decoding an offer: %w", err)
		}

		if d.cfg.Disk == nil {
			return d.offered(ctx, o)
		}
		go func() {
			if err := d.offered(ctx, o); err != nil && ctx.Err() == nil {
				d.logger.WarnContext(ctx, "could not queue an offer response", slog.Any("error", err))
			}
		}()
		return nil
	case nodeproto.TypeStop:
		var st nodeproto.Stop
		if err := json.Unmarshal(msg.Payload, &st); err != nil {
			return fmt.Errorf("decoding a stop: %w", err)
		}

		d.stop(st.DispatchID)

		return nil
	case nodeproto.TypeAnswer:
		var q nodeproto.Question
		if err := json.Unmarshal(msg.Payload, &q); err != nil {
			return fmt.Errorf("decoding an answer: %w", err)
		}

		d.runner.Answer(q.DispatchID, q)

		return nil
	case nodeproto.TypeSteer:
		var m nodeproto.SteerMessage
		if err := json.Unmarshal(msg.Payload, &m); err != nil {
			return fmt.Errorf("decoding a steer message: %w", err)
		}

		d.runner.Steer(m.DispatchID, m)

		return nil
	case nodeproto.TypeReportAck:
		var ack nodeproto.ReportAck
		if err := json.Unmarshal(msg.Payload, &ack); err != nil {
			return fmt.Errorf("decoding a report ack: %w", err)
		}

		return d.acked(ctx, ack)
	case nodeproto.TypeItemsAck:
		var ack nodeproto.ItemsAck
		if err := json.Unmarshal(msg.Payload, &ack); err != nil {
			return fmt.Errorf("decoding a transcript ack: %w", err)
		}

		d.runner.ItemsAcked(ack)

		return nil
	case nodeproto.TypeError:
		var e nodeproto.Error
		_ = json.Unmarshal(msg.Payload, &e)

		if e.Code == nodeproto.ErrorReplaced {
			return errReplaced
		}

		d.logger.WarnContext(ctx, "the control plane reported an error",
			slog.String("event", "node.server_error"), slog.String("code", e.Code), slog.String("message", e.Message))

		return nil
	case nodeproto.TypeTerminalOpen:
		return d.openTerminal(msg.Payload)
	case nodeproto.TypeFilesRequest:
		return d.answerFiles(msg.Payload) //nolint:contextcheck // answered on the daemon's own context
	case nodeproto.TypeCheckpointRequest:
		return d.answerCheckpoint(msg.Payload) //nolint:contextcheck // answered on the daemon's own context
	case nodeproto.TypeWorktreeDiffRequest:
		return d.answerWorktreeDiff(msg.Payload) //nolint:contextcheck // answered on the daemon's own context
	case nodeproto.TypeDeviceStart, nodeproto.TypeDeviceStop:
		d.phone(msg.Type)

		return nil
	case nodeproto.TypeDeviceCall:
		return d.answerDevice(msg.Payload) //nolint:contextcheck // answered on the daemon's own context
	case nodeproto.TypeDeviceView:
		return d.openDeviceView(msg.Payload)
	case nodeproto.TypeExec:
		return d.answerExec(msg.Payload) //nolint:contextcheck // answered on the daemon's own context
	case nodeproto.TypeEgressOpen:
		return d.openEgress(msg.Payload)
	case nodeproto.TypeAgyOpen:
		return d.openAgy(msg.Payload)
	case nodeproto.TypeHeartbeat, nodeproto.TypeReport, nodeproto.TypeItems, nodeproto.TypeHeartbeatAck:
		fallthrough
	default:
		return nil
	}
}

// phone starts or stops the phone the node holds (issue #417). Either may
// take minutes, an install longer, so the phone does it on its own, under
// Run's context: a reconnect does not cut it short, and the socket goes on.
// It is asked here, on the reader, so that the asks keep the order the
// messages came in: a stop after a start wins. What came of it is said with
// the phone's state.
func (d *Daemon) phone(t nodeproto.Type) {
	if d.cfg.Phone == nil || d.base == nil {
		return
	}

	d.cfg.Phone.Ask(d.base, t == nodeproto.TypeDeviceStart)
}

// offered records an offer and queues its accept. The worker starts only once
// the accept is acknowledged (Omnara: accept, then accept_ack, then start).
func (d *Daemon) offered(ctx context.Context, o nodeproto.Offer) error {
	accept := nodeproto.Report{ReportID: d.newID("rep"), Kind: nodeproto.ReportAccept, DispatchID: o.DispatchID}
	if d.cfg.Disk != nil {
		if disk := d.measureDisk(ctx); !disk.AllowsWork() {
			accept.Kind, accept.Payload = nodeproto.ReportLowDisk, mustJSON(disk)
		}
	}

	added, err := d.db.AddOffer(ctx, o, accept)
	if err != nil || !added {
		return err
	}

	d.sendReport(accept)

	return nil
}

// acked handles the control plane's answer to a report.
func (d *Daemon) acked(ctx context.Context, ack nodeproto.ReportAck) error {
	d.mu.Lock()
	r, ephemeral := d.ephemeral[ack.ReportID]
	delete(d.ephemeral, ack.ReportID)
	d.mu.Unlock()

	if ephemeral {
		switch {
		case r.Kind != nodeproto.ReportHeartbeat:
		case ack.Status == nodeproto.AckCommitted:
			d.beat(r.DispatchID, ack.Response)
		case ack.Status == nodeproto.AckRejected:
			d.logger.WarnContext(ctx, "a lease heartbeat was refused; saying hello again",
				slog.String("event", "node.lease_refused"), slog.String("dispatch_id", r.DispatchID),
				slog.String("error", ack.Error))

			return fmt.Errorf("%w: %s: %s", errLeaseRefused, r.DispatchID, ack.Error)
		}

		return nil
	}

	r, err := d.db.Report(ctx, ack.ReportID)
	if errors.Is(err, statedb.ErrNotFound) {
		return nil // already handled
	}

	if err != nil {
		return err
	}

	if ack.Status == nodeproto.AckTransient {
		retry := context.WithoutCancel(ctx)
		time.AfterFunc(retryTransient, func() { d.sendDurable(retry, r) })

		return nil
	}

	if ack.Status == nodeproto.AckRejected {
		d.logger.WarnContext(ctx, "a report was rejected",
			slog.String("event", "node.report_rejected"), slog.String("kind", r.Kind),
			slog.String("dispatch_id", r.DispatchID), slog.String("error", ack.Error))
	}

	if err := d.applied(ctx, r, ack); err != nil {
		return err
	}

	if err := d.db.Done(ctx, r.ReportID); err != nil {
		return err
	}

	if r.Kind == nodeproto.ReportStarted {
		return d.release(ctx, r.DispatchID)
	}

	return nil
}

// applied acts on a durable report the control plane committed or rejected.
func (d *Daemon) applied(ctx context.Context, r nodeproto.Report, ack nodeproto.ReportAck) error {
	committed := ack.Status == nodeproto.AckCommitted

	switch r.Kind {
	case nodeproto.ReportLowDisk:
		d.forget(r.DispatchID)
		return d.db.Remove(ctx, r.DispatchID)
	case nodeproto.ReportAccept, nodeproto.ReportReattach:
		if !committed {
			d.runner.Release(r.DispatchID)
			d.forget(r.DispatchID)

			return d.db.Remove(ctx, r.DispatchID)
		}

		var a nodeproto.Accepted
		if err := json.Unmarshal(ack.Response, &a); err != nil {
			return fmt.Errorf("decoding the accept of %s: %w", r.DispatchID, err)
		}
		// A reattach's answer moves the questions still queued to its epoch, when the control plane said it takes
		// them there (issue #1553, Q1 and Q6).
		d.mu.Lock()
		moveAsks := r.Kind == nodeproto.ReportReattach && d.asksAcrossEpochs
		d.mu.Unlock()

		again, err := d.db.Accept(ctx, r.DispatchID, a, moveAsks)
		if err != nil {
			return err
		}

		// The questions that waited behind the reattach go now, at the new epoch (Q2), and the final report of a
		// worker that ended before the answer came goes at the new epoch too (issue #1497), in queue order.
		for _, queued := range again {
			d.sendDurable(ctx, queued)
		}

		h, err := d.db.Get(ctx, r.DispatchID)
		if err != nil {
			return err
		}

		if h.State == statedb.StateEnded {
			return nil
		}

		if r.Kind == nodeproto.ReportReattach || !d.remember(r.DispatchID) {
			return nil
		}

		d.start(h) //nolint:contextcheck // under Run's context, not the session's: a reconnect must not cut a setup short

		return nil
	case nodeproto.ReportQuestion:
		if !committed {
			// The worker's ask waits for this question: it ends with the reason, whatever it is, rather than
			// waiting for an answer that cannot come (issue #1518).
			d.runner.Refused(r.DispatchID, r.ReportID, ack.Error)

			return nil
		}

		var asked nodeproto.Asked
		if err := json.Unmarshal(ack.Response, &asked); err != nil {
			return fmt.Errorf("decoding the question id: %w", err)
		}

		d.runner.Asked(r.DispatchID, r.ReportID, asked.QuestionID)

		return nil
	case nodeproto.ReportFinished, nodeproto.ReportExited, nodeproto.ReportStopped:
		d.forget(r.DispatchID)

		return d.db.Remove(ctx, r.DispatchID)
	default:
		return nil
	}
}

// start runs the worker of an accepted Dispatch away from the session loop:
// making its worktree fetches the repository and runs its setup script, which
// may take minutes, and the loop must keep reading, beating and renewing
// leases meanwhile (issue #218; Omnara starts an accepted process in a worker
// goroutine, client_socket.go launchWorker). It runs under Run's context, not
// the session's, so a reconnect does not cut a setup short; a Runner keeps
// its worker apart from either.
// Why a start was canceled, for the runner (issue #1705, D2c): only a stop the control plane asked lets it roll back
// what the start launched in the Dispatch's scope. A release is no proof the worker may go, and the daemon's shutdown
// is none either; they kill no scope (I2).
var (
	// ErrStopAsked cancels a start the control plane asked to stop (a stop message, or a heartbeat's StopRequested).
	ErrStopAsked = errors.New("the control plane asked the Dispatch to stop")
	// ErrReleased cancels a start whose Dispatch the control plane took back.
	ErrReleased = errors.New("the control plane took the Dispatch back")
	// ErrStartReturned cancels a start that returned: it spares and stops nothing, as no one canceled it.
	ErrStartReturned = errors.New("the start returned")
)

func (d *Daemon) start(h statedb.Dispatch) {
	ctx, cancel := context.WithCancelCause(d.base)
	d.mu.Lock()
	d.starts[h.ID] = cancel
	if d.stops[h.ID] {
		// Nothing was launched yet: no cause lets the runner kill anything.
		cancel(nil)
	}
	d.mu.Unlock()

	d.starting.Go(func() {
		defer func() {
			d.mu.Lock()
			delete(d.starts, h.ID)
			delete(d.released, h.ID)
			d.mu.Unlock()
			cancel(ErrStartReturned)
		}()
		if err := d.startAccepted(ctx, h); err != nil && ctx.Err() == nil {
			d.logger.WarnContext(ctx, "could not queue a low-disk report",
				slog.String("event", "node.start_report_failed"), slog.String("dispatch_id", h.ID), slog.Any("error", err))
		}
	})
}

func (d *Daemon) startAccepted(ctx context.Context, h statedb.Dispatch) error {
	for !d.diskWorkers.TryRLock() {
		select {
		case <-ctx.Done():
			_ = d.worker(h.ID).Stopped(d.base, nil) //nolint:contextcheck // report with the uncanceled daemon context
			return nil
		case <-time.After(50 * time.Millisecond):
		}
	}
	defer d.diskWorkers.RUnlock()

	if ctx.Err() == nil && d.cfg.Disk != nil {
		if disk := d.measureDisk(ctx); !disk.AllowsWork() && ctx.Err() == nil {
			return d.worker(h.ID).end(ctx, nodeproto.ReportLowDisk, disk)
		}
	}
	if ctx.Err() != nil {
		_ = d.worker(h.ID).Stopped(d.base, nil) //nolint:contextcheck // report with the uncanceled daemon context
		return nil
	}
	err := d.runner.Start(ctx, h, d.worker(h.ID))
	if ctx.Err() != nil && d.base.Err() == nil {
		switch {
		case err != nil:
			_ = d.worker(h.ID).Stopped(d.base, nil) //nolint:contextcheck // report with the uncanceled daemon context
		case d.wasReleased(h.ID):
			// The control plane took the Dispatch back while it started: its worker is released, never stopped, so
			// no stop retries the kill of its scope (N4; review round 1 of PR #1709).
			d.runner.Release(h.ID)
		default:
			d.runner.Stop(h.ID)
		}
		return nil
	}
	if err != nil {
		if err := d.worker(h.ID).finish(ctx, nodeproto.Finished{
			Class: "start_failed", Summary: err.Error(), Exit: nodeproto.Exit{Kind: "not_started"},
		}); err != nil {
			d.logger.WarnContext(ctx, "reporting a failed start",
				slog.String("event", "node.start_report_failed"), slog.String("dispatch_id", h.ID),
				slog.String("error", err.Error()))
		}
	}
	return nil
}

func (d *Daemon) stop(id string) {
	d.cancelStart(id, false)
	d.runner.Stop(id)
}

// cancelStart cancels the start of id if it runs, and keeps any later one from starting. released says the control
// plane took the Dispatch back: the start that returns then releases its worker rather than stop it.
func (d *Daemon) cancelStart(id string, released bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.stops[id] = true
	if cancel := d.starts[id]; cancel != nil {
		cause := ErrStopAsked
		if released {
			d.released[id] = true
			cause = ErrReleased
		}
		cancel(cause)
	}
}

// wasReleased says the start of id was canceled by a release.
func (d *Daemon) wasReleased(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.released[id]
}

// beat acts on a lease renewal's answer: a stop requested, answers waiting.
func (d *Daemon) beat(id string, raw json.RawMessage) {
	var b nodeproto.Beat
	if json.Unmarshal(raw, &b) != nil {
		return
	}

	if b.StopRequested {
		d.stop(id)
	}

	for _, q := range b.Answers {
		d.runner.Answer(id, q)
	}

	for _, m := range b.Messages {
		d.runner.Steer(id, m)
	}
}

// Worker is how a Runner reports what one worker does.
type Worker struct {
	d  *Daemon
	id string
}

func (d *Daemon) worker(id string) *Worker { return &Worker{d: d, id: id} }

// ID is the Dispatch the worker runs.
func (w *Worker) ID() string { return w.id }

func (w *Worker) report(ctx context.Context, kind string, payload any) (string, error) {
	return w.reportAs(ctx, w.d.newID("rep"), kind, payload)
}

// reportAs queues a durable report under reportID, at the epoch held, read in the transaction that queues it (issue
// #1553, Q1, as End does for #1497), and sends it.
func (w *Worker) reportAs(ctx context.Context, reportID, kind string, payload any) (string, error) {
	r := nodeproto.Report{ReportID: reportID, Kind: kind, DispatchID: w.id}
	if payload != nil {
		r.Payload = mustJSON(payload)
	}

	r, err := w.d.db.EnqueueHeld(ctx, r)
	if err != nil {
		return "", err
	}

	w.d.sendDurable(ctx, r)

	return r.ReportID, nil
}

// Started reports the worker's process, its CLI session, and optional pre-turn checkpoint.
func (w *Worker) Started(ctx context.Context, processRef, cliSessionRef string, cp *nodeproto.Checkpoint) error {
	h, err := w.d.db.Get(ctx, w.id)
	if err != nil {
		return err
	}

	r := nodeproto.Report{
		ReportID: w.d.newID("rep"), Kind: nodeproto.ReportStarted, DispatchID: w.id, Epoch: h.Epoch,
		Payload: mustJSON(nodeproto.Started{
			ProcessRef: processRef, CLISessionRef: cliSessionRef, Checkpoint: cp,
		}),
	}
	if err := w.d.db.Start(ctx, processRef, r); err != nil {
		return err
	}

	w.d.sendReport(r)

	return nil
}

// Ask asks a question the worker waits for, bridge question seq, under the report id QuestionReportID derives from
// it (issue #1553, Q5): asked again after a restart, it is the same report. The Runner learns its id through Asked,
// with the report id returned here.
func (w *Worker) Ask(ctx context.Context, seq int, a nodeproto.Ask) (string, error) {
	return w.reportAs(ctx, QuestionReportID(w.id, seq), nodeproto.ReportQuestion, a)
}

// QueuedAsks are the worker's questions that wait in the outbox, in the order queued.
func (w *Worker) QueuedAsks(ctx context.Context) ([]nodeproto.Report, error) {
	return w.d.db.QueuedQuestions(ctx, w.id)
}

// Withdraw takes the worker's question out of the outbox if it waits there (issue #1553, Q4).
func (w *Worker) Withdraw(ctx context.Context, reportID string) error {
	return w.d.db.DropQuestion(ctx, w.id, reportID)
}

// AnswerReceived acknowledges an answer the worker now has.
func (w *Worker) AnswerReceived(ctx context.Context, questionID string) error {
	_, err := w.report(ctx, nodeproto.ReportAnswerAck, nodeproto.AnswerAck{QuestionID: questionID})

	return err
}

// MessageAcked acknowledges a live steer message (or reports a fallback when the runtime cannot steer mid-turn).
func (w *Worker) MessageAcked(ctx context.Context, ack nodeproto.MessageAck) error {
	_, err := w.report(ctx, nodeproto.ReportMessageAck, ack)

	return err
}

// PublishedHead records an update sent to the Git host by the node.
func (w *Worker) PublishedHead(ctx context.Context, head nodeproto.PublishedHead) error {
	_, err := w.report(ctx, nodeproto.ReportPublishedHead, head)
	return err
}

// TurnUsage reports a turn's usage as it ends (issue #2118), under the report id TurnUsageReportID derives from the
// turn: reported again after a restart, it is the same report, and the control plane records it once.
func (w *Worker) TurnUsage(ctx context.Context, u nodeproto.TurnUsage) error {
	_, err := w.reportAs(ctx, TurnUsageReportID(w.id, u.Turn), nodeproto.ReportTurnUsage, u)

	return err
}

// Finished reports the worker's outcome.
func (w *Worker) Finished(ctx context.Context, f nodeproto.Finished) error { return w.finish(ctx, f) }

func (w *Worker) finish(ctx context.Context, f nodeproto.Finished) error {
	return w.end(ctx, nodeproto.ReportFinished, f)
}

// Exited reports that the worker's process ended without a final report.
// The report says it was queued from a confirmed exit record, which is what the Runner reports from (review
// round 1 of PR #1709), so a later hello's confirms_exits covers it and never an earlier release's.
func (w *Worker) Exited(ctx context.Context, cp *nodeproto.Checkpoint) error {
	return w.end(ctx, nodeproto.ReportExited, nodeproto.Exited{Confirmed: true, Checkpoint: cp})
}

// Stopped confirms a requested stop.
func (w *Worker) Stopped(ctx context.Context, cp *nodeproto.Checkpoint) error {
	if cp != nil {
		return w.end(ctx, nodeproto.ReportStopped, nodeproto.Stopped{Checkpoint: cp})
	}

	return w.end(ctx, nodeproto.ReportStopped, nil)
}

// end queues the final report; End stamps it with the epoch held as the worker ends.
func (w *Worker) end(ctx context.Context, kind string, payload any) error {
	r := nodeproto.Report{ReportID: w.d.newID("rep"), Kind: kind, DispatchID: w.id}
	if payload != nil {
		r.Payload = mustJSON(payload)
	}

	r, err := w.d.db.End(ctx, w.id, r)
	if err != nil {
		return err
	}

	w.d.sendDurable(ctx, r)

	return nil
}
