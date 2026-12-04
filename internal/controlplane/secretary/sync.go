package secretary

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/shared/workspacefs"
)

const triageStateFile = "thu-ky/new-messages.json"

// BotFiles reads files from a Bot's directory (implemented by controlplane's botFiles helper).
type BotFiles interface {
	Ask(ctx context.Context, bot string, req workspacefs.Request) (workspacefs.Result, error)
}

// DefaultSpecs returns the release-shipped secretary Routine specs for botID.
func DefaultSpecs(botID string) []routinestore.BuiltinRoutineSpec {
	return []routinestore.BuiltinRoutineSpec{
		{
			Key: BuiltinKeyTriage,
			Spec: routinestore.RoutineSpec{
				Bot:            botID,
				Name:           "triage",
				Kind:           routinestore.RoutinePrompt,
				Access:         routinestore.AccessRead,
				Prompt:         triagePrompt,
				BuiltinCheck:   routinestore.BuiltinCheckInboxTriage,
				EveryMinutes:   15,
				TimeoutSeconds: 300,
				Summary:        "Turn the owner's new messages and meetings into Inbox items, with drafts",
				Announce:       false,
			},
			InitialState: routinestore.RoutineOn,
		},
		{
			Key: BuiltinKeyBrief,
			Spec: routinestore.RoutineSpec{
				Bot:      botID,
				Name:     "brief",
				Kind:     routinestore.RoutinePrompt,
				Access:   routinestore.AccessFull,
				Prompt:   briefPrompt,
				Cron:     "0 8,17 * * *",
				Timezone: "Asia/Ho_Chi_Minh",
				Summary:  "The owner's brief from his Inbox, on Lark",
				Announce: true,
			},
			InitialState: routinestore.RoutinePaused,
			PausedReason: "set a chat for the brief",
		},
	}
}

// Sync reconciles the embedded secretary Routines (triage and brief) on the default main Bot at control-plane
// startup (issue #1814):
//   - Fresh install: provisions triage (on, read-only, inbox_triage pre-check) and brief (paused until chat_id is set).
//   - Existing setup.sh Routines: adopts them, migrates triage from new-messages.mjs to inbox_triage, preserves owner
//     settings, and best-effort imports thu-ky/new-messages.json into inbox_triage_state when DB state is empty.
//   - Release upgrade: updates the prompt only when the owner has not hand-edited it; logs a warning if hand-edited.
//   - Owner deleted: respects builtin_routine_receipts and never recreates.
func Sync(ctx context.Context, svc *orchestration.Service, botFiles BotFiles, logger *slog.Logger,
) ([]routinestore.BuiltinSyncResult, error) {
	return syncSpecs(ctx, svc, botFiles, logger, DefaultSpecs(orchestration.DefaultBotID))
}

func syncSpecs(ctx context.Context, svc *orchestration.Service, botFiles BotFiles, logger *slog.Logger,
	specs []routinestore.BuiltinRoutineSpec,
) ([]routinestore.BuiltinSyncResult, error) {
	if logger == nil {
		logger = slog.Default()
	}

	results := make([]routinestore.BuiltinSyncResult, 0, len(specs))

	for _, spec := range specs {
		res, err := svc.Routines().SyncBuiltinRoutine(ctx, spec)
		if err != nil {
			return results, fmt.Errorf("syncing %s: %w", spec.Key, err)
		}

		results = append(results, res)

		switch res.Action {
		case routinestore.BuiltinCreated, routinestore.BuiltinAdopted, routinestore.BuiltinUpdated:
			logger.InfoContext(ctx, "builtin secretary routine synced",
				slog.String("event", "secretary.routine_synced"),
				slog.String("builtin_key", spec.Key),
				slog.String("routine_id", res.Routine.ID),
				slog.String("action", string(res.Action)))
		case routinestore.BuiltinKeptOwnerEdit:
			logger.WarnContext(ctx, "builtin secretary routine prompt was edited by owner; keeping owner edit",
				slog.String("event", "secretary.routine_prompt_kept"),
				slog.String("builtin_key", spec.Key),
				slog.String("routine_id", res.Routine.ID))
		case routinestore.BuiltinUnchanged, routinestore.BuiltinSkippedDeleted:
			logger.DebugContext(ctx, "builtin secretary routine unchanged",
				slog.String("event", "secretary.routine_skipped"),
				slog.String("builtin_key", spec.Key),
				slog.String("action", string(res.Action)))
		}

		if spec.Key == BuiltinKeyTriage && res.Action == routinestore.BuiltinAdopted && botFiles != nil {
			importLegacyTriageState(ctx, svc, botFiles, logger, res.Routine)
		}
	}

	return results, nil
}

// importLegacyTriageState best-effort copies thu-ky/new-messages.json into inbox_triage_state when adopting an
// existing triage Routine whose DB state is still empty, so upgrading loses zero marks or carry.
func importLegacyTriageState(ctx context.Context, svc *orchestration.Service, botFiles BotFiles, logger *slog.Logger,
	r routinestore.Routine,
) {
	current, err := svc.Inbox().TriageState(ctx, r.ID)
	if err != nil {
		logger.WarnContext(ctx, "reading inbox triage state before legacy import failed",
			slog.String("event", "secretary.triage_state_read_failed"),
			slog.String("routine_id", r.ID), slog.String("error", err.Error()))

		return
	}

	if !current.UpdatedAt.IsZero() || len(current.Sources) > 0 || len(current.Carry) > 0 || current.Woke != "" {
		return
	}

	resp, err := botFiles.Ask(ctx, r.Bot, workspacefs.Request{Op: workspacefs.OpRead, Path: triageStateFile})
	if err != nil {
		logger.WarnContext(ctx, "reading legacy triage state file failed",
			slog.String("event", "secretary.triage_state_import_failed"),
			slog.String("bot_id", r.Bot), slog.String("path", triageStateFile), slog.String("error", err.Error()))

		return
	}

	if resp.Error != nil {
		if resp.Error.Code == workspacefs.CodeNotFound {
			return
		}

		logger.WarnContext(ctx, "reading legacy triage state file returned error",
			slog.String("event", "secretary.triage_state_import_failed"),
			slog.String("bot_id", r.Bot), slog.String("path", triageStateFile),
			slog.String("error", resp.Error.Error()))

		return
	}

	if resp.File == nil || resp.File.Binary || resp.File.Truncated {
		logger.WarnContext(ctx, "legacy triage state file is not a readable JSON file",
			slog.String("event", "secretary.triage_state_import_failed"),
			slog.String("bot_id", r.Bot), slog.String("path", triageStateFile))

		return
	}

	var st inboxstore.TriageState
	if err := json.Unmarshal([]byte(resp.File.Content), &st); err != nil {
		logger.WarnContext(ctx, "decoding legacy triage state file failed",
			slog.String("event", "secretary.triage_state_import_failed"),
			slog.String("bot_id", r.Bot), slog.String("path", triageStateFile), slog.String("error", err.Error()))

		return
	}

	if err := svc.Inbox().SaveTriageState(ctx, r.ID, st); err != nil {
		logger.WarnContext(ctx, "saving imported legacy triage state failed",
			slog.String("event", "secretary.triage_state_import_failed"),
			slog.String("routine_id", r.ID), slog.String("error", err.Error()))

		return
	}

	logger.InfoContext(ctx, "imported legacy triage state on routine adoption",
		slog.String("event", "secretary.triage_state_imported"),
		slog.String("routine_id", r.ID), slog.Int("sources", len(st.Sources)), slog.Int("carry", len(st.Carry)))
}
