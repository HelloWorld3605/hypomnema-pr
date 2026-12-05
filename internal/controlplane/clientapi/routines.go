package clientapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/routines"
)

// Routines (issue #211): work a Bot does on a schedule. Every token reads
// them. The owner makes, changes, pauses, runs and removes one; a Bot, with
// its pi's token (issue #260), makes or changes one of its own from its chat
// and runs it once, as OpenMausBot's bot does through its tool and applies
// at once (server/routine-requests.ts L962-966). Pausing, removing, undoing
// a Bot's change and taking a grant back are the owner's (policy.go).

// Routines starts and stops the runs the owner asks for: the control
// plane's runner.
type Routines interface {
	// RunNow starts a run by hand; a conflict while another still goes.
	RunNow(ctx context.Context, id string) (routinestore.RoutineRun, error)
	// Remove removes a Routine and stops its live run.
	Remove(ctx context.Context, id string) error
	// Undo undoes a Bot's last change; removed says the Routine is gone.
	Undo(ctx context.Context, id string) (r routinestore.Routine, removed bool, err error)
	// Attach keeps the file the launcher of a live run gives for its delivery.
	Attach(ctx context.Context, routineID, key string, a routines.Attachment) error
}

// WithRoutines sets what runs the Routines.
func (s *Server) WithRoutines(r Routines) *Server {
	s.routines = r

	return s
}

var errNoRoutines = fmt.Errorf("%w: this control plane runs no routines", orchestration.ErrUnavailable)

func toRoutineRun(r routinestore.RoutineRun) openapi.RoutineRun {
	out := openapi.RoutineRun{
		Id: r.ID, RoutineId: r.RoutineID, StartedBy: openapi.RoutineRunStartedBy(r.StartedBy),
		State: openapi.RoutineRunState(r.State), StartedAt: r.StartedAt, EndedAt: r.EndedAt, ExitCode: r.ExitCode,
		Output: r.Output, Error: r.Error, ChatId: opt(r.ChatID),
	}

	if r.Delivery != "" {
		delivery := openapi.RoutineRunDelivery(r.Delivery)
		out.Delivery = &delivery
	}

	if len(r.Deliveries) > 0 {
		deliveries := toRoutineDeliveries(r.Deliveries)
		out.Deliveries = &deliveries
	}

	if r.Event != nil {
		out.EventSource = opt(r.Event.Source)
		out.EventKind = opt(r.Event.Kind)
		out.EventSubject = opt(r.Event.Subject)
	}

	return out
}

func toRoutineEventTriggers(ts []routinestore.EventTrigger) *[]openapi.RoutineEventTrigger {
	if len(ts) == 0 {
		return nil
	}

	out := make([]openapi.RoutineEventTrigger, len(ts))

	for i, t := range ts {
		item := openapi.RoutineEventTrigger{
			Id:              opt(t.ID),
			Source:          openapi.RoutineEventTriggerSource(t.Source),
			Kind:            t.Kind,
			Subject:         opt(t.Subject),
			Label:           opt(t.Label),
			TextContains:    opt(t.TextContains),
			DebounceSeconds: ptr(t.DebounceSeconds),
			MaxWaitSeconds:  ptr(t.MaxWaitSeconds),
		}

		if len(t.In) > 0 {
			in := append([]string(nil), t.In...)
			item.In = &in
		}

		if len(t.From) > 0 {
			from := append([]string(nil), t.From...)
			item.From = &from
		}

		if len(t.ExceptFrom) > 0 {
			exceptFrom := append([]string(nil), t.ExceptFrom...)
			item.ExceptFrom = &exceptFrom
		}

		if t.FromOwner {
			v := true
			item.FromOwner = &v
		}

		out[i] = item
	}

	return &out
}

func fromRoutineEventTriggers(raw *[]openapi.RoutineEventTrigger) []routinestore.EventTrigger {
	if raw == nil || len(*raw) == 0 {
		return nil
	}

	out := make([]routinestore.EventTrigger, len(*raw))

	for i, t := range *raw {
		out[i] = routinestore.EventTrigger{
			ID:              val(t.Id),
			Source:          string(t.Source),
			Kind:            t.Kind,
			In:              val(t.In),
			Subject:         val(t.Subject),
			Label:           val(t.Label),
			TextContains:    val(t.TextContains),
			From:            val(t.From),
			ExceptFrom:      val(t.ExceptFrom),
			FromOwner:       val(t.FromOwner),
			DebounceSeconds: val(t.DebounceSeconds),
			MaxWaitSeconds:  val(t.MaxWaitSeconds),
		}
	}

	return out
}

