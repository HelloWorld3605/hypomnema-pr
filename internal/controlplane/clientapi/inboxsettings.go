package clientapi

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/inbox"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/shared/workspacefs"
)

const triageStateFile = "thu-ky/new-messages.json"

func inboxTriageSettingsOut(s inboxstore.TriageSettings) openapi.InboxTriageSettings {
	out := openapi.InboxTriageSettings{
		FirstLookBackMinutes: s.FirstLookBackMinutes,
		NoReply:              slices.Clone(s.NoReply),
		GmailQuery:           s.GmailQuery,
		ListHeaders:          slices.Clone(s.ListHeaders),
		PerSource:            s.PerSource,
		LarkChats:            s.LarkChats,
		LarkMessages:         s.LarkMessages,
		DropLarkApps:         s.DropLarkApps,
		LarkIdleStop:         s.LarkIdleStop,
		LarkSearchPages:      s.LarkSearchPages,
		ScanMessages:         s.ScanMessages,
		PrintBytes:           s.PrintBytes,
		PerRun:               s.PerRun,
		OwnerNames:           slices.Clone(s.OwnerNames),
		TriageDecisions:      s.TriageDecisions,
	}
	if !s.UpdatedAt.IsZero() {
		t := s.UpdatedAt.In(time.UTC)
		out.UpdatedAt = &t
	}

	return out
}

