package orchestration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Questions (issue #19, PR 3): a worker asks the coordinator or the owner.
// One concept, as Omnara's interactions, with Orca's two behaviors as a mode:
// a wait question keeps the worker alive while it waits; a Gate ends the
// Dispatch and blocks the Task until it is answered. The first answer wins.

// QuestionMode is whether the worker waits for the answer or ends.
type QuestionMode string

// Question modes.
const (
	// QuestionWait: the worker stays alive and waits; its stall and duration timers pause.
	QuestionWait QuestionMode = "wait"
	// QuestionGate: the Dispatch ended gated; the Task waits for the answer.
	QuestionGate QuestionMode = "gate"
)

// Addressee is who a question is for, and who answered it.
type Addressee string

// Addressees.
const (
	AddressCoordinator Addressee = "coordinator"
	AddressOwner       Addressee = "owner"
)

// QuestionStatus is where a question stands.
type QuestionStatus string

// Question statuses.
const (
	QuestionOpen     QuestionStatus = "open"
	QuestionAnswered QuestionStatus = "answered"
	QuestionCanceled QuestionStatus = "canceled"
)

// Option is one choice offered with a question; AllowsText lets the answer
// add free text to it. Description says, in a sentence, what choosing it
// changes (issue #1219, decision 2; Codex's and Gemini CLI's option
// description); an option asked before has none.
type Option struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	AllowsText  bool   `json:"allows_text,omitempty"`
}

// Part is one decision asked after a question's first, on the same card
// (issue #1219, decision 1): its header, text and options, as the first's.
type Part struct {
	Header  string   `json:"header,omitempty"`
	Text    string   `json:"text"`
	Options []Option `json:"options,omitempty"`
}

// Ask is a question as the worker asks it. No options means a free-text
// answer. A question holds one decision, with its header, and up to
// MaxMoreQuestions more, each answered in the same order (Codex's
// request_user_input takes 1-3, request_user_input_spec.rs:72).
type Ask struct {
	Header  string    `json:"header,omitempty"`
	Text    string    `json:"text"`
	Options []Option  `json:"options,omitempty"`
	More    []Part    `json:"more,omitempty"`
	To      Addressee `json:"to"`
}

// Choice is the answer to one decision: one option (by index), which may add
// text; a decision without options takes text alone.
type Choice struct {
	Option *int   `json:"option,omitempty"`
	Text   string `json:"text,omitempty"`
}

// Answer answers a question's first decision, and in More each of its more
// decisions, in their order (opencode's answers, one a question;
// packages/core/src/tool/plugin/question.ts:27-29).
type Answer struct {
	Option *int     `json:"option,omitempty"`
	Text   string   `json:"text,omitempty"`
	More   []Choice `json:"more,omitempty"`
}

// Question is a question with its state and answer.
type Question struct {
	ID           string         `json:"id"`
	DispatchID   string         `json:"dispatch_id"`
	TaskID       string         `json:"task_id"`
	RunID        string         `json:"run_id"`
	Mode         QuestionMode   `json:"mode"`
	AddressedTo  Addressee      `json:"addressed_to"`
	Header       string         `json:"header,omitempty"`
	Text         string         `json:"text"`
	Options      []Option       `json:"options"`
	More         []Part         `json:"more,omitempty"`
	Status       QuestionStatus `json:"status"`
	CancelReason string         `json:"cancel_reason,omitempty"`
	Answer       *Answer        `json:"answer,omitempty"`
	AnsweredBy   Addressee      `json:"answered_by,omitempty"`
	AnsweredAt   *time.Time     `json:"answered_at,omitempty"`
	DeliveredAt  *time.Time     `json:"delivered_at,omitempty"`
	RemindAt     *time.Time     `json:"remind_at,omitempty"`
	CreatedAt    time.Time      `json:"created_at"`
	// Summary is, for a Gate asked with headers, the summary of the final
	// report the worker stopped with, which the owner reads above the options
	// (issue #1219, decision 5). It is the client API's, not the node's: the JSON of a
	// Question is what a node is sent.
	Summary string `json:"-"`
}

