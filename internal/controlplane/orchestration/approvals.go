package orchestration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
)

// Approvals (issue #154): a request to a service that a Policy answered ASK
// waits for the owner. An Approval is his answer to one such request; it is
// not a Gate, which is a decision a Task waits on. Onyx keeps the same record
// (its approval row: who asked, the actions, the decoded request, the
// decision and how far it reaches).

// ApprovalStatus is where an Approval stands.
type ApprovalStatus string

// The statuses of an Approval.
const (
	ApprovalPending  ApprovalStatus = "pending"
	ApprovalApproved ApprovalStatus = "approved"
	ApprovalRejected ApprovalStatus = "rejected"
)

// ApprovalScope is how far an approval reaches.
type ApprovalScope string

// The scopes of an approval: this one request, or the action for the rest of
// the Run or the chat that asked (Onyx's "approve for the session").
const (
	ScopeOnce    ApprovalScope = "once"
	ScopeSession ApprovalScope = "session"
	// ScopeRoutine is "always for this Routine" (issue #211): the action
	// passes in the later runs of the Routine whose run asked, until the
	// Routine's prompt, script or schedule changes or the owner takes the
	// grant back (OpenClaw's standing grant, bound to the job and its config
	// revision: src/gateway/operator-approval-standing-grants.types.ts).
	ScopeRoutine ApprovalScope = "routine"
)

// The answers an action of a Connection may have.
const (
	PolicyAllow = "allow"
	PolicyAsk   = "ask"
	PolicyNever = "never"
)

// maxApprovals bounds one listing.
const maxApprovals = 200

// Field is one line of a decoded request, as the owner reads it: "To", and
// who.
type Field struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Approval is one request waiting for, or answered by, the owner.
type Approval struct {
	ID          string
	Integration string
	Label       string
	// Action is the action's id in its Integration's catalog; ActionName
	// what the owner reads.
	Action     string
	ActionName string
	// DispatchID, TaskID and RunID are set when a worker asked; ChatID when
	// a chat's coordinator did.
	DispatchID string
	TaskID     string
	RunID      string
	ChatID     string
	// RoutineID and RoutineRunID are set when a Routine's run asked.
	RoutineID    string
	RoutineRunID string
	// AttemptID is the attempt at an Inbox to-do that asked (inboxstore's Work.Attempt), when one did.
	AttemptID string
	// AskedBy names the agent in words: "pi" or "worker".
	AskedBy string
	Title   string
	Payload []Field
	Status  ApprovalStatus
	Scope   ApprovalScope
	// Used says an approval for one request has run.
	Used bool
	// Expired says nobody answered: it was refused when the wait of its
	// Routine's run ran out, or when the run ended.
	Expired   bool
	CreatedAt time.Time
	DecidedAt *time.Time
}

// NewApproval is a held request to record.
type NewApproval struct {
	Integration string
	Label       string
	Action      string
	ActionName  string
	DispatchID  string
	ChatID      string
	// RunKey is the key of the Routine's run whose script asks, which its
	// launcher was given; a prompt run is known by its chat.
	RunKey string
	// AttemptID is the attempt at an Inbox to-do the request is made in (inboxstore's Work.Attempt), empty when
	// none: the Approval records it, so the item waits only for what its own attempt asked
	// (inboxstore.Store.LinkApprovalTx), and the same request in another attempt is another Approval.
	AttemptID string
	AskedBy   string
	Title     string
	Payload   []Field
	// MatchHash is a digest of the decoded request: a repeat of the same
	// request has the same one, whatever its bytes.
	MatchHash string
}

// ApprovalFilter selects Approvals; empty fields match everything.
type ApprovalFilter struct {
	Status    ApprovalStatus
	ChatID    string
	TaskID    string
	RoutineID string
}