// GetInboxTriageSettings returns the owner's triage filter settings (issue #1814).
func (s *Server) GetInboxTriageSettings(ctx context.Context, _ openapi.GetInboxTriageSettingsRequestObject,
) (openapi.GetInboxTriageSettingsResponseObject, error) {
	settings, err := s.svc.Inbox().TriageSettings(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.GetInboxTriageSettings200JSONResponse(inboxTriageSettingsOut(settings)), nil
}

// SetInboxTriageSettings validates and saves the owner's triage filter settings (issue #1814).
func (s *Server) SetInboxTriageSettings(ctx context.Context, req openapi.SetInboxTriageSettingsRequestObject,
) (openapi.SetInboxTriageSettingsResponseObject, error) {
	b := req.Body

	saved, err := s.svc.Inbox().SetTriageSettings(ctx, inboxstore.TriageSettings{
		FirstLookBackMinutes: b.FirstLookBackMinutes,
		NoReply:              b.NoReply,
		GmailQuery:           b.GmailQuery,
		ListHeaders:          b.ListHeaders,
		PerSource:            b.PerSource,
		LarkChats:            b.LarkChats,
		LarkMessages:         b.LarkMessages,
		DropLarkApps:         b.DropLarkApps,
		LarkIdleStop:         b.LarkIdleStop,
		LarkSearchPages:      b.LarkSearchPages,
		ScanMessages:         b.ScanMessages,
		PrintBytes:           b.PrintBytes,
		PerRun:               b.PerRun,
		OwnerNames:           b.OwnerNames,
		TriageDecisions:      b.TriageDecisions,
	})
	if err != nil {
		return nil, err
	}

	return openapi.SetInboxTriageSettings200JSONResponse(inboxTriageSettingsOut(saved)), nil
}

// MigrateInboxTriageFilters migrates a Bot's thu-ky/filters.json and thu-ky/new-messages.json into the control plane
// database once (issue #1814).
func (s *Server) MigrateInboxTriageFilters(ctx context.Context, req openapi.MigrateInboxTriageFiltersRequestObject,
) (openapi.MigrateInboxTriageFiltersResponseObject, error) {
	if s.botFiles == nil {
		return nil, errNoWorkspaces
	}

	ref := val(req.Body.Bot)
	if ref == "" {
		ref = orchestration.DefaultBotID
	}

	bot, err := s.svc.GetBot(ctx, ref)
	if err != nil {
		return nil, err
	}

	current, err := s.svc.Inbox().TriageSettings(ctx)
	if err != nil {
		return nil, err
	}

	var (
		dropChats []string
		imported  = []string{}
		unknown   = []string{}
	)

	filtersRaw, foundFilters, err := s.readBotJSONFile(ctx, bot.ID, dropChatsFile)
	if err != nil {
		return nil, err
	}

	if foundFilters {
		var (
			merged inboxstore.TriageSettings
			imp    []string
			unk    []string
		)

		merged, dropChats, imp, unk, err = inbox.MigrateFiltersJSON(filtersRaw, current)
		if err != nil {
			return nil, fmt.Errorf("%w: %s of bot %s: %w", orchestration.ErrInvalid, dropChatsFile, bot.ID, err)
		}

		if len(imp) > 0 {
			current, err = s.svc.Inbox().SetTriageSettings(ctx, merged)
			if err != nil {
				return nil, err
			}

			imported = imp
		}

		if len(unk) > 0 {
			unknown = unk
		}
	}

	moved := inbox.Moved{}
	if len(dropChats) > 0 {
		if s.inboxChats == nil {
			return nil, errNoInboxChats
		}

		conns, err := s.chatSources(ctx)
		if err != nil {
			return nil, err
		}

		sources := make([]inbox.Source, 0, len(conns))
		for _, c := range conns {
			sources = append(sources, inbox.Source{Integration: c.Integration, Label: c.Label})
		}

		moved, err = s.inboxChats.MoveDropChats(ctx, sources, dropChats, s.svc.Inbox().AddChatRead)
		if err != nil {
			return nil, err
		}
	}

	stateImported := false

	stateRaw, foundState, err := s.readBotJSONFile(ctx, bot.ID, triageStateFile)
	if err != nil {
		return nil, err
	}

	if foundState {
		var st inboxstore.TriageState
		if err := json.Unmarshal(stateRaw, &st); err != nil {
			return nil, fmt.Errorf("%w: %s of bot %s: %w", orchestration.ErrInvalid, triageStateFile, bot.ID, err)
		}

		routines, err := s.svc.Routines().ListRoutines(ctx, routinestore.RoutineFilter{Bot: bot.ID})
		if err != nil {
			return nil, err
		}

		for _, r := range routines {
			if r.Name == "triage" {
				if err := s.svc.Inbox().SaveTriageState(ctx, r.ID, st); err != nil {
					return nil, err
				}

				stateImported = true

				break
			}
		}
	}

	refs := func(chats []inbox.MovedChat) []openapi.InboxChatRef {
		out := make([]openapi.InboxChatRef, 0, len(chats))
		for _, c := range chats {
			out = append(out, openapi.InboxChatRef{Integration: c.Integration, Label: c.Label, Chat: c.Chat})
		}

		return out
	}
	list := func(in []string) []string {
		if len(in) == 0 {
			return []string{}
		}

		return slices.Clone(in)
	}

	return openapi.MigrateInboxTriageFilters200JSONResponse{
		Settings:      inboxTriageSettingsOut(current),
		Imported:      list(imported),
		UnknownKeys:   list(unknown),
		StateImported: stateImported,
		DropChats: openapi.InboxChatMoved{
			Moved: refs(moved.Moved), Kept: refs(moved.Kept), Unknown: list(moved.Unknown),
			Left: list(moved.Left), Defaults: list(moved.Defaults), NotRead: list(moved.NotRead),
		},
	}, nil
}

func (s *Server) readBotJSONFile(ctx context.Context, bot, path string) ([]byte, bool, error) {
	res, err := s.botFiles.Ask(ctx, bot, workspacefs.Request{Op: workspacefs.OpRead, Path: path})
	if err != nil {
		return nil, false, err
	}

	if res.Error != nil {
		if res.Error.Code == workspacefs.CodeNotFound {
			return nil, false, nil
		}

		return nil, false, fmt.Errorf("reading %s of bot %s: %w", path, bot, res.Error)
	}

	if res.File == nil || res.File.Binary || res.File.Truncated {
		return nil, false, fmt.Errorf("%w: %s of bot %s is not a JSON file", orchestration.ErrInvalid, path, bot)
	}

	return []byte(res.File.Content), true, nil
}
