-- name: InsertRoutine :exec
INSERT INTO routines (id, bot_id, name, kind, prompt, script, script_text, builtin_check, every_minutes, anchor_at,
                      cron, timezone, timeout_seconds, state, summary, chat_id, announce, next_run_at, created_by,
                      undo, created_at, updated_at, access, deliver, deliver_revision)
VALUES (@id, @bot, @name, @kind, @prompt, @script, @script_text, @builtin_check, @every_minutes, @anchor_at, @cron,
        @timezone, @timeout_seconds, 'on', @summary, @chat_id, @announce, @next_run_at, @created_by, @undo, @now,
        @now, @access, @deliver, 1);

-- name: UpdateRoutine :exec
-- What a Routine runs, when, and where its result goes; its state and its count of failures stay.
UPDATE routines
SET kind = @kind, prompt = @prompt, script = @script, script_text = @script_text, builtin_check = @builtin_check,
    every_minutes = @every_minutes, anchor_at = @anchor_at, cron = @cron, timezone = @timezone,
    timeout_seconds = @timeout_seconds, revision = @revision, summary = @summary, chat_id = @chat_id,
    announce = @announce, next_run_at = @next_run_at, undo = @undo, updated_at = @now, access = @access,
    deliver = @deliver, deliver_revision = @deliver_revision
WHERE id = @id;

-- name: SetRoutineAccess :exec
UPDATE routines SET access = @access, undo = NULL, updated_at = @now WHERE id = @id;

-- name: GetRoutine :one
SELECT * FROM routines WHERE id = @id;

-- name: GetRoutineByName :one
SELECT * FROM routines WHERE bot_id = @bot AND name = @name;

-- name: GetRoutineByBuiltinKey :one
SELECT * FROM routines WHERE bot_id = @bot AND builtin_key = @builtin_key;

-- name: InsertBuiltinRoutine :exec
INSERT INTO routines (id, bot_id, name, kind, prompt, script, script_text, builtin_check, builtin_key,
                      builtin_prompt_hash, every_minutes, anchor_at, cron, timezone, timeout_seconds, state,
                      paused_reason, summary, chat_id, announce, next_run_at, created_by, undo, created_at,
                      updated_at, access)
VALUES (@id, @bot, @name, @kind, @prompt, @script, @script_text, @builtin_check, @builtin_key,
        @builtin_prompt_hash, @every_minutes, @anchor_at, @cron, @timezone, @timeout_seconds, @state,
        @paused_reason, @summary, @chat_id, @announce, @next_run_at, @created_by, NULL, @now, @now, @access);

-- name: AdoptBuiltinRoutine :exec
UPDATE routines
SET prompt = @prompt, script = @script, script_text = @script_text, builtin_check = @builtin_check,
    timeout_seconds = @timeout_seconds, builtin_key = @builtin_key, builtin_prompt_hash = @builtin_prompt_hash,
    revision = @revision, undo = NULL, updated_at = @now
WHERE id = @id;

-- name: UpdateBuiltinRoutinePrompt :exec
UPDATE routines
SET prompt = @prompt, builtin_prompt_hash = @builtin_prompt_hash, revision = @revision, undo = NULL,
    updated_at = @now
WHERE id = @id;

-- name: GetBuiltinRoutineReceipt :one
SELECT * FROM builtin_routine_receipts WHERE bot_id = @bot AND builtin_key = @builtin_key;

-- name: UpsertBuiltinRoutineReceipt :exec
INSERT INTO builtin_routine_receipts (bot_id, builtin_key, applied_hash, applied_at)
VALUES (@bot, @builtin_key, @applied_hash, @applied_at)
ON CONFLICT (bot_id, builtin_key) DO UPDATE SET applied_hash = excluded.applied_hash,
    applied_at = excluded.applied_at;

-- name: ListRoutines :many
-- Empty filters match everything. The oldest first.
SELECT * FROM routines
WHERE (CAST(@bot AS TEXT) = '' OR bot_id = @bot)
  AND (CAST(@chat_id AS TEXT) = '' OR chat_id = @chat_id)
ORDER BY created_at, id;

-- name: CountRoutinesOfBot :one
SELECT count(*) FROM routines WHERE bot_id = @bot;

-- name: DeleteRoutine :exec
DELETE FROM routines WHERE id = @id;

