package clientapi

import (
	"context"
	"errors"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinatorsync"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// The fleet's agent CLIs on the Machines page (issue #919): the switch, each CLI's choice, latest release and the
// version nodes are told. Only the owner sees and changes them, as the machine providers.

// AgentCLIs is the fleet's agent CLIs and what the owner sets of them (internal/controlplane/agentclis).
type AgentCLIs interface {
	Fleet(ctx context.Context) (agentclis.Fleet, error)
	SetOn(ctx context.Context, on bool) error
	Choose(ctx context.Context, name, version string) error
	Retry(ctx context.Context, name string) error
}

// CoordinatorSync reports the control plane host's coordinator files and pi installation status (issue #1813).
type CoordinatorSync interface {
	Status(ctx context.Context) *coordinatorsync.Status
}

// WithAgentCLIs gives the API the fleet's agent CLIs.
func (s *Server) WithAgentCLIs(clis AgentCLIs) *Server {
	s.agentCLIs = clis

	return s
}

// WithCoordinatorSync gives the API the control plane host's coordinator sync status.
func (s *Server) WithCoordinatorSync(cs CoordinatorSync) *Server {
	s.coordSync = cs

	return s
}

var errNoAgentCLIs = fmt.Errorf("%w: this control plane keeps no agent CLIs", orchestration.ErrUnavailable)

// GetAgentCLIs answers the fleet's agent CLIs.
func (s *Server) GetAgentCLIs(ctx context.Context, _ openapi.GetAgentCLIsRequestObject,
) (openapi.GetAgentCLIsResponseObject, error) {
	out, err := s.agentCLIFleet(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.GetAgentCLIs200JSONResponse(out), nil
}

// SetAgentCLIUpdates turns the fleet's updates on or off.
func (s *Server) SetAgentCLIUpdates(ctx context.Context, req openapi.SetAgentCLIUpdatesRequestObject,
) (openapi.SetAgentCLIUpdatesResponseObject, error) {
	if s.agentCLIs == nil {
		return nil, errNoAgentCLIs
	}

	if err := s.agentCLIs.SetOn(ctx, req.Body.On); err != nil {
		return nil, err
	}

	out, err := s.agentCLIFleet(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.SetAgentCLIUpdates200JSONResponse(out), nil
}

// ChooseAgentCLI fixes a CLI's version or follows its latest again.
func (s *Server) ChooseAgentCLI(ctx context.Context, req openapi.ChooseAgentCLIRequestObject,
) (openapi.ChooseAgentCLIResponseObject, error) {
	if s.agentCLIs == nil {
		return nil, errNoAgentCLIs
	}

	if err := s.agentCLIs.Choose(ctx, req.Name, req.Body.Version); err != nil {
		return nil, agentCLIError(err)
	}

	out, err := s.agentCLIFleet(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.ChooseAgentCLI200JSONResponse(out), nil
}

// RetryAgentCLI asks every node to try a CLI's release again.
func (s *Server) RetryAgentCLI(ctx context.Context, req openapi.RetryAgentCLIRequestObject,
) (openapi.RetryAgentCLIResponseObject, error) {
	if s.agentCLIs == nil {
		return nil, errNoAgentCLIs
	}

	if err := s.agentCLIs.Retry(ctx, req.Name); err != nil {
		return nil, agentCLIError(err)
	}

	out, err := s.agentCLIFleet(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.RetryAgentCLI200JSONResponse(out), nil
}

func agentCLIError(err error) error {
	switch {
	case errors.Is(err, agentclis.ErrInvalid):
		return fmt.Errorf("%w: %w", orchestration.ErrInvalid, err)
	case errors.Is(err, agentclis.ErrNotFound):
		return fmt.Errorf("%w: %w", orchestration.ErrNotFound, err)
	default:
		return err
	}
}

func (s *Server) agentCLIFleet(ctx context.Context) (openapi.AgentCLIs, error) {
	if s.agentCLIs == nil {
		return openapi.AgentCLIs{}, errNoAgentCLIs
	}

	f, err := s.agentCLIs.Fleet(ctx)
	if err != nil {
		return openapi.AgentCLIs{}, err
	}

	out := openapi.AgentCLIs{On: f.On, Clis: make([]openapi.AgentCLI, 0, len(f.CLIs))}

	for _, c := range f.CLIs {
		downloads := make([]openapi.AgentCLIDownload, 0, len(c.Downloads))
		for _, system := range c.Systems() {
			downloads = append(downloads, openapi.AgentCLIDownload{System: system, Bytes: c.Downloads[system]})
		}

		passed := c.Passed
		if passed == nil {
			passed = []string{}
		}

		out.Clis = append(out.Clis, openapi.AgentCLI{
			Name: openapi.AgentCLIName(c.Name), Fixed: ptr(c.Fixed), Retry: c.Retry, Latest: ptr(c.Latest),
			LookedAt: timePtr(c.LookedAt), LookupError: ptr(c.LookupError), Target: ptr(c.Target),
			Downloads: downloads, Passed: passed,
		})
	}

	if s.coordSync != nil {
		if st := s.coordSync.Status(ctx); st != nil {
			outOfDate := st.OutOfDateFiles
			if outOfDate == nil {
				outOfDate = []string{}
			}

			var tries *int
			if st.PiTries > 0 {
				t := st.PiTries
				tries = &t
			}

			out.Coordinator = &openapi.CoordinatorSyncStatus{
				PiInstalled:    ptr(st.PiInstalled),
				PiWanted:       ptr(st.PiWanted),
				PiError:        ptr(st.PiError),
				PiTries:        tries,
				PiRetryAt:      timePtr(st.PiRetryAt),
				OutOfDateFiles: outOfDate,
				FixCommand:     ptr(st.FixCommand),
			}
		}
	}

	return out, nil
}
