package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Asked records the control plane's id for a question the worker asked. The
// daemon's session applies the control plane's acknowledgement apart from the
// relay, so it may come before the relay has marked the question with its
// report id (issue #1506): it is kept by report id first, and the relay reads
// it after its mark, so the id is recorded whichever comes first.
func (s *Supervisor) Asked(id, reportID, questionID string) {
	dir := bridge.Dir(s.dir(id))

	if err := bridge.Acknowledge(dir, reportID, questionID); err != nil {
		s.Logger.Warn("recording a question's id",
			slog.String("event", "node.question_ack_failed"), slog.String("dispatch_id", id),
			slog.String("error", err.Error()))
	}

	qs, err := bridge.Questions(dir)
	if err != nil {
		return
	}

	for _, q := range qs {
		if r, _ := bridge.Marked(dir, q.Seq, "report"); r == reportID {
			_ = bridge.Mark(dir, q.Seq, "question", questionID)
		}
	}
}

// Refused records that the control plane refused for good the question the
// worker asked with reportID, and why: the worker's waiting ask ends with that
// reason (issue #1518), as Omnara fails a waiting call whose report was
// rejected for good (client_socket.go:1322-1366 at 2ef7f95). It is kept by
// report id, as Asked keeps an id, so it holds whether or not the relay has
// marked the question yet.
func (s *Supervisor) Refused(id, reportID, reason string) {
	if err := bridge.Reject(bridge.Dir(s.dir(id)), reportID, reason); err != nil {
		s.Logger.Warn("recording a question's refusal",
			slog.String("event", "node.question_refusal_failed"), slog.String("dispatch_id", id),
			slog.String("error", err.Error()))
	}
}

// Answer passes an answer to the waiting ask and acknowledges it. An answer
// for a question not yet known here is ignored; it comes again until
// acknowledged.
func (s *Supervisor) Answer(id string, q nodeproto.Question) {
	w := s.get(id)
	if w == nil || q.Answer == nil {
		return
	}

	dir := bridge.Dir(w.dir)

	qs, err := bridge.Questions(dir)
	if err != nil {
		return
	}

	ctx := context.Background()

	for _, mine := range qs {
		if qid, _ := bridge.Marked(dir, mine.Seq, "question"); qid != q.ID {
			continue
		}

		if _, done, _ := bridge.Answered(dir, mine.Seq); !done {
			if err := bridge.Answer(dir, mine.Seq, answerText(q)); err != nil {
				return
			}
		}

		w.Report(ctx, w.r.AnswerReceived(ctx, q.ID))

		return
	}
}

// answerText is the answer a waiting `ask` returns: the chosen option and
// its text, and for a question of several decisions each one's, after its
// header (issue #1219), as opencode tells its model each question with its
// answer (packages/core/src/tool/plugin/question.ts:38-46).
func answerText(q nodeproto.Question) string {
	ds := decisions(q)
	if len(ds) == 1 {
		return ds[0].answer
	}

	out := make([]string, 0, len(ds))
	for _, d := range ds {
		out = append(out, d.header+": "+d.answer)
	}

	return strings.Join(out, "\n")
}

// decision is one decision of an answered question, with its answer.
type decision struct {
	header, text, answer string
}

// decisions are an answered question's decisions in order: the first, then
// the more, each with the answer at its place. A question asked before issue
// #1219 is one.
func decisions(q nodeproto.Question) []decision {
	if q.Answer == nil {
		return nil
	}

	out := []decision{{header: q.Header, text: q.Text, answer: choiceText(q.Options, q.Answer.Option, q.Answer.Text)}}

	for i, p := range q.More {
		var c nodeproto.Choice
		if i < len(q.Answer.More) {
			c = q.Answer.More[i]
		}

		out = append(out, decision{header: p.Header, text: p.Text, answer: choiceText(p.Options, c.Option, c.Text)})
	}

	return out
}

func choiceText(options []nodeproto.Option, option *int, text string) string {
	label := ""

	if option != nil && *option >= 0 && *option < len(options) {
		label = options[*option].Label
	}

	return strings.TrimSpace(label + " " + text)
}

