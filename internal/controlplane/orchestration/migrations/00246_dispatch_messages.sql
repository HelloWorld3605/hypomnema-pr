-- Add dispatch_messages for live worker messaging/steering (issue #688), stop_reason and resume_failed on dispatches,
-- and task.message in the events log.

-- +goose Up
ALTER TABLE dispatches ADD COLUMN stop_reason TEXT;
ALTER TABLE dispatches ADD COLUMN resume_failed INTEGER NOT NULL DEFAULT 0;

CREATE TABLE dispatch_messages (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    msg_id        TEXT    NOT NULL UNIQUE,
    task_id       TEXT    NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    dispatch_id   TEXT    REFERENCES dispatches(id) ON DELETE SET NULL,
    sender_kind   TEXT    NOT NULL CHECK (sender_kind IN ('owner', 'coordinator', 'task')),
    sender_id     TEXT    NOT NULL DEFAULT '',
    body          TEXT    NOT NULL,
    mode          TEXT    NOT NULL CHECK (mode IN ('auto', 'steer', 'follow_up', 'restart')),
    status        TEXT    NOT NULL CHECK (status IN ('pending', 'sent', 'acked', 'promoted_followup', 'superseded')),
    client_msg_id TEXT,
    follow_up_id  TEXT    REFERENCES task_follow_ups(id) ON DELETE SET NULL,
    created_at    INTEGER NOT NULL,
    acked_at      INTEGER
) STRICT;

CREATE INDEX dispatch_messages_dispatch_pending
    ON dispatch_messages (dispatch_id, id)
    WHERE status IN ('pending', 'sent');

CREATE INDEX dispatch_messages_task_id
    ON dispatch_messages (task_id, id);

CREATE UNIQUE INDEX dispatch_messages_client_id
    ON dispatch_messages (task_id, client_msg_id)
    WHERE client_msg_id IS NOT NULL AND client_msg_id != '';

CREATE TABLE events_new (
    seq         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind        TEXT    NOT NULL CHECK (kind IN (
                    'run.created', 'run.finished', 'run.canceled',
                    'task.created', 'task.status', 'task.message',
                    'dispatch.created', 'dispatch.status',
                    'conversation.closed',
                    'question.opened', 'question.answered', 'question.forwarded', 'question.canceled',
                    'escalation',
                    'pull_request.state')),
    run_id      TEXT,
    task_id     TEXT,
    dispatch_id TEXT,
    question_id TEXT,
    node_id     TEXT,
    payload     TEXT    NOT NULL,
    created_at  INTEGER NOT NULL
) STRICT;

INSERT INTO events_new (seq, kind, run_id, task_id, dispatch_id, question_id, node_id, payload, created_at)
SELECT seq, kind, run_id, task_id, dispatch_id, question_id, node_id, payload, created_at
FROM events;

DROP INDEX events_run;
DROP INDEX events_task;
DROP TABLE events;
ALTER TABLE events_new RENAME TO events;
CREATE INDEX events_run ON events (run_id, seq) WHERE run_id IS NOT NULL;
CREATE INDEX events_task ON events (task_id, seq) WHERE task_id IS NOT NULL;

-- +goose Down
CREATE TABLE events_old (
    seq         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind        TEXT    NOT NULL CHECK (kind IN (
                    'run.created', 'run.finished', 'run.canceled',
                    'task.created', 'task.status',
                    'dispatch.created', 'dispatch.status',
                    'conversation.closed',
                    'question.opened', 'question.answered', 'question.forwarded', 'question.canceled',
                    'escalation',
                    'pull_request.state')),
    run_id      TEXT,
    task_id     TEXT,
    dispatch_id TEXT,
    question_id TEXT,
    node_id     TEXT,
    payload     TEXT    NOT NULL,
    created_at  INTEGER NOT NULL
) STRICT;

INSERT INTO events_old (seq, kind, run_id, task_id, dispatch_id, question_id, node_id, payload, created_at)
SELECT seq, kind, run_id, task_id, dispatch_id, question_id, node_id, payload, created_at
FROM events
WHERE kind <> 'task.message';

DROP INDEX events_run;
DROP INDEX events_task;
DROP TABLE events;
ALTER TABLE events_old RENAME TO events;
CREATE INDEX events_run ON events (run_id, seq) WHERE run_id IS NOT NULL;
CREATE INDEX events_task ON events (task_id, seq) WHERE task_id IS NOT NULL;

DROP INDEX dispatch_messages_client_id;
DROP INDEX dispatch_messages_task_id;
DROP INDEX dispatch_messages_dispatch_pending;
DROP TABLE dispatch_messages;

ALTER TABLE dispatches DROP COLUMN resume_failed;
ALTER TABLE dispatches DROP COLUMN stop_reason;
