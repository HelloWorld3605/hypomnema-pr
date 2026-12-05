-- name: InsertQuestion :exec
INSERT INTO questions (id, dispatch_id, task_id, run_id, mode, addressed_to, header, text, options, more, status,
                       remind_at, created_at, updated_at)
VALUES (@id, @dispatch_id, @task_id, @run_id, @mode, @addressed_to, @header, @text, @options, @more, 'open', @remind_at,
        @now, @now);

-- name: GetQuestion :one
SELECT * FROM questions WHERE id = @id;

-- name: OpenWaitQuestionOfDispatch :one
SELECT * FROM questions WHERE dispatch_id = @dispatch_id AND mode = 'wait' AND status = 'open';

-- name: GateOfDispatch :one
SELECT * FROM questions WHERE dispatch_id = @dispatch_id AND mode = 'gate';

-- name: AnswerQuestion :execrows
UPDATE questions
SET updated_at = @now, status = 'answered', answer = @answer, answered_by = @answered_by, answered_at = @now,
    remind_at = NULL
WHERE id = @id AND status = 'open';

-- name: ForwardQuestion :execrows
UPDATE questions SET updated_at = @now, addressed_to = 'owner', remind_at = @remind_at
WHERE id = @id AND status = 'open' AND addressed_to = 'coordinator';

-- name: CancelOpenWaitQuestionsOfDispatch :many
UPDATE questions SET updated_at = @now, status = 'canceled', cancel_reason = 'dispatch_ended', remind_at = NULL
WHERE dispatch_id = @dispatch_id AND mode = 'wait' AND status = 'open'
RETURNING id, task_id, run_id, dispatch_id, mode, addressed_to;

-- name: CancelOpenGatesOfTask :many
UPDATE questions SET updated_at = @now, status = 'canceled', cancel_reason = 'task_canceled', remind_at = NULL
WHERE task_id = @task_id AND mode = 'gate' AND status = 'open'
RETURNING id, task_id, run_id, dispatch_id, mode, addressed_to;

-- name: SupersedeOpenGatesOfTask :many
-- A follow-up replaces the Task's open Gate (issue #714).
UPDATE questions SET updated_at = @now, status = 'canceled', cancel_reason = 'superseded', remind_at = NULL
WHERE task_id = @task_id AND mode = 'gate' AND status = 'open'
RETURNING id, task_id, run_id, dispatch_id, mode, addressed_to;

-- name: ListUndeliveredAnswers :many
SELECT * FROM questions
WHERE dispatch_id = @dispatch_id AND mode = 'wait' AND status = 'answered' AND delivered_at IS NULL
ORDER BY created_at;

-- name: MarkDelivered :execrows
UPDATE questions SET updated_at = @now, delivered_at = @now
WHERE id = @id AND dispatch_id = @dispatch_id AND mode = 'wait' AND status = 'answered' AND delivered_at IS NULL;

-- name: ListQuestions :many
-- Empty filters match everything; chat_id keeps the questions of the Runs of that chat.
SELECT * FROM questions
WHERE (CAST(@run_id AS TEXT) = '' OR run_id = @run_id)
  AND (CAST(@chat_id AS TEXT) = '' OR run_id IN (SELECT runs.id FROM runs WHERE runs.chat_id = @chat_id))
  AND (CAST(@task_id AS TEXT) = '' OR task_id = @task_id)
  AND (CAST(@dispatch_id AS TEXT) = '' OR dispatch_id = @dispatch_id)
  AND (CAST(@addressed_to AS TEXT) = '' OR addressed_to = @addressed_to)
  AND (CAST(@status AS TEXT) = '' OR status = @status)
ORDER BY created_at, id
LIMIT @max_rows;

-- name: ListOpenQuestions :many
-- Open questions in the order they were asked, using the partial index questions_open (issue #1897).
SELECT * FROM questions
WHERE status = 'open'
  AND (CAST(@run_id AS TEXT) = '' OR run_id = @run_id)
  AND (CAST(@chat_id AS TEXT) = '' OR run_id IN (SELECT runs.id FROM runs WHERE runs.chat_id = @chat_id))
  AND (CAST(@task_id AS TEXT) = '' OR task_id = @task_id)
  AND (CAST(@dispatch_id AS TEXT) = '' OR dispatch_id = @dispatch_id)
  AND (CAST(@addressed_to AS TEXT) = '' OR addressed_to = @addressed_to)
ORDER BY created_at, id
LIMIT @max_rows;

-- name: ListDueReminders :many
SELECT id, dispatch_id, task_id, run_id FROM questions
WHERE status = 'open' AND addressed_to = 'owner' AND remind_at <= CAST(@now AS INTEGER)
ORDER BY remind_at;

-- name: SetRemindAt :exec
UPDATE questions SET updated_at = @now, remind_at = @remind_at WHERE id = @id;

-- name: SummariesOfDispatches :many
-- The summary of each settled Dispatch's final report, which the card of its Gate shows above the options (issue
-- #1219, decision 5).
SELECT id, CAST(COALESCE(json_extract(result, '$.summary'), '') AS TEXT) AS summary FROM dispatches
WHERE id IN (SELECT value FROM json_each(CAST(@ids AS TEXT))) AND result IS NOT NULL;

-- name: CountOpenOwnerQuestionsOfRun :one
-- The questions a Run's workers ask the owner and he has not answered (issue #1802).
SELECT count(*) FROM questions WHERE run_id = @run_id AND status = 'open' AND addressed_to = 'owner';

-- name: CoordinatorQuestionsToRemind :many
-- The open questions to the coordinator, of open Runs, asked at or before asked_before, that the control plane has
-- not woken the coordinator about again (issue #2091).
SELECT q.id, q.dispatch_id, q.task_id, q.run_id FROM questions q JOIN runs r ON r.id = q.run_id
WHERE q.status = 'open' AND q.addressed_to = 'coordinator' AND q.created_at <= CAST(@asked_before AS INTEGER)
  AND r.status = 'open'
  AND NOT EXISTS (SELECT 1 FROM question_reminders m WHERE m.question_id = q.id)
ORDER BY q.created_at, q.id;

-- name: CoordinatorQuestionsToForward :many
-- The open questions to the coordinator, of open Runs, that the control plane woke the coordinator about again at or
-- before reminded_before (issue #2091): they go to the owner.
SELECT q.id, q.dispatch_id, q.task_id, q.run_id, q.mode FROM questions q
JOIN runs r ON r.id = q.run_id
JOIN question_reminders m ON m.question_id = q.id
WHERE q.status = 'open' AND q.addressed_to = 'coordinator' AND m.at <= CAST(@reminded_before AS INTEGER)
  AND r.status = 'open'
ORDER BY m.at, q.id;

-- name: RecordQuestionReminder :exec
-- The control plane woke the coordinator again about an open question (issue #2091).
INSERT INTO question_reminders (question_id, at) VALUES (@question_id, @at) ON CONFLICT (question_id) DO NOTHING;