// toRoutineDeliveries is how a run went to each destination; a send that has not ended yet is unknown so far.
func toRoutineDeliveries(ds []routinestore.Delivery) []openapi.RoutineDelivery {
	out := make([]openapi.RoutineDelivery, len(ds))

	for i, d := range ds {
		out[i] = openapi.RoutineDelivery{
			To: d.To, Delivery: openapi.RoutineDeliveryDelivery(d.Delivery), Error: opt(d.Error),
		}

		if d.Delivery == "" {
			out[i].Delivery, out[i].Error = openapi.RoutineDeliveryDeliveryUnknown, opt("being sent")
		}
	}

	return out
}

// routine is a Routine as the API shows it: with its schedule in words, its
// last run and what the owner allowed it always.
func (s *Server) routine(ctx context.Context, r routinestore.Routine) (openapi.Routine, error) {
	bot, err := s.svc.GetBot(ctx, r.Bot)
	if err != nil {
		return openapi.Routine{}, err
	}

	out := openapi.Routine{
		Id: r.ID, Bot: r.Bot, Name: r.Name, Kind: openapi.RoutineKind(r.Kind), Prompt: opt(r.Prompt),
		Access: openapi.RoutineAccess(r.Access),
		Script: opt(r.Script), ScriptText: opt(r.ScriptText), BuiltinCheck: opt(r.BuiltinCheck),
		EveryMinutes: ptr(r.EveryMinutes), Cron: opt(r.Cron),
		Timezone: opt(r.Timezone), Triggers: toRoutineEventTriggers(r.Triggers),
		Schedule:       routinestore.ScheduleWords(r),
		Sentence:       routinestore.RoutineSentence(r, bot.Name),
		TimeoutSeconds: int(r.Timeout.Seconds()), State: openapi.RoutineState(r.State),
		PausedReason: opt(r.PausedReason), Summary: opt(r.Summary), ChatId: opt(r.ChatID), Announce: r.Announce,
		NextRunAt: r.NextRunAt, Failures: r.Failures, Skipped: r.Skipped, LastSkippedAt: r.LastSkippedAt,
		CreatedBy: r.CreatedBy, CanUndo: r.CanUndo, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		Grants: []openapi.RoutineGrant{},
	}

	if !r.Deliver.None() {
		deliver := r.Deliver.Strings()
		out.Deliver, out.DeliverApproved = &deliver, &r.DeliverApproved

		runID, _, last, err := s.svc.Routines().LastDeliveries(ctx, r.ID)
		if err != nil {
			return openapi.Routine{}, err
		}

		if len(last) > 0 {
			deliveries := toRoutineDeliveries(last)
			out.LastDeliveries, out.LastDeliveryRunId = &deliveries, &runID
		}
	}

	runs, err := s.svc.Routines().ListRoutineRuns(ctx, r.ID, 1)
	if err != nil {
		return openapi.Routine{}, err
	}

	if len(runs) > 0 {
		last := toRoutineRun(runs[0])
		out.LastRun = &last
	}

	grants, err := s.svc.Routines().RoutineGrants(ctx, r.ID)
	if err != nil {
		return openapi.Routine{}, err
	}

	for _, g := range grants {
		out.Grants = append(out.Grants, openapi.RoutineGrant{
			Integration: g.Integration, Label: g.Label, Action: g.Action, ActionName: g.ActionName, CreatedAt: g.CreatedAt,
		})
	}

	return out, nil
}

// ListRoutines lists the Routines, each with its last run.
func (s *Server) ListRoutines(ctx context.Context, req openapi.ListRoutinesRequestObject,
) (openapi.ListRoutinesResponseObject, error) {
	all, err := s.svc.Routines().ListRoutines(ctx, routinestore.RoutineFilter{
		Bot: val(req.Params.Bot), ChatID: val(req.Params.ChatId),
	})
	if err != nil {
		return nil, err
	}

	out := openapi.ListRoutines200JSONResponse{Data: make([]openapi.Routine, 0, len(all))}

	for _, r := range all {
		shown, err := s.routine(ctx, r)
		if err != nil {
			return nil, err
		}

		out.Data = append(out.Data, shown)
	}

	return out, nil
}

