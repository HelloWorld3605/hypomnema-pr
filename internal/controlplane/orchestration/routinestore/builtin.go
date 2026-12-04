package routinestore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/storeutil"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// BuiltinSyncAction describes what SyncBuiltinRoutine did for one built-in Routine (issue #1814).
type BuiltinSyncAction string

// Outcomes of SyncBuiltinRoutine.
const (
	BuiltinCreated        BuiltinSyncAction = "created"
	BuiltinAdopted        BuiltinSyncAction = "adopted"
	BuiltinUpdated        BuiltinSyncAction = "updated"
	BuiltinUnchanged      BuiltinSyncAction = "unchanged"
	BuiltinKeptOwnerEdit  BuiltinSyncAction = "kept_owner_edit"
	BuiltinSkippedDeleted BuiltinSyncAction = "skipped_deleted"
)

// BuiltinRoutineSpec defines a release-shipped Routine that the control plane provisions and keeps up to date on
// startup while preserving owner edits and respecting deletion via builtin_routine_receipts (issue #1814; OpenClaw
// docs/gateway/heartbeat.md:55-58).
type BuiltinRoutineSpec struct {
	Key          string
	Spec         RoutineSpec
	InitialState RoutineState
	PausedReason string
}

// BuiltinSyncResult reports the outcome of syncing one built-in Routine.
type BuiltinSyncResult struct {
	Action  BuiltinSyncAction
	Routine Routine
}

// PromptHash returns the hex SHA-256 of a Routine prompt after TrimSpace (matching checkRoutine's normalization).
func PromptHash(prompt string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(prompt)))

	return hex.EncodeToString(sum[:])
}