// relay submits the questions the worker asked that the daemon has not. Each goes under a report id derived from its
// bridge question (issue #1553, Q5), so a relay repeated after a restart, before the question's mark, sends the same
// report, and a control plane that kept it answers with the same question. A question whose ask was withdrawn is never
// sent, and one queued is taken out of the outbox (Q4).
func (s *Supervisor) relay(ctx context.Context, w *Worker) {
	dir := bridge.Dir(w.dir)

	qs, err := bridge.Questions(dir)
	if err != nil {
		return
	}

	// earlier are the reports an earlier release queued for this worker's unmarked questions, read once a relay
	// needs them (read).
	var (
		earlier map[int]string
		read    bool
	)

	// earlierOf returns the report an earlier release queued for seq; known is false when the outbox could not be
	// read, and the question then waits for the next pass rather than be asked under another id.
	earlierOf := func(seq int) (id string, ok, known bool) {
		if !w.adopted {
			return "", false, true
		}

		if !read {
			queued, err := w.r.QueuedAsks(ctx)
			if err != nil {
				w.Report(ctx, err)

				return "", false, false
			}

			earlier, read = earlierReports(dir, w.id, qs, queued), true
		}

		id, ok = earlier[seq]

		return id, ok, true
	}

	for _, q := range qs {
		reportID, sent := bridge.Marked(dir, q.Seq, "report")
		if bridge.Withdrawn(dir, q.Seq) {
			if w.dropped[q.Seq] {
				continue
			}

			drop := []string{reportID}
			if !sent {
				// A relay stopped before its mark may have queued the derived id, and an earlier release its own.
				drop = []string{daemon.QuestionReportID(w.id, q.Seq)}

				id, ok, known := earlierOf(q.Seq)
				if !known {
					continue
				}

				if ok {
					_ = bridge.Mark(dir, q.Seq, "report", id)
					drop = append(drop, id)
				}
			}

			withdraw(ctx, w, q.Seq, drop)

			continue
		}

		if sent {
			recordAcknowledged(dir, q.Seq, reportID)

			continue
		}

		if w.adopted && !w.started {
			// A question proves the CLI ran, even if an older daemon checkpointed its start line without reporting it.
			w.Started(ctx, "")
			if !w.started {
				// No question goes ahead of its start, and the worker would wait on it for ever: it is stopped,
				// and ends start_failed with the reason (review round 1 of PR #1467).
				if !w.stoppedUnstarted {
					w.stoppedUnstarted = true
					w.Report(ctx, s.stopShim(ctx, w, w.startFailure))
				}

				return
			}
		}

		if reportID, ok := answeredUnmarked(dir, w.id, q.Seq); ok {
			// The control plane answered the report before the daemon that sent it marked the question: it is not
			// sent again.
			_ = bridge.Mark(dir, q.Seq, "report", reportID)
			recordAcknowledged(dir, q.Seq, reportID)

			continue
		}

		reportID, adopted, known := earlierOf(q.Seq)
		if !known {
			continue
		}

		if adopted {
			_ = bridge.Mark(dir, q.Seq, "report", reportID)
			recordAcknowledged(dir, q.Seq, reportID)

			continue
		}

		reportID, err := w.r.Ask(ctx, q.Seq, q.Ask)
		if err != nil {
			w.Report(ctx, err)

			continue
		}

		_ = bridge.Mark(dir, q.Seq, "report", reportID)
		recordAcknowledged(dir, q.Seq, reportID)
	}
}

// withdraw takes a withdrawn question out of the outbox, once for each reader: the report it was sent with, or else
// the one derived from it, which a relay stopped before its mark may have queued, and the one an earlier release queued
// for it (issue #1553, Q4; review round 1 of PR #1722).
func withdraw(ctx context.Context, w *Worker, seq int, reportIDs []string) {
	for _, reportID := range reportIDs {
		if err := w.r.Withdraw(ctx, reportID); err != nil {
			w.Report(ctx, err)

			return
		}
	}

	if w.dropped == nil {
		w.dropped = map[int]bool{}
	}

	w.dropped[seq] = true
}