// GetRoutine returns a Routine.
func (s *Server) GetRoutine(ctx context.Context, req openapi.GetRoutineRequestObject,
) (openapi.GetRoutineResponseObject, error) {
	r, err := s.svc.Routines().GetRoutine(ctx, req.RoutineId)
	if err != nil {
		return nil, err
	}

	shown, err := s.routine(ctx, r)
	if err != nil {
		return nil, err
	}

	return openapi.GetRoutine200JSONResponse(shown), nil
}

// PutRoutine makes a Routine of a Bot or changes the one of that name. A
// coordinator's token is a Bot's: its change is made from a chat the Bot
// talks in and can be undone; a Routine's own run is refused.
func (s *Server) PutRoutine(ctx context.Context, req openapi.PutRoutineRequestObject,
) (openapi.PutRoutineResponseObject, error) {
	b := req.Body
	tok := principal(ctx)

	// A pi's token makes the Routines of its own Bot, from its own chat.
	if err := botAllowed(tok, req.BotId); err != nil {
		return nil, err
	}
	if b.Access != nil && tok.Kind != bearertoken.Owner {
		return nil, fmt.Errorf("%w: only the owner sets routine access", errForbidden)
	}
	if b.BuiltinCheck != nil && tok.Kind != bearertoken.Owner {
		return nil, fmt.Errorf("%w: only the owner sets a built-in pre-run check", errForbidden)
	}
	if b.Access != nil && !b.Access.Valid() {
		return nil, fmt.Errorf("%w: routine access is full or read", orchestration.ErrInvalid)
	}

	deliver, err := s.routineDestinations(ctx, tok, b.Deliver)
	if err != nil {
		return nil, err
	}

	chat, err := chatOf(tok, val(b.ChatId))
	if err != nil {
		return nil, err
	}

	r, err := s.svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot: req.BotId, Name: req.Routine, Kind: routinestore.RoutineKind(b.Kind),
		Prompt: val(b.Prompt), Access: string(val(b.Access)),
		Script: val(b.Script), ScriptText: val(b.ScriptText), BuiltinCheck: val(b.BuiltinCheck),
		EveryMinutes: val(b.EveryMinutes), Cron: val(b.Cron),
		Timezone: val(b.Timezone), Triggers: fromRoutineEventTriggers(b.Triggers),
		TimeoutSeconds: val(b.TimeoutSeconds), Summary: val(b.Summary),
		ChatID: chat,
		// A run's result goes to the chat the Routine was made in unless the owner chose none.
		Announce: b.Announce == nil || *b.Announce,
		Deliver:  deliver,
	}, routinestore.RoutineAuthor{
		Bot: tok.Kind != bearertoken.Owner, FromRun: val(b.FromRoutine) != "" || tok.Routine != "",
	})
	if err != nil {
		return nil, err
	}

	shown, err := s.routine(ctx, r)
	if err != nil {
		return nil, err
	}

	return openapi.PutRoutine200JSONResponse(shown), nil
}

// routineDestinations reads the list of destinations a request sets: only the owner's token sets one, since setting
// it is his standing approval of what the Routine sends to exactly that list (issue #1890; OpenClaw takes delivery
// fields from the job's trusted creator, src/cron/delivery-defaults.ts L24-31). A Bot's, a coordinator's and a
// worker's are refused. Each names a Connection the owner has. nil keeps what the Routine has.
func (s *Server) routineDestinations(ctx context.Context, tok orchestration.Token, raw *[]string,
) (*routinestore.Destinations, error) {
	if raw == nil {
		return nil, nil //nolint:nilnil // No destination asked is an answer: the Routine keeps its own.
	}

	if tok.Kind != bearertoken.Owner {
		return nil, fmt.Errorf("%w: only the owner sets where a routine delivers", errForbidden)
	}

	list, err := routinestore.ParseDestinations(*raw...)
	if err != nil {
		return nil, err
	}

	for _, to := range list {
		if _, err := s.svc.ConnectionOf(ctx, to.Integration, to.Label); err != nil {
			return nil, err
		}
	}

	return &list, nil
}

func (s *Server) PatchRoutine(ctx context.Context, req openapi.PatchRoutineRequestObject,
) (openapi.PatchRoutineResponseObject, error) {
	r, err := s.svc.Routines().SetRoutineAccess(ctx, req.RoutineId, string(req.Body.Access))
	if err != nil {
		return nil, err
	}

	shown, err := s.routine(ctx, r)
	if err != nil {
		return nil, err
	}

	return openapi.PatchRoutine200JSONResponse(shown), nil
}