// QuestionFilter selects questions; empty fields match everything.
type QuestionFilter struct {
	RunID       string
	TaskID      string
	DispatchID  string
	AddressedTo Addressee
	Status      QuestionStatus
	// ChatID keeps the questions of the Runs a coordinator created from that chat.
	ChatID string
}

// AskQuestion is the worker asking a question it waits for. The Dispatch
// stays running and its stall and duration timers pause until the answer is
// delivered. A worker waits on one question at a time.
func (s *Service) AskQuestion(ctx context.Context, call NodeCall, a Ask) (string, error) {
	if err := validAsk(a); err != nil {
		return "", err
	}

	return nodeCall(ctx, s, call, "ask", a, func(q *store.Queries, now int64, d store.Dispatch) (string, error) {
		if err := checkEpoch(d, call); err != nil {
			return "", err
		}

		// Masked after the receipt's hash was taken from the question as sent (secretmasking.go).
		a := s.maskAsk(a)

		if DispatchStatus(d.Status) != DispatchRunning {
			return "", fmt.Errorf("%w: dispatch %s is %s, not running", ErrConflict, d.ID, d.Status)
		}

		_, err := q.OpenWaitQuestionOfDispatch(ctx, d.ID)
		if err == nil {
			return "", fmt.Errorf("%w: dispatch %s already waits for an answer", ErrConflict, d.ID)
		}

		if !errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("reading the open question of %s: %w", d.ID, err)
		}

		task, err := q.GetTask(ctx, d.TaskID)
		if err != nil {
			return "", notFound(err, "task", d.TaskID)
		}

		id, err := s.insertQuestion(ctx, q, now, d, task, QuestionWait, a)
		if err != nil {
			return "", err
		}

		if err := q.StartWaiting(ctx, store.StartWaitingParams{Now: now, ID: d.ID}); err != nil {
			return "", fmt.Errorf("pausing the timers of %s: %w", d.ID, err)
		}

		return id, nil
	})
}

func (s *Service) insertQuestion(ctx context.Context, q *store.Queries, now int64, d store.Dispatch,
	task store.Task, mode QuestionMode, a Ask,
) (string, error) {
	options, err := json.Marshal(nonNilOptions(a.Options))
	if err != nil {
		return "", fmt.Errorf("encoding the options: %w", err)
	}

	more, err := json.Marshal(trimmedParts(a.More))
	if err != nil {
		return "", fmt.Errorf("encoding the more questions: %w", err)
	}

	remind := sql.NullInt64{}
	if a.To == AddressOwner {
		remind = sql.NullInt64{Int64: now + ReminderFirst.Milliseconds(), Valid: true}
	}

	id := s.newID("qst")

	if err := q.InsertQuestion(ctx, store.InsertQuestionParams{
		ID: id, DispatchID: d.ID, TaskID: task.ID, RunID: task.RunID, Mode: string(mode), AddressedTo: string(a.To),
		Header: strings.TrimSpace(a.Header), Text: strings.TrimSpace(a.Text), Options: string(options),
		More: string(more), RemindAt: remind, Now: now,
	}); err != nil {
		return "", fmt.Errorf("inserting a question of %s: %w", d.ID, err)
	}

	if err := emitQuestion(ctx, q, now, EventQuestionOpened,
		questionRef{id: id, task: task.ID, run: task.RunID, dispatch: d.ID},
		map[string]any{"mode": string(mode), "addressed_to": string(a.To)}); err != nil {
		return "", err
	}

	// A question for the owner reaches his browsers once it is committed (issue #1047).
	if a.To == AddressOwner {
		if err := queuePush(ctx, q, now, PushQuestion, id); err != nil {
			return "", err
		}
	}

	return id, nil
}

// AckAnswer is the node confirming it handed the answer to the worker. The
// wait is over: the timers start again.
func (s *Service) AckAnswer(ctx context.Context, call NodeCall, questionID string) error {
	return nodeVoid(ctx, s, call, "ack", questionID, func(q *store.Queries, now int64, d store.Dispatch) error {
		if err := checkEpoch(d, call); err != nil {
			return err
		}

		n, err := q.MarkDelivered(ctx, store.MarkDeliveredParams{Now: now, ID: questionID, DispatchID: d.ID})
		if err != nil {
			return fmt.Errorf("recording the delivery of %s: %w", questionID, err)
		}

		if n != 1 {
			row, err := q.GetQuestion(ctx, questionID)
			if err != nil {
				return notFound(err, "question", questionID)
			}

			if row.DispatchID == d.ID && row.DeliveredAt.Valid {
				return nil
			}

			return fmt.Errorf("%w: question %s has no answer to deliver to %s", ErrConflict, questionID, d.ID)
		}

		if err := q.StopWaiting(ctx, store.StopWaitingParams{Now: now, ID: d.ID}); err != nil {
			return fmt.Errorf("resuming the timers of %s: %w", d.ID, err)
		}

		return nil
	})
}

