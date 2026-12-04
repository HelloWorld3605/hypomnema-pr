package clientapi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Look around (issue #1811): a Bot's setting, its next look and its last looks, and a look by hand.

// LookAround is the runner of the Bots' looks (lookaround.Runner).
type LookAround interface {
	LookNow(ctx context.Context, bot string) (orchestration.LookRun, error)
	NextLook(ctx context.Context, bot string) (time.Time, error)
	// Zone is the zone of a setting that names none.
	Zone() *time.Location
}

// WithLookAround gives the API the runner of the Bots' looks.
func (s *Server) WithLookAround(l LookAround) *Server {
	s.lookAround = l

	return s
}

// lookRunsShown is how many of its last looks a Bot's Look around shows.
const lookRunsShown = 10

// GetBotLookAround returns a Bot's setting, its next look and its last looks.
func (s *Server) GetBotLookAround(ctx context.Context, req openapi.GetBotLookAroundRequestObject,
) (openapi.GetBotLookAroundResponseObject, error) {
	out, err := s.lookAroundOf(ctx, req.BotId)
	if err != nil {
		return nil, err
	}

	return openapi.GetBotLookAround200JSONResponse(out), nil
}

// SetBotLookAround changes what the body names of a Bot's setting; only the owner (policy.go).
func (s *Server) SetBotLookAround(ctx context.Context, req openapi.SetBotLookAroundRequestObject,
) (openapi.SetBotLookAroundResponseObject, error) {
	c := orchestration.LookAroundChange{On: req.Body.On, Focus: req.Body.Focus, Zone: req.Body.Zone}

	if e := req.Body.Every; e != nil {
		every, err := lookEveryHours(string(*e))
		if err != nil {
			return nil, err
		}

		c.Every = &every
	}

	if _, err := s.svc.SetLookAround(ctx, req.BotId, c); err != nil {
		return nil, err
	}

	out, err := s.lookAroundOf(ctx, req.BotId)
	if err != nil {
		return nil, err
	}

	return openapi.SetBotLookAround200JSONResponse(out), nil
}

// StartBotLook looks around now, whether the Bot's look is on or not; only the owner (policy.go).
func (s *Server) StartBotLook(ctx context.Context, req openapi.StartBotLookRequestObject,
) (openapi.StartBotLookResponseObject, error) {
	if s.lookAround == nil {
		return nil, fmt.Errorf("%w: this control plane runs no looks", orchestration.ErrUnavailable)
	}

	if _, err := s.svc.GetBot(ctx, req.BotId); err != nil {
		return nil, err
	}

	run, err := s.lookAround.LookNow(ctx, req.BotId)
	if err != nil {
		return nil, err
	}

	return openapi.StartBotLook202JSONResponse(toLookRun(run)), nil
}

func lookEveryHours(every string) (int, error) {
	switch every {
	case string(openapi.LookEvery4h):
		return orchestration.LookEvery4h, nil
	case string(openapi.LookEvery2h):
		return orchestration.LookEvery2h, nil
	default:
		return 0, fmt.Errorf("%w: a look around is every 4h or 2h, not %q", orchestration.ErrInvalid, every)
	}
}

func (s *Server) lookAroundOf(ctx context.Context, bot string) (openapi.LookAround, error) {
	l, err := s.svc.LookAround(ctx, bot)
	if err != nil {
		return openapi.LookAround{}, err
	}

	runs, err := s.svc.LookRuns(ctx, bot, lookRunsShown)
	if err != nil {
		return openapi.LookAround{}, err
	}

	every := openapi.LookEvery4h
	if l.Every == orchestration.LookEvery2h {
		every = openapi.LookEvery2h
	}

	out := openapi.LookAround{
		BotId: l.Bot, On: l.On, Every: every, Focus: l.Focus, Zone: l.Zone, Stored: l.Stored,
		StoppedReason: opt(l.StoppedReason), Looks: make([]openapi.LookRun, 0, len(runs)),
	}

	if !l.Since.IsZero() {
		out.Since = new(l.Since)
	}

	for _, r := range runs {
		out.Looks = append(out.Looks, toLookRun(r))
	}

	if s.lookAround == nil {
		return out, nil
	}

	if zone, err := orchestration.LookZone(l.Zone, s.lookAround.Zone()); err == nil {
		out.ZoneUsed = new(zone.String())
	}

	next, err := s.lookAround.NextLook(ctx, bot)
	if err != nil && !errors.Is(err, orchestration.ErrNotFound) {
		return openapi.LookAround{}, err
	}

	if !next.IsZero() {
		out.NextLookAt = new(next.UTC())
	}

	return out, nil
}

func toLookRun(r orchestration.LookRun) openapi.LookRun {
	out := openapi.LookRun{
		Id: r.ID, BotId: r.Bot, StartedBy: openapi.LookRunStartedBy(r.StartedBy), State: openapi.LookRunState(r.State),
		Facts: r.Facts, Suggested: r.Suggested, Model: opt(r.Model), Error: opt(r.Error), StartedAt: r.StartedAt,
	}

	if r.Interrupted {
		out.Interrupted = new(true)
	}

	for _, t := range []struct {
		at  time.Time
		set **time.Time
	}{{r.Slot, &out.Slot}, {r.HeldUntil, &out.HeldUntil}, {r.EndedAt, &out.EndedAt}} {
		if !t.at.IsZero() {
			*t.set = new(t.at)
		}
	}

	return out
}