// UndoRoutine undoes a Bot's last change of a Routine.
func (s *Server) UndoRoutine(ctx context.Context, req openapi.UndoRoutineRequestObject,
) (openapi.UndoRoutineResponseObject, error) {
	if s.routines == nil {
		return nil, errNoRoutines
	}

	r, removed, err := s.routines.Undo(ctx, req.RoutineId)
	if err != nil {
		return nil, err
	}

	if removed {
		return openapi.UndoRoutine200JSONResponse{Removed: true}, nil
	}

	shown, err := s.routine(ctx, r)
	if err != nil {
		return nil, err
	}

	return openapi.UndoRoutine200JSONResponse{Routine: &shown}, nil
}

// LaunchRoutineScript gives the launcher of a script Routine's run what it
// runs and the run's key, once a run.
func (s *Server) LaunchRoutineScript(ctx context.Context, req openapi.LaunchRoutineScriptRequestObject,
) (openapi.LaunchRoutineScriptResponseObject, error) {
	// The launcher asks outside the box, with the coordinator's own token. A token of a box, a pi's or a
	// script's, is refused: a run's key would let it ask as that run (issue #260).
	if principal(ctx).Kind != bearertoken.Coordinator {
		return nil, fmt.Errorf("%w: only the launcher, with the coordinator's token, starts a routine's script",
			errForbidden)
	}

	launch, err := s.svc.Routines().ClaimRoutineScript(ctx, req.RoutineId, req.Body.Bot)
	if err != nil {
		return nil, err
	}

	// Who was given a run's key, and never the key.
	s.logger.InfoContext(ctx, "a routine's script was handed to its launcher",
		slog.String("event", "routines.launched"), slog.String("routine", req.RoutineId),
		slog.String("bot", req.Body.Bot), slog.String("token", principal(ctx).ID))

	return openapi.LaunchRoutineScript200JSONResponse{
		Script: launch.Script, ScriptText: launch.Text, TimeoutSeconds: int(launch.Timeout.Seconds()), Key: launch.Key,
		Resumed: &launch.Resumed,
	}, nil
}

// AttachRoutineFile keeps the file a script run's launcher found in the run's output directory once the script ended,
// or why it gives none, for the run's delivery (issue #1890, row 8). Only the launcher gives it, outside the box,
// with the coordinator's own token, as it starts the script (LaunchRoutineScript); the run is the one whose key it
// presents.
func (s *Server) AttachRoutineFile(ctx context.Context, req openapi.AttachRoutineFileRequestObject,
) (openapi.AttachRoutineFileResponseObject, error) {
	if principal(ctx).Kind != bearertoken.Coordinator {
		return nil, fmt.Errorf("%w: only the launcher, with the coordinator's token, gives a run's file",
			errForbidden)
	}

	if s.routines == nil {
		return nil, errNoRoutines
	}

	b := req.Body
	a := routines.Attachment{Dir: b.Dir, Name: val(b.Name), Size: val(b.Size), Refusal: val(b.Refusal)}

	if b.File != nil {
		a.Data, a.Size = *b.File, int64(len(*b.File))
	}

	switch {
	case a.Refusal == "" && (a.Name == "" || a.Data == nil):
		return nil, fmt.Errorf("%w: give the file with its name, or why there is none", orchestration.ErrInvalid)
	case len(a.Data) > routinestore.MaxAttachmentBytes:
		return nil, fmt.Errorf("%w: a run's file is at most %d MiB", orchestration.ErrInvalid,
			routinestore.MaxAttachmentBytes>>20)
	}

	if err := s.routines.Attach(ctx, req.RoutineId, b.Key, a); err != nil {
		return nil, err
	}

	// Which run was given a file, and how large, never the file.
	s.logger.InfoContext(ctx, "a routine's run was given its file", slog.String("event", "routines.attached"),
		slog.String("routine", req.RoutineId), slog.String("name", a.Name), slog.Int64("size", a.Size),
		slog.String("refusal", a.Refusal))

	return openapi.AttachRoutineFile204Response{}, nil
}