-- name: DueRoutines :many
-- The Routines that are on and whose time has come, the longest overdue first.
SELECT * FROM routines WHERE state = 'on' AND next_run_at IS NOT NULL AND next_run_at <= @now
ORDER BY next_run_at, id;

-- name: SwitchRoutine :exec
-- The owner pauses a Routine or switches it on again; switching on forgets its failures.
UPDATE routines SET state = @state, paused_reason = @paused_reason, next_run_at = @next_run_at, failures = @failures,
    alerted_at = @alerted_at, undo = NULL, updated_at = @now
WHERE id = @id;

-- name: SettleRoutine :exec
-- What a run's end means for its Routine. It is not a change of the Routine: updated_at stays.
UPDATE routines SET state = @state, paused_reason = @paused_reason, next_run_at = @next_run_at, failures = @failures,
    alerted_at = @alerted_at, resume_run_id = @resume_run_id
WHERE id = @id;

-- name: SetRoutineNextRun :exec
UPDATE routines SET next_run_at = @next_run_at WHERE id = @id;

-- name: SkipRoutineTime :exec
-- A due time that passed while a run was live.
UPDATE routines SET next_run_at = @next_run_at, skipped = skipped + 1, last_skipped_at = @skipped_at WHERE id = @id;

-- name: DeleteStaleRoutineGrants :exec
-- An "always for this Routine" ends when what the Routine runs, or when, changed.
DELETE FROM routine_grants WHERE routine_id = @routine_id AND revision <> @revision;