// AnswerQuestion records the answer to an open question. The first answer
// wins: the same answer from the same answerer again returns the stored one,
// anything else is a conflict (Orca's answer_conflict, Omnara's first writer
// wins). The coordinator answers only questions addressed to it; the owner
// answers any. Answering a Gate makes its Task ready.
func (s *Service) AnswerQuestion(ctx context.Context, id string, by Addressee, a Answer) (Question, error) {
	return s.AnswerQuestionFrom(ctx, id, by, a, nil)
}

// AnswerQuestionFrom is AnswerQuestion for an answer that came as a Channel's
// pending message, the owner's reply to a question's card (issue #1171): the
// message is marked done in the write that records the answer, so the answer
// is acted on once, and an answer refused marks nothing. It fails with
// ErrChannelMessageDone when the message is not pending, as a chat message
// written From one does.
func (s *Service) AnswerQuestionFrom(ctx context.Context, id string, by Addressee, a Answer,
	from *ChannelMessageRef,
) (Question, error) {
	if by != AddressCoordinator && by != AddressOwner {
		return Question{}, fmt.Errorf("%w: an answer comes from the coordinator or the owner", ErrInvalid)
	}

	encoded, err := json.Marshal(a)
	if err != nil {
		return Question{}, fmt.Errorf("encoding the answer: %w", err)
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if err := finishFrom(ctx, q, from); err != nil {
			return err
		}

		row, err := q.GetQuestion(ctx, id)
		if err != nil {
			return notFound(err, "question", id)
		}

		question, err := questionFromRow(row)
		if err != nil {
			return err
		}

		if err := validAnswer(question, a); err != nil {
			return err
		}

		switch question.Status {
		case QuestionAnswered:
			if row.Answer.String == string(encoded) && question.AnsweredBy == by {
				return nil
			}

			return fmt.Errorf("%w: question %s already has another answer", ErrConflict, id)
		case QuestionCanceled:
			return fmt.Errorf("%w: question %s was canceled (%s)", ErrConflict, id, question.CancelReason)
		case QuestionOpen:
		}

		if by == AddressCoordinator && question.AddressedTo == AddressOwner {
			return fmt.Errorf("%w: question %s is for the owner", ErrConflict, id)
		}

		n, err := q.AnswerQuestion(ctx, store.AnswerQuestionParams{
			Now: now, Answer: nullString(string(encoded)), AnsweredBy: nullString(string(by)), ID: id,
		})
		if err != nil {
			return fmt.Errorf("answering %s: %w", id, err)
		}

		if n != 1 {
			return fmt.Errorf("%w: question %s changed while answering", ErrConflict, id)
		}

		if err := emitQuestion(ctx, q, now, EventQuestionAnswered,
			questionRef{id: id, task: question.TaskID, run: question.RunID, dispatch: question.DispatchID},
			map[string]any{"mode": string(question.Mode), "answered_by": string(by)}); err != nil {
			return err
		}

		if question.Mode == QuestionGate {
			return transitionTask(ctx, q, now, question.TaskID, TaskReady, BlockedNone, "")
		}

		return nil
	})
	if err != nil {
		return Question{}, err
	}

	return s.GetQuestion(ctx, id)
}

// ForwardQuestion is the coordinator passing a question it was asked to the
// owner (Orca sends questions to the Run, where the coordinator decides).
func (s *Service) ForwardQuestion(ctx context.Context, id string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		forwarded, err := forwardQuestion(ctx, q, now, id, nil)
		if err != nil || forwarded {
			return err
		}

		row, err := q.GetQuestion(ctx, id)
		if err != nil {
			return notFound(err, "question", id)
		}

		return fmt.Errorf("%w: question %s is %s and addressed to the %s", ErrConflict, id, row.Status, row.AddressedTo)
	})
}

