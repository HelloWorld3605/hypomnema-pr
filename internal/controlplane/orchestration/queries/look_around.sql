-- Look around (issue #1811): a Bot's setting, its looks, and what a look reads of the control plane's own state.

-- name: GetBotLookAround :one
SELECT * FROM bot_look_around WHERE bot_id = @bot_id;

-- name: ListBotLookArounds :many
SELECT * FROM bot_look_around ORDER BY bot_id;

-- name: PutBotLookAround :exec
INSERT INTO bot_look_around (bot_id, enabled, every_hours, focus, zone, since, stopped_reason, updated_at)
VALUES (@bot_id, @enabled, @every_hours, @focus, @zone, @since, @stopped_reason, @now)
ON CONFLICT (bot_id) DO UPDATE SET enabled        = excluded.enabled,
                                   every_hours    = excluded.every_hours,
                                   focus          = excluded.focus,
                                   zone           = excluded.zone,
                                   since          = excluded.since,
                                   stopped_reason = excluded.stopped_reason,
                                   updated_at     = excluded.updated_at;

-- name: InsertLookRun :exec
INSERT INTO look_runs (id, bot_id, slot, started_by, state, started_at)
VALUES (@id, @bot_id, @slot, @started_by, 'running', @now);

-- name: GetLookRun :one
SELECT * FROM look_runs WHERE id = @id;

-- name: EndLookRun :execrows
UPDATE look_runs
SET state       = @state,
    facts       = @facts,
    model       = @model,
    suggested   = @suggested,
    error       = @error,
    held_until  = @held_until,
    interrupted = @interrupted,
    alerted     = @alerted,
    ended_at    = @now
WHERE id = @id AND state = 'running';

-- name: ListLookRunsOfBot :many
-- A Bot's looks, the newest first.
SELECT * FROM look_runs WHERE bot_id = @bot_id ORDER BY started_at DESC, id DESC LIMIT @limit;

-- name: ListLookRunsOfBotSince :many
-- A Bot's looks started at or after since, the oldest first: what a day's schedule reads.
SELECT * FROM look_runs WHERE bot_id = @bot_id AND started_at >= @since ORDER BY started_at, id;

-- name: ListRunningLookRuns :many
SELECT * FROM look_runs WHERE state = 'running' ORDER BY started_at, id;

-- name: PruneLookRuns :exec
-- Looks that ended and started before the time kept.
DELETE FROM look_runs WHERE state <> 'running' AND started_at < @before;

-- name: LookOwnerQuestions :many
-- The questions workers ask the owner that are still open and were asked at or before before.
SELECT q.id, q.run_id, q.task_id, q.text, q.created_at FROM questions q
WHERE q.status = 'open' AND q.addressed_to = 'owner' AND q.created_at <= @before
ORDER BY q.created_at, q.id LIMIT 50;

-- name: LookStalledDispatches :many
-- The Dispatches that run and told no progress since before (their last progress, else their start), and wait on no
-- question: one that waits is the question's fact.
SELECT d.id, d.task_id, t.run_id,
       CAST(coalesce(d.progress_at, d.started_at, d.created_at) AS INTEGER) AS last_progress
FROM dispatches d
JOIN tasks t ON t.id = d.task_id
WHERE d.status = 'running' AND coalesce(d.progress_at, d.started_at, d.created_at) <= @before
  AND NOT EXISTS (SELECT 1 FROM questions q WHERE q.dispatch_id = d.id AND q.status = 'open')
ORDER BY last_progress, d.id LIMIT 50;

-- name: LookDoingTodos :many
-- The Inbox items in progress started at or before before, with what their work is now: its Run's status, or its
-- chat's last message.
SELECT t.id, t.title, CAST(t.work_kind AS TEXT) AS work_kind, CAST(t.work_id AS TEXT) AS work_id,
       CAST(t.work_bot AS TEXT) AS work_bot, CAST(t.work_started_at AS INTEGER) AS work_started_at,
       CAST(coalesce((SELECT r.status FROM runs r WHERE t.work_kind = 'run' AND r.id = t.work_id), '') AS TEXT)
           AS run_status,
       CAST(coalesce((SELECT max(m.created_at) FROM chat_messages m WHERE t.work_kind = 'chat' AND m.chat_id = t.work_id),
                     0) AS INTEGER) AS last_message_at
FROM todos t
WHERE t.state = 'doing' AND t.work_started_at <= @before
ORDER BY t.work_started_at, t.id LIMIT 200;

-- name: LookAccountsOff :many
-- The accounts the control plane took out of use, for a cause only the owner ends, at or before before.
SELECT id, runtime, label, CAST(off_code AS TEXT) AS off_code, CAST(coalesce(off_reason, '') AS TEXT) AS off_reason,
       CAST(off_at AS INTEGER) AS off_at
FROM accounts
WHERE off_code IS NOT NULL AND off_at <= @before
ORDER BY off_at, id LIMIT 50;

-- name: ListLookTodosOfBot :many
-- The look items of a Bot that are open, or that the owner closed at or after since: what a look keeps, and what
-- it never suggests again.
SELECT * FROM todos
WHERE source_kind = 'look' AND created_by_kind = 'bot' AND created_by = @bot_id
  AND (closed_at IS NULL OR closed_at >= @since)
ORDER BY created_at, id;