// answeredUnmarked returns the report id derived from a question when the control plane's answer to it was kept, its
// id or its refusal, though the question was never marked: the daemon stopped between the send and the mark.
func answeredUnmarked(dir, dispatchID string, seq int) (string, bool) {
	reportID := daemon.QuestionReportID(dispatchID, seq)
	if _, ok := bridge.Acknowledged(dir, reportID); ok {
		return reportID, true
	}

	if _, ok := bridge.RefusedReport(dir, reportID); ok {
		return reportID, true
	}

	return "", false
}

// earlierReports pairs the bridge questions an earlier release relayed without marking them with the reports it
// queued for them under random ids (the joint design's follow-up 4, adopted in issue #1553's review): each such
// question, oldest first, takes the oldest queued question of the same text that no bridge question was marked with
// and no earlier one took. Asked again under the derived id, it would be asked twice. A question this release relayed
// (its derived id queued or answered) is none of them. A withdrawn question takes its report too, so the daemon finds
// that report withdrawn and the next question of the same text keeps its own (review round 1 of PR #1722).
func earlierReports(dir, dispatchID string, qs []bridge.Question, queued []nodeproto.Report) map[int]string {
	taken, derived := map[string]bool{}, map[string]bool{}

	for _, q := range qs {
		if id, ok := bridge.Marked(dir, q.Seq, "report"); ok {
			taken[id] = true
		}
	}

	for _, r := range queued {
		if _, ok := daemon.QuestionSeq(dispatchID, r.ReportID); ok {
			derived[r.ReportID] = true
		}
	}

	out := map[int]string{}

	for _, q := range qs {
		if _, sent := bridge.Marked(dir, q.Seq, "report"); sent {
			continue
		}

		if _, ok := answeredUnmarked(dir, dispatchID, q.Seq); ok || derived[daemon.QuestionReportID(dispatchID, q.Seq)] {
			continue
		}

		want, err := json.Marshal(q.Ask)
		if err != nil {
			continue
		}

		for _, r := range queued {
			if taken[r.ReportID] || derived[r.ReportID] {
				continue
			}

			var a nodeproto.Ask
			if json.Unmarshal(r.Payload, &a) != nil {
				continue
			}

			if got, err := json.Marshal(a); err == nil && bytes.Equal(got, want) {
				out[q.Seq], taken[r.ReportID] = r.ReportID, true

				break
			}
		}
	}

	return out
}

// Withdrawn says the worker withdrew the question it asked with reportID (issue #1553, Q4): the daemon checks it just
// before it sends the question. A report an earlier release queued for a question it never marked is found through
// the same pairing the relay adopts it by, so it is found before a relay ran (review round 1 of PR #1722).
func (s *Supervisor) Withdrawn(id, reportID string) bool {
	dir := bridge.Dir(s.dir(id))

	if seq, ok := daemon.QuestionSeq(id, reportID); ok {
		return bridge.Withdrawn(dir, seq)
	}

	qs, err := bridge.Questions(dir)
	if err != nil {
		return false
	}

	for _, q := range qs {
		if marked, _ := bridge.Marked(dir, q.Seq, "report"); marked == reportID {
			return bridge.Withdrawn(dir, q.Seq)
		}
	}

	w := s.get(id)
	if w == nil {
		return false
	}

	queued, err := w.r.QueuedAsks(context.Background())
	if err != nil {
		return false
	}

	for seq, earlier := range earlierReports(dir, id, qs, queued) {
		if earlier == reportID {
			return bridge.Withdrawn(dir, seq)
		}
	}

	return false
}

// recordAcknowledged marks a sent question with the control plane's id once
// Asked has kept it, for an acknowledgement that came before the question's
// report mark (issue #1506).
func recordAcknowledged(dir string, seq int, reportID string) {
	if _, known := bridge.Marked(dir, seq, "question"); known {
		return
	}

	if questionID, ok := bridge.Acknowledged(dir, reportID); ok {
		_ = bridge.Mark(dir, seq, "question", questionID)
	}
}