// AskApproval answers a held request from what the owner already said, or
// records it for him to answer. granted is true when the request may run
// now: the owner approved the action for the rest of this Run or chat, or
// approved this very request before and it has not run since. Otherwise the
// Approval returned is the one to wait on: the pending one of the same
// request when there is one, a new one when there is not.
func (s *Service) AskApproval(ctx context.Context, n NewApproval) (approval Approval, granted bool, err error) {
	if n.Integration == "" || n.Label == "" || n.Action == "" || n.MatchHash == "" || n.Title == "" {
		return Approval{}, false, fmt.Errorf("%w: an approval needs its connection, action, title and digest", ErrInvalid)
	}

	payload, err := json.Marshal(n.Payload)
	if err != nil {
		return Approval{}, false, fmt.Errorf("encoding the request shown to the owner: %w", err)
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		taskID, runID, err := runOfDispatch(ctx, q, n.DispatchID)
		if err != nil {
			return err
		}

		routineID, routineRunID, err := s.routineRunOfAsker(ctx, q, n.RunKey, n.ChatID)
		if err != nil {
			return err
		}

		if granted, err = standingGrant(ctx, q, n, runID, routineID); err != nil || granted {
			return err
		}

		same, err := q.ListApprovalsByMatch(ctx, store.ListApprovalsByMatchParams{
			MatchHash: n.MatchHash, Integration: n.Integration, Label: n.Label, Action: n.Action,
		})
		if err != nil {
			return fmt.Errorf("reading the approvals of the same request: %w", err)
		}

		for _, row := range same {
			// Only what the same Run or the same chat asked, in the same attempt at a to-do: an approval never
			// crosses to another (Hermes binds a session to its task's run, gateway/session_kanban.py).
			if row.RunID.String != runID || row.ChatID.String != n.ChatID || row.RoutineRunID.String != routineRunID ||
				row.AttemptID.String != n.AttemptID {
				continue
			}

			switch {
			case row.Status == string(ApprovalApproved) && row.Scope.String == string(ScopeOnce) && !row.UsedAt.Valid:
				used, err := q.UseApproval(ctx, store.UseApprovalParams{ID: row.ID, Now: sql.NullInt64{Int64: now, Valid: true}})
				if err != nil {
					return fmt.Errorf("using approval %s: %w", row.ID, err)
				}

				if used == 1 {
					granted = true
					approval, err = approvalFromRow(row)

					return err
				}
			case row.Status == string(ApprovalPending):
				approval, err = approvalFromRow(row)

				return err
			}
		}

		id := s.newID("apr")
		if err := q.InsertApproval(ctx, store.InsertApprovalParams{
			ID: id, Integration: n.Integration, Label: n.Label, Action: n.Action, ActionName: n.ActionName,
			DispatchID: nullString(n.DispatchID), TaskID: nullString(taskID), RunID: nullString(runID),
			ChatID: nullString(n.ChatID), AskedBy: n.AskedBy, Title: n.Title, Payload: string(payload),
			MatchHash: n.MatchHash, RoutineID: nullString(routineID), RoutineRunID: nullString(routineRunID),
			AttemptID: nullString(n.AttemptID), Now: now,
		}); err != nil {
			return fmt.Errorf("recording the approval: %w", err)
		}

		// The owner's browsers are told once it is committed (issue #1047).
		if err := queuePush(ctx, q, now, PushApproval, id); err != nil {
			return err
		}

		// The item whose attempt asked waits for the owner too, in review (issue #1004).
		if n.AttemptID != "" {
			if err := s.inbox.LinkApprovalTx(ctx, q, now, id, n.AttemptID); err != nil {
				return err
			}
		}

		// The run waits for the owner while its call does.
		if routineRunID != "" {
			if err := routinestore.WaitRunTx(ctx, q, routineRunID); err != nil {
				return err
			}
		}

		row, err := q.GetApproval(ctx, id)
		if err != nil {
			return fmt.Errorf("reading approval %s: %w", id, err)
		}

		approval, err = approvalFromRow(row)

		return err
	})
	if err != nil {
		return Approval{}, false, err
	}

	return approval, granted, nil
}

// resumeRunOf lets a Routine's run go on once nothing it asked is open.
func resumeRunOf(ctx context.Context, q *store.Queries, now int64, runID sql.NullString) error {
	if !runID.Valid {
		return nil
	}

	pending, err := q.CountPendingApprovalsOfRoutineRun(ctx, runID)
	if err != nil {
		return fmt.Errorf("counting the open approvals of run %s: %w", runID.String, err)
	}

	if pending > 0 {
		return nil
	}

	return routinestore.ResumeRunTx(ctx, q, runID.String)
}