// forwardQuestion addresses the open question id, asked of the coordinator, to the owner, in the transaction of q:
// its question.forwarded event, with extra in its payload, and its push to the owner's browsers. It says whether the
// question was forwarded; one no longer open or no longer the coordinator's is left as it is.
func forwardQuestion(ctx context.Context, q *store.Queries, now int64, id string, extra map[string]any,
) (bool, error) {
	n, err := q.ForwardQuestion(ctx, store.ForwardQuestionParams{
		Now: now, RemindAt: sql.NullInt64{Int64: now + ReminderFirst.Milliseconds(), Valid: true}, ID: id,
	})
	if err != nil {
		return false, fmt.Errorf("forwarding %s: %w", id, err)
	}

	if n != 1 {
		return false, nil
	}

	row, err := q.GetQuestion(ctx, id)
	if err != nil {
		return false, notFound(err, "question", id)
	}

	payload := map[string]any{"mode": row.Mode, "addressed_to": string(AddressOwner)}
	maps.Copy(payload, extra)

	if err := emitQuestion(ctx, q, now, EventQuestionForwarded,
		questionRef{id: id, task: row.TaskID, run: row.RunID, dispatch: row.DispatchID}, payload); err != nil {
		return false, err
	}

	// The question forwarded reaches the owner's browsers once it is committed (issue #1047).
	return true, queuePush(ctx, q, now, PushQuestion, id)
}

// GetQuestion returns one question.
func (s *Service) GetQuestion(ctx context.Context, id string) (Question, error) {
	row, err := s.read().GetQuestion(ctx, id)
	if err != nil {
		return Question{}, notFound(err, "question", id)
	}

	question, err := questionFromRow(row)
	if err != nil {
		return Question{}, err
	}

	out := []Question{question}
	if err := s.withSummaries(ctx, out); err != nil {
		return Question{}, err
	}

	return out[0], nil
}

// maxQuestions bounds one ListQuestions listing (issue #1897).
const maxQuestions = 500

// ListQuestions returns questions in the order they were asked. One call
// feeds every place a question appears: the Run's chat with the coordinator,
// the worker's Conversation, and the list of what waits for the owner.
func (s *Service) ListQuestions(ctx context.Context, f QuestionFilter) ([]Question, error) {
	var (
		rows []store.Question
		err  error
	)

	if f.Status == QuestionOpen {
		rows, err = s.read().ListOpenQuestions(ctx, store.ListOpenQuestionsParams{
			RunID: f.RunID, TaskID: f.TaskID, DispatchID: f.DispatchID, AddressedTo: string(f.AddressedTo),
			ChatID: f.ChatID, MaxRows: maxQuestions,
		})
	} else {
		rows, err = s.read().ListQuestions(ctx, store.ListQuestionsParams{
			RunID: f.RunID, TaskID: f.TaskID, DispatchID: f.DispatchID, AddressedTo: string(f.AddressedTo),
			Status: string(f.Status), ChatID: f.ChatID, MaxRows: maxQuestions,
		})
	}

	if err != nil {
		return nil, fmt.Errorf("listing questions: %w", err)
	}

	out := make([]Question, 0, len(rows))

	for _, r := range rows {
		question, err := questionFromRow(r)
		if err != nil {
			return nil, err
		}

		out = append(out, question)
	}

	if err := s.withSummaries(ctx, out); err != nil {
		return nil, err
	}

	return out, nil
}

// withSummaries gives each Gate the summary of the final report its worker
// stopped with, read in one query (issue #1219, decision 5). Only a Gate
// asked in that issue's shape, whose decisions have a header, is given one:
// a Gate asked before, or with one bare question, reads as it did (review of
// PR #1228).
func (s *Service) withSummaries(ctx context.Context, questions []Question) error {
	var ids []string

	for _, q := range questions {
		if summarized(q) {
			ids = append(ids, q.DispatchID)
		}
	}

	if len(ids) == 0 {
		return nil
	}

	encoded, err := json.Marshal(ids)
	if err != nil {
		return fmt.Errorf("encoding the dispatches of the gates: %w", err)
	}

	rows, err := s.read().SummariesOfDispatches(ctx, string(encoded))
	if err != nil {
		return fmt.Errorf("reading the summaries of the gates: %w", err)
	}

	summaries := make(map[string]string, len(rows))
	for _, r := range rows {
		summaries[r.ID] = r.Summary
	}

	for i, q := range questions {
		if summarized(q) {
			questions[i].Summary = summaries[q.DispatchID]
		}
	}

	return nil
}

