-- Store the last read pull request state on pull_request_lookups (issue #1887; Orca HostedReviewState, t3code
-- snapshot) and allow pull_request.state events in the event log so the Work board and Task panel update live
-- over SSE without waking the coordinator.

-- +goose Up
ALTER TABLE pull_request_lookups ADD COLUMN state TEXT NOT NULL DEFAULT '';
ALTER TABLE pull_request_lookups ADD COLUMN checks TEXT NOT NULL DEFAULT '';
ALTER TABLE pull_request_lookups ADD COLUMN review_decision TEXT NOT NULL DEFAULT '';
ALTER TABLE pull_request_lookups ADD COLUMN read_at INTEGER;

CREATE TABLE events_new (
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
                    'escalation')),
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
WHERE kind <> 'pull_request.state';

DROP INDEX events_run;
DROP INDEX events_task;
DROP TABLE events;
ALTER TABLE events_old RENAME TO events;
CREATE INDEX events_run ON events (run_id, seq) WHERE run_id IS NOT NULL;
CREATE INDEX events_task ON events (task_id, seq) WHERE task_id IS NOT NULL;

ALTER TABLE pull_request_lookups DROP COLUMN read_at;
ALTER TABLE pull_request_lookups DROP COLUMN review_decision;
ALTER TABLE pull_request_lookups DROP COLUMN checks;
ALTER TABLE pull_request_lookups DROP COLUMN state;