-- name: InsertRoutinePrompt :exec
-- A prompt run's chat opens with the prompt as a wake-up of the control plane, which the coordinator is given
-- though no event of a Run is behind it (issue #267's kinds: a wake-up).
INSERT INTO chat_messages (chat_id, role, kind, text, to_coordinator, created_at, read_run)
VALUES (@chat_id, 'system', 'wake', @text, 1, @now, @read_run);

-- name: InsertRoutineRun :exec
-- The run keeps a copy of what its Routine was when it started: its access, its prompt, its script and its built-in
-- pre-check (#1023, #1814), the run a restart cut that it catches up (#1170), and its triggering event (#1983).
INSERT INTO routine_runs (id, routine_id, started_by, state, started_at, chat_id, access, prompt, script, script_text,
                          builtin_check, timeout_seconds, resumes_run_id, event_source, event_kind, event_key,
                          event_subject, event_payload_json, event_keys_json)
VALUES (@id, @routine_id, @started_by, 'running', @now, @chat_id, @access, @prompt, @script, @script_text,
        @builtin_check, @timeout_seconds, @resumes_run_id, @event_source, @event_kind, @event_key, @event_subject,
        @event_payload_json, @event_keys_json);

-- name: TakeRoutineResume :exec
-- The run that starts is the catch-up of the run a restart cut: no other run is (#1170).
UPDATE routines SET resume_run_id = NULL WHERE id = @id;

-- name: OpenRoutineRunChat :execrows
-- A prompt run whose script said to wake the Bot gets its chat then (issue #656), once, while it is live.
UPDATE routine_runs SET chat_id = @chat_id
WHERE id = @id AND chat_id IS NULL AND state IN ('running', 'waiting');

-- name: GetRoutineRun :one
SELECT * FROM routine_runs WHERE id = @id;

-- name: ListRoutineRuns :many
-- A page of a Routine's runs, the newest first.
SELECT * FROM routine_runs WHERE routine_id = @routine_id ORDER BY started_at DESC, id DESC LIMIT @lim OFFSET @off;

-- name: CountRoutineRuns :one
SELECT COUNT(*) FROM routine_runs WHERE routine_id = @routine_id;

-- name: LiveRunOfRoutine :one
-- The run of a Routine that is still going or waits for the owner; there is at most one.
SELECT * FROM routine_runs WHERE routine_id = @routine_id AND state IN ('running', 'waiting');

-- name: ListLiveRoutineRuns :many
SELECT * FROM routine_runs WHERE state IN ('running', 'waiting') ORDER BY started_at, id;

-- name: LiveRoutineRunOfChat :one
-- The live run a chat was opened for; a chat is one run's.
SELECT * FROM routine_runs WHERE chat_id = @chat_id AND state IN ('running', 'waiting');

-- name: RoutineRunOfChat :one
-- The run a chat was opened for, live or ended.
SELECT * FROM routine_runs WHERE chat_id = @chat_id ORDER BY started_at DESC LIMIT 1;

-- name: LiveRoutineRunOfKey :one
-- The live run whose launcher was given the key with this digest.
SELECT * FROM routine_runs WHERE key_hash = @key_hash AND state IN ('running', 'waiting');

-- name: ClaimRoutineRunKey :execrows
-- A run's key is given once, to the launcher that starts its script.
UPDATE routine_runs SET key_hash = @key_hash WHERE id = @id AND state = 'running' AND key_hash IS NULL;

-- name: BeginRoutineDelivery :execrows
-- Keep the completed script's result and the sends it is about to make, one per destination with no outcome yet,
-- before any reaches its service, while the list the run read is still the one the owner approved for the Routine as
-- it is.
UPDATE routine_runs
SET deliveries = @deliveries, output = @output, exit_code = @exit_code
WHERE routine_runs.id = @id AND routine_runs.state = 'running' AND routine_runs.deliveries = ''
  AND EXISTS (
    SELECT 1 FROM routines AS r
    WHERE r.id = routine_runs.routine_id AND r.revision = @approved_revision
      AND r.deliver_revision = r.revision AND r.deliver = @deliver
  );

-- name: RecordRoutineDeliveries :execrows
-- The outcome of each send so far, as each ends, while the run goes on.
UPDATE routine_runs SET deliveries = @deliveries WHERE id = @id AND state = 'running' AND deliveries != '';

-- name: LastRoutineDeliveries :one
-- The newest run of a Routine that delivered, or tried to: each destination's last outcome.
SELECT id, started_at, deliveries FROM routine_runs
WHERE routine_id = @routine_id AND deliveries != '' AND state NOT IN ('running', 'waiting')
ORDER BY started_at DESC, id DESC LIMIT 1;

-- name: FinishRoutineRun :execrows
-- A run ends once: only one that is still going or waiting.
UPDATE routine_runs SET state = @state, ended_at = @now, exit_code = @exit_code, output = @output, error = @error,
    delivery = @delivery, deliveries = @deliveries
WHERE id = @id AND state IN ('running', 'waiting');

-- name: WaitRoutineRun :execrows
UPDATE routine_runs SET state = 'waiting' WHERE id = @id AND state = 'running';

-- name: ResumeRoutineRun :execrows
UPDATE routine_runs SET state = 'running' WHERE id = @id AND state = 'waiting';

-- name: DeleteRoutineRunsBefore :exec
-- Runs that ended are kept for a while.
DELETE FROM routine_runs WHERE ended_at IS NOT NULL AND ended_at < @before;

-- name: DeleteRoutineRunsBeyond :exec
-- The newest runs of a Routine are kept; a run still going is never removed.
DELETE FROM routine_runs
WHERE ended_at IS NOT NULL AND id IN (
    SELECT r.id FROM routine_runs r WHERE r.routine_id = @routine_id
    ORDER BY r.started_at DESC, r.id DESC LIMIT -1 OFFSET @keep
);

-- name: UpsertRoutineGrant :exec
INSERT INTO routine_grants (routine_id, integration, label, action, action_name, revision, approval_id, created_at)
VALUES (@routine_id, @integration, @label, @action, @action_name, @revision, @approval_id, @now)
ON CONFLICT (routine_id, integration, label, action) DO UPDATE SET revision = excluded.revision,
    action_name = excluded.action_name, approval_id = excluded.approval_id, created_at = excluded.created_at;

-- name: ListRoutineGrants :many
-- What a Routine is allowed always, at the revision it is at now.
SELECT g.* FROM routine_grants g JOIN routines r ON r.id = g.routine_id AND r.revision = g.revision
WHERE g.routine_id = @routine_id ORDER BY g.integration, g.label, g.action;

-- name: CountRoutineGrants :one
SELECT count(*) FROM routine_grants g JOIN routines r ON r.id = g.routine_id AND r.revision = g.revision
WHERE g.routine_id = @routine_id AND g.integration = @integration AND g.label = @label AND g.action = @action;

-- name: DeleteRoutineGrant :execrows
DELETE FROM routine_grants
WHERE routine_id = @routine_id AND integration = @integration AND label = @label AND action = @action;

-- name: CountPendingApprovalsOfRoutineRun :one
SELECT count(*) FROM approvals WHERE routine_run_id = @routine_run_id AND status = 'pending';

-- name: ListDecidedApprovalsOfRoutineRun :many
-- What the owner answered in a run, and what nobody answered in time, the newest first.
SELECT * FROM approvals WHERE routine_run_id = @routine_run_id AND status <> 'pending'
ORDER BY decided_at DESC, id DESC;

-- name: ExpireApprovalsOfRoutineRun :exec
-- A run that ended leaves no request waiting: what nobody answered is refused.
UPDATE approvals SET status = 'rejected', expired = 1, decided_at = @now
WHERE routine_run_id = @routine_run_id AND status = 'pending';

-- name: ExpireApproval :execrows
-- Nobody answered while the run's call waited.
UPDATE approvals SET status = 'rejected', expired = 1, decided_at = @now WHERE id = @id AND status = 'pending';

-- name: CountRoutinesOfChat :one
-- The Routines that tell their runs in a chat: a chat one posts into is not deleted (issue #484).
SELECT count(*) FROM routines WHERE chat_id = CAST(@chat_id AS TEXT);

-- name: DetachRoutinesFromChat :exec
-- A deleted chat's Routines and runs keep their rows and lose the chat (issue #484).
UPDATE routines SET chat_id = NULL WHERE chat_id = CAST(@chat_id AS TEXT);

-- name: DetachRoutineRunsFromChat :exec
UPDATE routine_runs SET chat_id = NULL WHERE chat_id = CAST(@chat_id AS TEXT);

-- name: InsertRoutineTrigger :exec
INSERT INTO routine_triggers (id, routine_id, source, kind, in_json, subject, label, text_contains, from_json,
                              except_from_json, from_owner, debounce_seconds, max_wait_seconds, created_at, updated_at)
VALUES (@id, @routine_id, @source, @kind, @in_json, @subject, @label, @text_contains, @from_json, @except_from_json,
        @from_owner, @debounce_seconds, @max_wait_seconds, @now, @now);

-- name: DeleteRoutineTriggers :exec
DELETE FROM routine_triggers WHERE routine_id = @routine_id;

-- name: ListRoutineTriggers :many
SELECT * FROM routine_triggers WHERE routine_id = @routine_id ORDER BY created_at, id;

-- name: ListEnabledTriggersForEvent :many
SELECT t.* FROM routine_triggers t
JOIN routines r ON r.id = t.routine_id
WHERE r.state = 'on' AND t.source = @source AND t.kind = @kind
ORDER BY r.created_at, r.id, t.created_at, t.id;

-- name: FoldRoutineRunEvent :execrows
UPDATE routine_runs
SET event_source = @event_source, event_kind = @event_kind, event_key = @event_key, event_subject = @event_subject,
    event_payload_json = @event_payload_json, event_keys_json = @event_keys_json
WHERE id = @id AND state IN ('running', 'waiting');

-- name: ListRecentEventRuns :many
SELECT id, event_key, event_keys_json FROM routine_runs
WHERE routine_id = @routine_id AND started_by = 'event'
ORDER BY started_at DESC, id DESC
LIMIT @lim;

-- name: CountRecentEventRuns :one
SELECT count(*) FROM routine_runs
WHERE routine_id = @routine_id AND started_by = 'event' AND started_at > @since;

-- name: GetPendingRoutineEvent :one
SELECT * FROM routine_pending_events WHERE routine_id = @routine_id AND group_key = @group_key;

-- name: ListPendingEventsOfRoutine :many
SELECT * FROM routine_pending_events WHERE routine_id = @routine_id;

-- name: UpsertPendingRoutineEvent :exec
INSERT INTO routine_pending_events (routine_id, group_key, trigger_id, first_at, flush_at, event_count, event_key,
                                    event_json, event_keys_json)
VALUES (@routine_id, @group_key, @trigger_id, @first_at, @flush_at, @event_count, @event_key, @event_json,
        @event_keys_json)
ON CONFLICT (routine_id, group_key) DO UPDATE SET
    trigger_id = excluded.trigger_id,
    flush_at = excluded.flush_at,
    event_count = excluded.event_count,
    event_key = excluded.event_key,
    event_json = excluded.event_json,
    event_keys_json = excluded.event_keys_json;

-- name: ListDuePendingRoutineEvents :many
SELECT * FROM routine_pending_events WHERE flush_at <= @now ORDER BY flush_at, routine_id, group_key;

-- name: DeletePendingRoutineEvent :exec
DELETE FROM routine_pending_events WHERE routine_id = @routine_id AND group_key = @group_key;