func summarized(q Question) bool { return q.Mode == QuestionGate && q.Header != "" }

func validAsk(a Ask) error {
	if a.To != AddressCoordinator && a.To != AddressOwner {
		return fmt.Errorf("%w: a question is for the coordinator or the owner", ErrInvalid)
	}

	if len(a.More) > MaxMoreQuestions {
		return fmt.Errorf("%w: a question asks at most %d decisions", ErrInvalid, MaxMoreQuestions+1)
	}

	for _, p := range parts(a.Header, a.Text, a.Options, a.More) {
		if err := validPart(p); err != nil {
			return err
		}
	}

	return nil
}

func validPart(p Part) error {
	text := strings.TrimSpace(p.Text)

	switch {
	case text == "" || utf8.RuneCountInString(text) > MaxQuestionText:
		return fmt.Errorf("%w: a question needs a text of at most %d characters", ErrInvalid, MaxQuestionText)
	case utf8.RuneCountInString(strings.TrimSpace(p.Header)) > MaxQuestionHeader:
		return fmt.Errorf("%w: a question's header is at most %d characters", ErrInvalid, MaxQuestionHeader)
	case len(p.Options) > MaxOptions:
		return fmt.Errorf("%w: a question offers at most %d options", ErrInvalid, MaxOptions)
	}

	for _, o := range p.Options {
		if strings.TrimSpace(o.Label) == "" {
			return fmt.Errorf("%w: every option needs a label", ErrInvalid)
		}

		if utf8.RuneCountInString(o.Description) > MaxQuestionText {
			return fmt.Errorf("%w: an option's description is at most %d characters", ErrInvalid, MaxQuestionText)
		}
	}

	return nil
}

// parts is a question's decisions in order: the first, then the more.
func parts(header, text string, options []Option, more []Part) []Part {
	return append([]Part{{Header: header, Text: text, Options: options}}, more...)
}

// validAnswer checks an answer against the question's decisions: one
// choice for each, the first's at the top and the others' in More.
func validAnswer(q Question, a Answer) error {
	more := q.More
	if len(a.More) != len(more) {
		return fmt.Errorf("%w: answer each of the %d decisions of this question", ErrInvalid, len(more)+1)
	}

	choices := append([]Choice{{Option: a.Option, Text: a.Text}}, a.More...)

	for i, p := range parts(q.Header, q.Text, q.Options, more) {
		if err := validChoice(p.Options, choices[i]); err != nil {
			return err
		}
	}

	return nil
}

func validChoice(options []Option, a Choice) error {
	if utf8.RuneCountInString(a.Text) > MaxAnswerText {
		return fmt.Errorf("%w: an answer's text is at most %d characters", ErrInvalid, MaxAnswerText)
	}

	if len(options) == 0 {
		if a.Option != nil || strings.TrimSpace(a.Text) == "" {
			return fmt.Errorf("%w: this question takes a text answer", ErrInvalid)
		}

		return nil
	}

	if a.Option == nil || *a.Option < 0 || *a.Option >= len(options) {
		return fmt.Errorf("%w: pick one of the %d options", ErrInvalid, len(options))
	}

	if a.Text != "" && !options[*a.Option].AllowsText {
		return fmt.Errorf("%w: option %q takes no text", ErrInvalid, options[*a.Option].Label)
	}

	return nil
}

func nonNilOptions(o []Option) []Option {
	if o == nil {
		return []Option{}
	}

	return o
}

// trimmedParts is the more decisions as stored: their header and text
// trimmed, and each with its options listed, none being an empty list.
func trimmedParts(more []Part) []Part {
	out := make([]Part, 0, len(more))
	for _, p := range more {
		out = append(out, Part{
			Header: strings.TrimSpace(p.Header), Text: strings.TrimSpace(p.Text), Options: nonNilOptions(p.Options),
		})
	}

	return out
}

