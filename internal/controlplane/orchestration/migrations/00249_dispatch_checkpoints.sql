-- Turn-level hidden Git checkpoints for repo-backed Tasks (issue #1980).
-- Captures pre-turn, post-turn, and pre-rewind snapshots without modifying HEAD or branch history.
-- From t3code (055_OrchestrationV2.ts:264-279) and OpenCode (packages/core/src/session/revert.ts:33, 58-73).

-- +goose Up
CREATE TABLE dispatch_checkpoints (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id     TEXT    NOT NULL REFERENCES tasks (id) ON DELETE CASCADE,
    dispatch_id TEXT    NOT NULL REFERENCES dispatches (id) ON DELETE CASCADE,
    phase       TEXT    NOT NULL CHECK (phase IN ('pre', 'post', 'pre_rewind')),
    ref_name    TEXT    NOT NULL,
    commit_oid  TEXT    NOT NULL,
    head_oid    TEXT    NOT NULL DEFAULT '',
    status      TEXT    NOT NULL DEFAULT 'ready' CHECK (status IN ('ready', 'stale', 'missing')),
    created_at  INTEGER NOT NULL
) STRICT;

CREATE INDEX dispatch_checkpoints_task_id
    ON dispatch_checkpoints (task_id, id);

CREATE INDEX dispatch_checkpoints_dispatch_phase
    ON dispatch_checkpoints (dispatch_id, phase);

CREATE UNIQUE INDEX dispatch_checkpoints_task_ref
    ON dispatch_checkpoints (task_id, ref_name);

-- +goose Down
DROP INDEX dispatch_checkpoints_task_ref;
DROP INDEX dispatch_checkpoints_dispatch_phase;
DROP INDEX dispatch_checkpoints_task_id;
DROP TABLE dispatch_checkpoints;