// SyncBuiltinRoutine reconciles one release-shipped Routine for its Bot:
//   - Existing Routine with matching builtin_key: updates only prompt and builtin_prompt_hash when the release
//     prompt changed and the owner has not hand-edited the prompt; preserves all owner settings.
//   - Missing Routine with an existing receipt in builtin_routine_receipts: does not recreate (owner deleted it).
//   - Existing Routine with matching (bot_id, name) and empty builtin_key (no receipt): adopts it by attaching
//     builtin_key, migrating script to builtin_check when specified, updating prompt, and preserving schedule,
//     state, chat_id, announce, summary, next_run_at, and run history.
//   - Fresh install (no Routine and no receipt): creates the Routine with InitialState and writes its receipt.
func (s *Store) SyncBuiltinRoutine(ctx context.Context, b BuiltinRoutineSpec) (BuiltinSyncResult, error) {
	key := strings.TrimSpace(b.Key)
	if key == "" {
		return BuiltinSyncResult{}, fmt.Errorf("%w: builtin_key is required", storeerr.ErrInvalid)
	}

	spec, sched, err := checkRoutine(b.Spec)
	if err != nil {
		return BuiltinSyncResult{}, err
	}

	if spec.Access == "" {
		spec.Access = AccessFull
	}

	initialState := b.InitialState
	if initialState == "" {
		initialState = RoutineOn
	}

	if initialState != RoutineOn && initialState != RoutinePaused {
		return BuiltinSyncResult{}, fmt.Errorf("%w: initial state must be on or paused", storeerr.ErrInvalid)
	}

	wantHash := PromptHash(spec.Prompt)

	var (
		id     string
		action BuiltinSyncAction
	)

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if _, err := q.GetBot(ctx, spec.Bot); err != nil {
			return storeutil.NotFound(err, "bot", spec.Bot)
		}

		// 1. Existing built-in Routine matched by (bot_id, builtin_key).
		row, err := q.GetRoutineByBuiltinKey(ctx, store.GetRoutineByBuiltinKeyParams{
			Bot: spec.Bot, BuiltinKey: nullString(key),
		})
		if err == nil {
			id = row.ID

			if row.BuiltinPromptHash == wantHash {
				action = BuiltinUnchanged

				return nil
			}

			if PromptHash(row.Prompt) != row.BuiltinPromptHash {
				action = BuiltinKeptOwnerEdit

				return nil
			}

			rev := row.Revision
			if row.Prompt != spec.Prompt {
				rev++

				if err := q.DeleteStaleRoutineGrants(ctx, store.DeleteStaleRoutineGrantsParams{
					RoutineID: row.ID, Revision: rev,
				}); err != nil {
					return fmt.Errorf("ending the grants of routine %s: %w", row.ID, err)
				}
			}

			if err := q.UpdateBuiltinRoutinePrompt(ctx, store.UpdateBuiltinRoutinePromptParams{
				ID: row.ID, Prompt: spec.Prompt, BuiltinPromptHash: wantHash, Revision: rev, Now: now,
			}); err != nil {
				return err
			}

			if err := q.UpsertBuiltinRoutineReceipt(ctx, store.UpsertBuiltinRoutineReceiptParams{
				Bot: spec.Bot, BuiltinKey: key, AppliedHash: wantHash, AppliedAt: now,
			}); err != nil {
				return err
			}

			action = BuiltinUpdated

			return nil
		}

		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("reading builtin routine %s of bot %s: %w", key, spec.Bot, err)
		}

		// 2. Deleted by the owner: receipt exists, so do not recreate.
		if _, err := q.GetBuiltinRoutineReceipt(ctx, store.GetBuiltinRoutineReceiptParams{
			Bot: spec.Bot, BuiltinKey: key,
		}); err == nil {
			action = BuiltinSkippedDeleted

			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("reading builtin routine receipt %s of bot %s: %w", key, spec.Bot, err)
		}

		// 3. Adopt an existing setup.sh Routine matched by (bot_id, name) with empty builtin_key.
		existing, err := q.GetRoutineByName(ctx, store.GetRoutineByNameParams{Bot: spec.Bot, Name: spec.Name})
		if err == nil {
			if existing.BuiltinKey.Valid {
				return fmt.Errorf("%w: routine %s of bot %s already belongs to builtin %s",
					storeerr.ErrConflict, spec.Name, spec.Bot, existing.BuiltinKey.String)
			}

			id = existing.ID

			script, scriptText, builtinCheck := existing.Script, existing.ScriptText, existing.BuiltinCheck
			timeoutSeconds := existing.TimeoutSeconds

			if spec.BuiltinCheck != "" {
				script, scriptText, builtinCheck = "", "", spec.BuiltinCheck
				if timeoutSeconds <= 0 {
					timeoutSeconds = int64(spec.TimeoutSeconds)
				}
			}

			rev := existing.Revision
			if existing.Prompt != spec.Prompt || existing.Script != script ||
				existing.ScriptText != scriptText || existing.BuiltinCheck != builtinCheck {
				rev++

				if err := q.DeleteStaleRoutineGrants(ctx, store.DeleteStaleRoutineGrantsParams{
					RoutineID: existing.ID, Revision: rev,
				}); err != nil {
					return fmt.Errorf("ending the grants of routine %s: %w", existing.ID, err)
				}
			}

			if err := q.AdoptBuiltinRoutine(ctx, store.AdoptBuiltinRoutineParams{
				ID: existing.ID, Prompt: spec.Prompt, Script: script, ScriptText: scriptText,
				BuiltinCheck: builtinCheck, TimeoutSeconds: timeoutSeconds, BuiltinKey: nullString(key),
				BuiltinPromptHash: wantHash, Revision: rev, Now: now,
			}); err != nil {
				return err
			}

			if err := q.UpsertBuiltinRoutineReceipt(ctx, store.UpsertBuiltinRoutineReceiptParams{
				Bot: spec.Bot, BuiltinKey: key, AppliedHash: wantHash, AppliedAt: now,
			}); err != nil {
				return err
			}

			action = BuiltinAdopted

			return nil
		}

		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("reading routine %s of bot %s: %w", spec.Name, spec.Bot, err)
		}

		// 4. Fresh install: create the built-in Routine and record its receipt.
		id = s.newID("rtn")

		var anchor, nextRunAt sql.NullInt64
		if sched.cron == nil {
			sched.anchor = storeutil.Millis(now).Add(sched.every)
			anchor = nullTime(sched.anchor)
		}

		if initialState == RoutineOn {
			nextRunAt = nullTime(sched.next(storeutil.Millis(now)))
		}

		pausedReason := ""
		if initialState == RoutinePaused {
			pausedReason = strings.TrimSpace(b.PausedReason)
		}

		if err := q.InsertBuiltinRoutine(ctx, store.InsertBuiltinRoutineParams{
			ID: id, Bot: spec.Bot, Name: spec.Name, Kind: string(spec.Kind), Prompt: spec.Prompt,
			Script: spec.Script, ScriptText: spec.ScriptText, BuiltinCheck: spec.BuiltinCheck,
			BuiltinKey: nullString(key), BuiltinPromptHash: wantHash, EveryMinutes: nullInt(spec.EveryMinutes),
			AnchorAt: anchor, Cron: nullString(spec.Cron), Timezone: nullString(spec.Timezone),
			TimeoutSeconds: int64(spec.TimeoutSeconds), State: string(initialState), PausedReason: pausedReason,
			Summary: spec.Summary, ChatID: nullString(spec.ChatID), Announce: boolInt(spec.Announce),
			NextRunAt: nextRunAt, CreatedBy: "system", Now: now, Access: spec.Access,
		}); err != nil {
			return err
		}

		if err := q.UpsertBuiltinRoutineReceipt(ctx, store.UpsertBuiltinRoutineReceiptParams{
			Bot: spec.Bot, BuiltinKey: key, AppliedHash: wantHash, AppliedAt: now,
		}); err != nil {
			return err
		}

		action = BuiltinCreated

		return nil
	})
	if err != nil {
		return BuiltinSyncResult{}, fmt.Errorf("syncing builtin routine %s of bot %s: %w", key, spec.Bot, err)
	}

	if id == "" {
		return BuiltinSyncResult{Action: action}, nil
	}

	r, err := s.GetRoutine(ctx, id)
	if err != nil {
		return BuiltinSyncResult{}, err
	}

	return BuiltinSyncResult{Action: action, Routine: r}, nil
}