func questionFromRow(r store.Question) (Question, error) {
	out := Question{
		ID: r.ID, DispatchID: r.DispatchID, TaskID: r.TaskID, RunID: r.RunID, Mode: QuestionMode(r.Mode),
		AddressedTo: Addressee(r.AddressedTo), Header: r.Header, Text: r.Text, Status: QuestionStatus(r.Status),
		CancelReason: r.CancelReason.String, AnsweredBy: Addressee(r.AnsweredBy.String),
		AnsweredAt: optionalTime(r.AnsweredAt), DeliveredAt: optionalTime(r.DeliveredAt),
		RemindAt: optionalTime(r.RemindAt), CreatedAt: millis(r.CreatedAt),
	}

	if err := json.Unmarshal([]byte(r.Options), &out.Options); err != nil {
		return Question{}, fmt.Errorf("decoding the options of %s: %w", r.ID, err)
	}

	// A question asked before issue #1219 has no more decisions ('[]').
	if err := json.Unmarshal([]byte(r.More), &out.More); err != nil {
		return Question{}, fmt.Errorf("decoding the more decisions of %s: %w", r.ID, err)
	}

	if len(out.More) == 0 {
		out.More = nil
	}

	if r.Answer.Valid {
		var a Answer
		if err := json.Unmarshal([]byte(r.Answer.String), &a); err != nil {
			return Question{}, fmt.Errorf("decoding the answer of %s: %w", r.ID, err)
		}

		out.Answer = &a
	}

	return out, nil
}

// remindCoordinatorQuestions follows the questions asked of the coordinator that stay open (issue #2091): a question
// open for CoordinatorQuestionWait wakes the coordinator once more, with an escalation of kind question_reminder; one
// still open CoordinatorQuestionWait after that wake is forwarded to the owner, whose Inbox then holds it (InboxNeedsYou
// counts the owner's open questions). Each happens once per question, kept in question_reminders and in the
// question's addressee, so a restart repeats neither (oh-my-opencode re-injects an idle session's prompt a capped
// number of times, docs/guide/orchestration.md:178). A question of a Run that ended is left alone.
func remindCoordinatorQuestions(ctx context.Context, q *store.Queries, now int64, out *Reaped) error {
	cutoff := now - CoordinatorQuestionWait.Milliseconds()

	forward, err := q.CoordinatorQuestionsToForward(ctx, cutoff)
	if err != nil {
		return fmt.Errorf("listing the questions to forward to the owner: %w", err)
	}

	for _, r := range forward {
		if _, err := forwardQuestion(ctx, q, now, r.ID, map[string]any{"by": "control_plane"}); err != nil {
			return err
		}
	}

	remind, err := q.CoordinatorQuestionsToRemind(ctx, cutoff)
	if err != nil {
		return fmt.Errorf("listing the questions to remind the coordinator of: %w", err)
	}

	for _, r := range remind {
		if err := q.RecordQuestionReminder(ctx, store.RecordQuestionReminderParams{QuestionID: r.ID, At: now}); err != nil {
			return fmt.Errorf("recording the reminder of %s: %w", r.ID, err)
		}

		// Reap writes its event with the other escalations of the pass.
		out.Escalations = append(out.Escalations, Escalation{
			Kind: EscalationQuestionReminder, DispatchID: r.DispatchID, QuestionID: r.ID, Reason: questionUnanswered,
		})
	}

	return nil
}

// questionUnanswered is the reason of the question_reminder escalation that wakes the coordinator about its own
// question again (issue #2091).
const questionUnanswered = "unanswered_by_coordinator"

// unansweredQuestionWakeText is what the question_reminder escalation of a question to the coordinator asks of it.
func unansweredQuestionWakeText(e store.Event) string {
	return fmt.Sprintf("A worker on task %s has waited an hour for your answer to question %s. Answer it, or forward "+
		"it to the owner as the guide's Questions say; if it is still open an hour from now, the control plane forwards "+
		"it to the owner's Inbox: hypomnema questions show %s --json", e.TaskID.String, e.QuestionID.String,
		e.QuestionID.String)
}