// DeleteRoutine removes a Routine and stops its live run.
func (s *Server) DeleteRoutine(ctx context.Context, req openapi.DeleteRoutineRequestObject,
) (openapi.DeleteRoutineResponseObject, error) {
	if s.routines == nil {
		return nil, errNoRoutines
	}

	if err := s.routines.Remove(ctx, req.RoutineId); err != nil {
		return nil, err
	}

	return openapi.DeleteRoutine204Response{}, nil
}

// PauseRoutine stops a Routine's schedule.
func (s *Server) PauseRoutine(ctx context.Context, req openapi.PauseRoutineRequestObject,
) (openapi.PauseRoutineResponseObject, error) {
	r, err := s.svc.Routines().PauseRoutine(ctx, req.RoutineId)
	if err != nil {
		return nil, err
	}

	shown, err := s.routine(ctx, r)
	if err != nil {
		return nil, err
	}

	return openapi.PauseRoutine200JSONResponse(shown), nil
}

// ResumeRoutine switches a paused Routine on again.
func (s *Server) ResumeRoutine(ctx context.Context, req openapi.ResumeRoutineRequestObject,
) (openapi.ResumeRoutineResponseObject, error) {
	r, err := s.svc.Routines().ResumeRoutine(ctx, req.RoutineId)
	if err != nil {
		return nil, err
	}

	shown, err := s.routine(ctx, r)
	if err != nil {
		return nil, err
	}

	return openapi.ResumeRoutine200JSONResponse(shown), nil
}

// ListRoutineRuns lists a Routine's runs, the newest first.
func (s *Server) ListRoutineRuns(ctx context.Context, req openapi.ListRoutineRunsRequestObject,
) (openapi.ListRoutineRunsResponseObject, error) {
	offset := val(req.Params.Offset)

	runs, total, err := s.svc.Routines().RoutineRunPage(ctx, req.RoutineId, val(req.Params.Limit), offset)
	if err != nil {
		return nil, err
	}

	out := openapi.ListRoutineRuns200JSONResponse{Data: make([]openapi.RoutineRun, 0, len(runs)), Total: total}
	for _, r := range runs {
		out.Data = append(out.Data, toRoutineRun(r))
	}

	if next := max(offset, 0) + len(runs); len(runs) > 0 && next < total {
		out.NextOffset = &next
	}

	return out, nil
}

// PreviewRoutineSchedule says a schedule in words with its next times.
func (s *Server) PreviewRoutineSchedule(_ context.Context, req openapi.PreviewRoutineScheduleRequestObject,
) (openapi.PreviewRoutineScheduleResponseObject, error) {
	p, err := s.svc.Routines().PreviewSchedule(val(req.Body.EveryMinutes), val(req.Body.Cron), val(req.Body.Timezone))
	if err != nil {
		return nil, err
	}

	return openapi.PreviewRoutineSchedule200JSONResponse{Schedule: p.Words, Next: p.Next}, nil
}

// RunRoutine runs a Routine now.
func (s *Server) RunRoutine(ctx context.Context, req openapi.RunRoutineRequestObject,
) (openapi.RunRoutineResponseObject, error) {
	tok := principal(ctx)
	if tok.Routine != "" {
		return nil, fmt.Errorf("%w: a routine's run starts no routines", errForbidden)
	}

	if tok.Kind == bearertoken.Bot {
		r, err := s.svc.Routines().GetRoutine(ctx, req.RoutineId)
		if err != nil {
			return nil, err
		}

		if err := botAllowed(tok, r.Bot); err != nil {
			return nil, err
		}
	}

	if s.routines == nil {
		return nil, errNoRoutines
	}

	run, err := s.routines.RunNow(ctx, req.RoutineId)
	if err != nil {
		return nil, err
	}

	return openapi.RunRoutine200JSONResponse(toRoutineRun(run)), nil
}

// RevokeRoutineGrant takes back an "always for this Routine".
func (s *Server) RevokeRoutineGrant(ctx context.Context, req openapi.RevokeRoutineGrantRequestObject,
) (openapi.RevokeRoutineGrantResponseObject, error) {
	if _, err := s.svc.Routines().GetRoutine(ctx, req.RoutineId); err != nil {
		return nil, err
	}

	err := s.svc.Routines().RevokeRoutineGrant(ctx, req.RoutineId, req.Integration, req.Label, req.Action)
	if err != nil && !errors.Is(err, orchestration.ErrNotFound) {
		return nil, err
	}

	// Taking back what is already gone is done.
	return openapi.RevokeRoutineGrant204Response{}, nil
}