// ExpireApproval refuses an Approval nobody answered while the call of a
// Routine's run waited for it. An Approval that was answered meanwhile is
// returned as answered.
func (s *Service) ExpireApproval(ctx context.Context, id string) (Approval, error) {
	var out Approval

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		if _, err := q.ExpireApproval(ctx, store.ExpireApprovalParams{
			ID: id, Now: sql.NullInt64{Int64: now, Valid: true},
		}); err != nil {
			return fmt.Errorf("refusing approval %s: %w", id, err)
		}

		row, err := q.GetApproval(ctx, id)
		if err != nil {
			return notFound(err, "approval", id)
		}

		// The item that waited for it is open again (issue #1004).
		if row.Expired == 1 {
			if err := s.inbox.ApprovalAnsweredTx(ctx, q, now, id, false,
				"nobody answered the approval of "+strconv.Quote(row.Title)+" in time"); err != nil {
				return err
			}
		}

		if err := resumeRunOf(ctx, q, now, row.RoutineRunID); err != nil {
			return err
		}

		out, err = approvalFromRow(row)

		return err
	})
	if err != nil {
		return Approval{}, err
	}

	return out, nil
}

// StandingGrant reports whether the owner allowed an action for the rest of the Run or chat that asks, or for its
// Routine, without recording anything: of a request that names several actions, each needs its own answer, and one
// action's grant never carries another (review of #746).
func (s *Service) StandingGrant(ctx context.Context, n NewApproval) (bool, error) {
	q := s.read()

	_, runID, err := runOfDispatch(ctx, q, n.DispatchID)
	if err != nil {
		return false, err
	}

	routineID, _, err := s.routineRunOfAsker(ctx, q, n.RunKey, n.ChatID)
	if err != nil {
		return false, err
	}

	return standingGrant(ctx, q, n, runID, routineID)
}

// routineRunOfAsker attributes a request to a live Routine run. A supplied
// key takes precedence over chat attribution, even if the key is unknown.
func (s *Service) routineRunOfAsker(
	ctx context.Context, q *store.Queries, runKey, chatID string,
) (string, string, error) {
	if runKey != "" {
		found, err := s.lookupCredential(ctx, q, runKey, bearertoken.Run)
		if errors.Is(err, ErrNotFound) {
			return "", "", nil
		}

		return found.routineID, found.routineRunID, err
	}

	if chatID != "" {
		return routinestore.RunOfChatTx(ctx, q, chatID)
	}

	return "", "", nil
}

// standingGrant is whether an action is allowed for the asker's Routine, or for the rest of its Run or chat.
func standingGrant(ctx context.Context, q *store.Queries, n NewApproval, runID, routineID string) (bool, error) {
	if routineID != "" {
		always, err := routinestore.GrantedTx(ctx, q, routineID, n.Integration, n.Label, n.Action)
		if err != nil || always {
			return always, err
		}
	}

	if runID == "" && n.ChatID == "" {
		return false, nil
	}

	sessions, err := q.CountSessionApprovals(ctx, store.CountSessionApprovalsParams{
		Integration: n.Integration, Label: n.Label, Action: n.Action, RunID: runID, ChatID: n.ChatID,
	})
	if err != nil {
		return false, fmt.Errorf("reading the approvals of the session: %w", err)
	}

	return sessions > 0, nil
}

// runOfDispatch returns a Dispatch's Task and Run; both empty for no
// Dispatch, or one that is gone.
func runOfDispatch(ctx context.Context, q *store.Queries, dispatchID string) (taskID, runID string, err error) {
	if dispatchID == "" {
		return "", "", nil
	}

	dispatch, err := q.GetDispatch(ctx, dispatchID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}

	if err != nil {
		return "", "", fmt.Errorf("reading dispatch %s: %w", dispatchID, err)
	}

	task, err := q.GetTask(ctx, dispatch.TaskID)
	if errors.Is(err, sql.ErrNoRows) {
		return dispatch.TaskID, "", nil
	}

	if err != nil {
		return "", "", fmt.Errorf("reading task %s: %w", dispatch.TaskID, err)
	}

	return task.ID, task.RunID, nil
}

// GetApproval returns one Approval.
func (s *Service) GetApproval(ctx context.Context, id string) (Approval, error) {
	row, err := s.read().GetApproval(ctx, id)
	if err != nil {
		return Approval{}, notFound(err, "approval", id)
	}

	return approvalFromRow(row)
}

// ListApprovals lists Approvals, the newest first.
func (s *Service) ListApprovals(ctx context.Context, f ApprovalFilter) ([]Approval, error) {
	var (
		rows []store.Approval
		err  error
	)

	if f.Status == ApprovalPending {
		rows, err = s.read().ListPendingApprovals(ctx, store.ListPendingApprovalsParams{
			ChatID: f.ChatID, TaskID: f.TaskID, RoutineID: f.RoutineID, MaxRows: maxApprovals,
		})
	} else {
		rows, err = s.read().ListApprovals(ctx, store.ListApprovalsParams{
			Status: string(f.Status), ChatID: f.ChatID, TaskID: f.TaskID, RoutineID: f.RoutineID, MaxRows: maxApprovals,
		})
	}

	if err != nil {
		return nil, fmt.Errorf("listing approvals: %w", err)
	}

	out := make([]Approval, 0, len(rows))

	for _, row := range rows {
		a, err := approvalFromRow(row)
		if err != nil {
			return nil, err
		}

		out = append(out, a)
	}

	return out, nil
}

// DecideApproval records the owner's answer. The first answer wins: the same
// answer again returns the stored Approval, another is a conflict, as a
// question's answer. An Approval asked in a chat leaves a row there in the
// same transaction (issue #465), as t3code keeps an answered request in its
// timeline and AI Elements shows a confirmation accepted or rejected; pi is
// given the row only when TellAgentOfApproval marks it.
func (s *Service) DecideApproval(ctx context.Context, id string, approve bool, scope ApprovalScope) (Approval, error) {
	status := ApprovalRejected
	stored := sql.NullString{}
	standing := int64(0)

	if approve {
		if scope != ScopeOnce && scope != ScopeSession && scope != ScopeRoutine {
			return Approval{}, fmt.Errorf("%w: an approval is for this once, for the session or always for the routine",
				ErrInvalid)
		}

		status, stored = ApprovalApproved, nullString(string(scope))

		// The table's check knows once and session: "always for this Routine" is kept as a session's approval
		// that stands (migration 00056).
		if scope == ScopeRoutine {
			stored, standing = nullString(string(ScopeSession)), 1
		}
	}

	var out Approval

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		row, err := q.GetApproval(ctx, id)
		if err != nil {
			return notFound(err, "approval", id)
		}

		if row.Status != string(ApprovalPending) {
			if row.Status == string(status) && row.Scope == stored && row.Standing == standing {
				out, err = approvalFromRow(row)

				return err
			}

			return fmt.Errorf("%w: approval %s was already answered", ErrConflict, id)
		}

		switch {
		case standing == 1 && !row.RoutineID.Valid:
			return fmt.Errorf("%w: approval %s was not asked in a routine's run", ErrInvalid, id)
		case standing == 0 && stored.String == string(ScopeSession) && !row.RunID.Valid && !row.ChatID.Valid:
			return fmt.Errorf("%w: approval %s has no Run or chat to approve for", ErrInvalid, id)
		}

		if _, err := q.DecideApproval(ctx, store.DecideApprovalParams{
			ID: id, Status: string(status), Scope: stored, Standing: standing,
			Now: sql.NullInt64{Int64: now, Valid: true},
		}); err != nil {
			return fmt.Errorf("answering approval %s: %w", id, err)
		}

		if standing == 1 {
			// The grant is for the Routine as it is now: a change of what it runs, or when, ends it.
			if err := routinestore.GrantTx(ctx, q, now, routinestore.RoutineGrant{
				RoutineID: row.RoutineID.String, Integration: row.Integration, Label: row.Label, Action: row.Action,
				ActionName: row.ActionName, ApprovalID: id,
			}); err != nil {
				return err
			}
		}

		if err := resumeRunOf(ctx, q, now, row.RoutineRunID); err != nil {
			return err
		}

		// The item waiting for it goes on, or is open again with the owner's no (issue #1004).
		if err := s.inbox.ApprovalAnsweredTx(ctx, q, now, id, approve,
			"the owner rejected "+strconv.Quote(row.Title)); err != nil {
			return err
		}

		row, err = q.GetApproval(ctx, id)
		if err != nil {
			return fmt.Errorf("reading approval %s: %w", id, err)
		}

		out, err = approvalFromRow(row)
		if err != nil || out.ChatID == "" {
			return err
		}

		if err := q.InsertChatApproval(ctx, store.InsertChatApprovalParams{
			ChatID: out.ChatID, Text: approvalNotice(out), ApprovalID: nullString(id), Now: now,
		}); err != nil {
			return fmt.Errorf("keeping the answer to approval %s in chat %s: %w", id, out.ChatID, err)
		}

		return q.TouchChat(ctx, store.TouchChatParams{ID: out.ChatID, Now: now})
	})
	if err != nil {
		return Approval{}, err
	}

	return out, nil
}

// approvalNotice says what the owner answered and what the agent that asked
// does now: a chat's row, which pi reads when it is told, or the answer to
// the question a worker waits on.
func approvalNotice(a Approval) string {
	if a.Status != ApprovalApproved {
		return fmt.Sprintf("Denied: %q (%s). Do not run it; say so in your report.", a.Title, a.ID)
	}

	where := "this Run"
	if a.ChatID != "" {
		where = "this chat"
	}

	switch a.Scope {
	case ScopeSession:
		return fmt.Sprintf("Approved: %q (%s), and %s for the rest of %s. Run the same command again.",
			a.Title, a.ID, a.ActionName, where)
	case ScopeRoutine:
		return fmt.Sprintf("Approved: %q (%s), and %s always for this routine. Run the same command again.",
			a.Title, a.ID, a.ActionName)
	default:
		return fmt.Sprintf("Approved: %q (%s), this once. Run the same command again, unchanged: it will pass once.",
			a.Title, a.ID)
	}
}

// ApprovedOnce says whether the owner approved this very request of a chat, once, and it has not run yet (issue
// #748): an act he approved after its turn ended runs on that approval alone, as OpenClaw runs an exec approved
// later by the approval's authority (src/agents/bash-tools.exec-approval-followup.ts). It only reads: AskApproval
// uses the approval when the request runs, so it takes the same approvals AskApproval would: those of the same
// attempt at an Inbox to-do, or of none when the request is made in none (issue #845).
func (s *Service) ApprovedOnce(ctx context.Context, n NewApproval) (bool, error) {
	if n.ChatID == "" || n.MatchHash == "" {
		return false, nil
	}

	same, err := s.read().ListApprovalsByMatch(ctx, store.ListApprovalsByMatchParams{
		MatchHash: n.MatchHash, Integration: n.Integration, Label: n.Label, Action: n.Action,
	})
	if err != nil {
		return false, fmt.Errorf("reading the approvals of the same request: %w", err)
	}

	for _, row := range same {
		if row.ChatID.String == n.ChatID && !row.RunID.Valid && !row.RoutineRunID.Valid &&
			row.AttemptID.String == n.AttemptID && row.Status == string(ApprovalApproved) &&
			row.Scope.String == string(ScopeOnce) && !row.UsedAt.Valid {
			return true, nil
		}
	}

	return false, nil
}

// UseApproval marks an approval for one request as run. It reports whether
// this call was the one that used it: an approval for one request runs once.
func (s *Service) UseApproval(ctx context.Context, id string) (bool, error) {
	used := false

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.UseApproval(ctx, store.UseApprovalParams{ID: id, Now: sql.NullInt64{Int64: now, Valid: true}})
		used = n == 1

		return err
	})
	if err != nil {
		return false, fmt.Errorf("using approval %s: %w", id, err)
	}

	return used, nil
}

// TellAgentOfApproval lets the agent that asked know the owner answered
// after its request had ended (owner, 2026-11-11). A chat's coordinator is
// given the answer's row in its chat, which DecideApproval wrote (issue
// #465), once. A worker gets the answer to the question it waits on; a
// worker that asked none is not waiting and is told nothing. told says
// whether anyone was.
func (s *Service) TellAgentOfApproval(ctx context.Context, a Approval) (told bool, err error) {
	if a.ChatID != "" {
		err := s.write(ctx, func(q *store.Queries, _ int64) error {
			n, err := q.TellChatOfApproval(ctx, nullString(a.ID))
			told = n > 0

			return err
		})
		if err != nil {
			return false, fmt.Errorf("telling chat %s of approval %s: %w", a.ChatID, a.ID, err)
		}

		return told, nil
	}

	if a.DispatchID == "" {
		return false, nil
	}

	question, err := s.read().OpenQuestionOfDispatch(ctx, a.DispatchID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading the question dispatch %s waits on: %w", a.DispatchID, err)
	}

	if _, err := s.AnswerQuestion(ctx, question, AddressOwner, Answer{Text: approvalNotice(a)}); err != nil {
		return false, fmt.Errorf("answering the question dispatch %s waits on: %w", a.DispatchID, err)
	}

	return true, nil
}

// ActionPolicies returns the owner's answers for a Connection's actions,
// by action id; an action that is not there has its default.
func (s *Service) ActionPolicies(ctx context.Context, integration, label string) (map[string]string, error) {
	rows, err := s.read().ListActionPolicies(ctx, store.ListActionPoliciesParams{Integration: integration, Label: label})
	if err != nil {
		return nil, fmt.Errorf("reading the action policies of %s: %w", Use(integration, label), err)
	}

	out := make(map[string]string, len(rows))
	for _, row := range rows {
		out[row.Action] = row.Policy
	}

	return out, nil
}

// SetActionPolicy keeps the owner's answer for one action of a Connection;
// an empty policy returns the action to its default.
func (s *Service) SetActionPolicy(ctx context.Context, integration, label, action, policy string) error {
	if integration == "" || label == "" || action == "" {
		return fmt.Errorf("%w: name the connection and the action", ErrInvalid)
	}

	if policy != "" && policy != PolicyAllow && policy != PolicyAsk && policy != PolicyNever {
		return fmt.Errorf("%w: an action is allowed, asked about or never done", ErrInvalid)
	}

	all, err := s.ConnectionsOf(ctx, integration)
	if err != nil {
		return err
	}

	if !slices.ContainsFunc(all, func(c Connection) bool { return c.Label == label }) {
		return fmt.Errorf("%w: connection %s", ErrNotFound, Use(integration, label))
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if policy == "" {
			return q.DeleteActionPolicy(ctx, store.DeleteActionPolicyParams{
				Integration: integration, Label: label, Action: action,
			})
		}

		return q.UpsertActionPolicy(ctx, store.UpsertActionPolicyParams{
			Integration: integration, Label: label, Action: action, Policy: policy, Now: now,
		})
	})
	if err != nil {
		return fmt.Errorf("keeping the policy of %s for %s: %w", action, Use(integration, label), err)
	}

	return nil
}

func approvalFromRow(row store.Approval) (Approval, error) {
	var payload []Field
	if err := json.Unmarshal([]byte(row.Payload), &payload); err != nil {
		return Approval{}, fmt.Errorf("reading the request of approval %s: %w", row.ID, err)
	}

	scope := ApprovalScope(row.Scope.String)
	if row.Standing == 1 {
		scope = ScopeRoutine
	}

	return Approval{
		RoutineID: row.RoutineID.String, RoutineRunID: row.RoutineRunID.String, AttemptID: row.AttemptID.String,
		ID: row.ID, Integration: row.Integration, Label: row.Label, Action: row.Action, ActionName: row.ActionName,
		DispatchID: row.DispatchID.String, TaskID: row.TaskID.String, RunID: row.RunID.String,
		ChatID: row.ChatID.String, AskedBy: row.AskedBy, Title: row.Title, Payload: payload,
		Status: ApprovalStatus(row.Status), Scope: scope, Used: row.UsedAt.Valid, Expired: row.Expired == 1,
		CreatedAt: millis(row.CreatedAt), DecidedAt: optionalTime(row.DecidedAt),
	}, nil
}
