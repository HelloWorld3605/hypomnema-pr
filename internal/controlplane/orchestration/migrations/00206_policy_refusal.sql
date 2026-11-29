-- A provider's refusal of a worker's request for its safety policy (issue #1413): the Dispatch fails as
-- policy_refusal, never retried and not counted towards the breaker, as Codex never retries its typed CyberPolicy and
-- BioPolicy errors (codex-rs/protocol/src/error.rs, RetryPolicy::Never), and its Task is blocked for that reason until
-- the owner lets it go on, as a Task whose account needs a login is (needs_auth, 00002).
--
-- SQLite cannot change a table's checks in place: tasks and dispatches are rebuilt with the new value, as 00163
-- rebuilds conversations. Their rows are kept aside and put back; the tables that reference them stay, and the foreign
-- keys are checked at the commit, once every row is back.
--
-- The gateway's usage rows say a request was refused so (refusal), with the account that served it, and the daily
-- ledger counts them by day and account (policy_refusals), for the owner to see repeats on the Usage page. Nothing
-- acts on the count.

-- +goose Up
PRAGMA defer_foreign_keys = ON;

CREATE TABLE tasks_kept AS SELECT * FROM tasks;
CREATE TABLE dispatches_kept AS SELECT * FROM dispatches;

DROP INDEX dispatches_one_active_per_task;
DROP INDEX dispatches_one_active_per_conversation;
DROP INDEX dispatches_status;
DROP INDEX dispatches_node_created;
DROP INDEX dispatches_conversation_created;
DROP INDEX dispatches_task_created;
DROP TABLE dispatches;
DROP INDEX tasks_run_status;
DROP INDEX tasks_push_branch;
DROP TABLE tasks;

CREATE TABLE tasks (
    id                  TEXT    NOT NULL PRIMARY KEY,
    run_id              TEXT    NOT NULL REFERENCES runs (id),
    position            INTEGER NOT NULL,
    profile             TEXT    NOT NULL CHECK (length(profile) > 0),
    spec                TEXT    NOT NULL CHECK (length(spec) > 0),
    runtime             TEXT,
    model               TEXT,
    effort              TEXT,
    status              TEXT    NOT NULL CHECK (status IN
                            ('pending', 'ready', 'running', 'blocked', 'succeeded', 'failed', 'canceled')),
    blocked_reason      TEXT    CHECK (blocked_reason IN
                            ('dependency_failed', 'gate', 'dispatch_unknown', 'needs_auth', 'policy_refusal')),
    failure_count       INTEGER NOT NULL DEFAULT 0 CHECK (failure_count >= 0),
    result              TEXT,
    created_at          INTEGER NOT NULL,
    updated_at          INTEGER NOT NULL,
    finished_at         INTEGER,
    not_before          INTEGER,
    cancel_requested_at INTEGER,
    waiting_reason      TEXT,
    kind                TEXT    NOT NULL DEFAULT 'broad' CHECK (kind IN ('broad', 'narrow', 'quick')),
    author_vendor       TEXT    NOT NULL DEFAULT '',
    continues           TEXT,
    push_branch         TEXT,
    start_from          TEXT,
    pr_base             TEXT,
    CHECK ((status = 'blocked') = (blocked_reason IS NOT NULL)),
    UNIQUE (run_id, position)
) STRICT;

INSERT INTO tasks (id, run_id, position, profile, spec, runtime, model, effort, status, blocked_reason,
                   failure_count, result, created_at, updated_at, finished_at, not_before, cancel_requested_at,
                   waiting_reason, kind, author_vendor, continues, push_branch, start_from, pr_base)
SELECT id, run_id, position, profile, spec, runtime, model, effort, status, blocked_reason, failure_count, result,
       created_at, updated_at, finished_at, not_before, cancel_requested_at, waiting_reason, kind, author_vendor,
       continues, push_branch, start_from, pr_base
FROM tasks_kept;

CREATE TABLE dispatches (
    id                 TEXT    NOT NULL PRIMARY KEY,
    task_id            TEXT    NOT NULL REFERENCES tasks (id),
    conversation_id    TEXT    NOT NULL REFERENCES conversations (id),
    node_id            TEXT    NOT NULL CHECK (length(node_id) > 0),
    status             TEXT    NOT NULL CHECK (status IN
                           ('queued', 'starting', 'running', 'stopping', 'unknown', 'stop_unknown',
                            'succeeded', 'failed', 'canceled', 'expired', 'abandoned', 'gated')),
    epoch              INTEGER NOT NULL DEFAULT 0 CHECK (epoch >= 0),
    failure_class      TEXT    CHECK (failure_class IN
                           ('start_failed', 'needs_auth', 'rate_limited', 'worker_error', 'lost', 'policy_refusal')),
    unknown_cause      TEXT    CHECK (unknown_cause IN ('lease_lost', 'exited_unreported', 'stop_timeout')),
    recovery           INTEGER NOT NULL DEFAULT 0 CHECK (recovery IN (0, 1)),
    process_ref        TEXT,
    result             TEXT,
    resets_at          INTEGER,
    created_at         INTEGER NOT NULL,
    updated_at         INTEGER NOT NULL,
    accepted_at        INTEGER,
    started_at         INTEGER,
    lease_expires_at   INTEGER,
    progress_at        INTEGER,
    stop_requested_at  INTEGER,
    stop_acked_at      INTEGER,
    stalled_at         INTEGER,
    overrun_at         INTEGER,
    settled_at         INTEGER,
    waiting_since      INTEGER,
    waited_ms          INTEGER NOT NULL DEFAULT 0 CHECK (waited_ms >= 0),
    gate_question_id   TEXT,
    model              TEXT,
    effort             TEXT,
    profile_version_id TEXT    REFERENCES profile_versions (id),
    activity           TEXT,
    fallback_for       TEXT,
    fallback_until     INTEGER,
    handoff            INTEGER NOT NULL DEFAULT 0,
    stalled_reason     TEXT,
    follow_up_id       TEXT    REFERENCES task_follow_ups (id),
    cpu_millis         INTEGER NOT NULL DEFAULT 0,
    memory_bytes       INTEGER NOT NULL DEFAULT 0,
    role_chain         TEXT    NOT NULL DEFAULT '',
    chain_entry        INTEGER,
    declined_low_disk  INTEGER NOT NULL DEFAULT 0,
    CHECK ((status = 'failed') = (failure_class IS NOT NULL)),
    CHECK ((status IN ('unknown', 'stop_unknown')) = (unknown_cause IS NOT NULL))
) STRICT;

INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, epoch, failure_class, unknown_cause,
                        recovery, process_ref, result, resets_at, created_at, updated_at, accepted_at, started_at,
                        lease_expires_at, progress_at, stop_requested_at, stop_acked_at, stalled_at, overrun_at,
                        settled_at, waiting_since, waited_ms, gate_question_id, model, effort, profile_version_id,
                        activity, fallback_for, fallback_until, handoff, stalled_reason, follow_up_id, cpu_millis,
                        memory_bytes, role_chain, chain_entry, declined_low_disk)
SELECT id, task_id, conversation_id, node_id, status, epoch, failure_class, unknown_cause, recovery, process_ref,
       result, resets_at, created_at, updated_at, accepted_at, started_at, lease_expires_at, progress_at,
       stop_requested_at, stop_acked_at, stalled_at, overrun_at, settled_at, waiting_since, waited_ms,
       gate_question_id, model, effort, profile_version_id, activity, fallback_for, fallback_until, handoff,
       stalled_reason, follow_up_id, cpu_millis, memory_bytes, role_chain, chain_entry, declined_low_disk
FROM dispatches_kept;

DROP TABLE dispatches_kept;
DROP TABLE tasks_kept;

CREATE INDEX tasks_run_status ON tasks (run_id, status);
CREATE INDEX tasks_push_branch ON tasks (push_branch) WHERE push_branch IS NOT NULL;
CREATE UNIQUE INDEX dispatches_one_active_per_task ON dispatches (task_id)
    WHERE status IN ('queued', 'starting', 'running', 'stopping', 'unknown', 'stop_unknown');
CREATE UNIQUE INDEX dispatches_one_active_per_conversation ON dispatches (conversation_id)
    WHERE status IN ('queued', 'starting', 'running', 'stopping', 'unknown', 'stop_unknown');
CREATE INDEX dispatches_status ON dispatches (status);
CREATE INDEX dispatches_node_created ON dispatches (node_id, created_at);
CREATE INDEX dispatches_conversation_created ON dispatches (conversation_id, created_at);
CREATE INDEX dispatches_task_created ON dispatches (task_id, created_at);

ALTER TABLE gateway_usage ADD COLUMN refusal TEXT NOT NULL DEFAULT '' CHECK (refusal IN ('', 'policy_refusal'));
ALTER TABLE gateway_usage_daily ADD COLUMN policy_refusals INTEGER NOT NULL DEFAULT 0;

-- +goose Down
-- A refused Dispatch reads as the worker's failure, and its blocked Task as one that needs a login, which is blocked
-- too and never retried automatically.
ALTER TABLE gateway_usage_daily DROP COLUMN policy_refusals;
ALTER TABLE gateway_usage DROP COLUMN refusal;

PRAGMA defer_foreign_keys = ON;

CREATE TABLE tasks_kept AS SELECT * FROM tasks;
CREATE TABLE dispatches_kept AS SELECT * FROM dispatches;

DROP INDEX dispatches_one_active_per_task;
DROP INDEX dispatches_one_active_per_conversation;
DROP INDEX dispatches_status;
DROP INDEX dispatches_node_created;
DROP INDEX dispatches_conversation_created;
DROP INDEX dispatches_task_created;
DROP TABLE dispatches;
DROP INDEX tasks_run_status;
DROP INDEX tasks_push_branch;
DROP TABLE tasks;

CREATE TABLE tasks (
    id                  TEXT    NOT NULL PRIMARY KEY,
    run_id              TEXT    NOT NULL REFERENCES runs (id),
    position            INTEGER NOT NULL,
    profile             TEXT    NOT NULL CHECK (length(profile) > 0),
    spec                TEXT    NOT NULL CHECK (length(spec) > 0),
    runtime             TEXT,
    model               TEXT,
    effort              TEXT,
    status              TEXT    NOT NULL CHECK (status IN
                            ('pending', 'ready', 'running', 'blocked', 'succeeded', 'failed', 'canceled')),
    blocked_reason      TEXT    CHECK (blocked_reason IN
                            ('dependency_failed', 'gate', 'dispatch_unknown', 'needs_auth')),
    failure_count       INTEGER NOT NULL DEFAULT 0 CHECK (failure_count >= 0),
    result              TEXT,
    created_at          INTEGER NOT NULL,
    updated_at          INTEGER NOT NULL,
    finished_at         INTEGER,
    not_before          INTEGER,
    cancel_requested_at INTEGER,
    waiting_reason      TEXT,
    kind                TEXT    NOT NULL DEFAULT 'broad' CHECK (kind IN ('broad', 'narrow', 'quick')),
    author_vendor       TEXT    NOT NULL DEFAULT '',
    continues           TEXT,
    push_branch         TEXT,
    start_from          TEXT,
    pr_base             TEXT,
    CHECK ((status = 'blocked') = (blocked_reason IS NOT NULL)),
    UNIQUE (run_id, position)
) STRICT;

INSERT INTO tasks (id, run_id, position, profile, spec, runtime, model, effort, status, blocked_reason,
                   failure_count, result, created_at, updated_at, finished_at, not_before, cancel_requested_at,
                   waiting_reason, kind, author_vendor, continues, push_branch, start_from, pr_base)
SELECT id, run_id, position, profile, spec, runtime, model, effort, status, CASE blocked_reason WHEN
       'policy_refusal' THEN 'needs_auth' ELSE blocked_reason END, failure_count, result, created_at, updated_at,
       finished_at, not_before, cancel_requested_at, waiting_reason, kind, author_vendor, continues, push_branch,
       start_from, pr_base
FROM tasks_kept;

CREATE TABLE dispatches (
    id                 TEXT    NOT NULL PRIMARY KEY,
    task_id            TEXT    NOT NULL REFERENCES tasks (id),
    conversation_id    TEXT    NOT NULL REFERENCES conversations (id),
    node_id            TEXT    NOT NULL CHECK (length(node_id) > 0),
    status             TEXT    NOT NULL CHECK (status IN
                           ('queued', 'starting', 'running', 'stopping', 'unknown', 'stop_unknown',
                            'succeeded', 'failed', 'canceled', 'expired', 'abandoned', 'gated')),
    epoch              INTEGER NOT NULL DEFAULT 0 CHECK (epoch >= 0),
    failure_class      TEXT    CHECK (failure_class IN
                           ('start_failed', 'needs_auth', 'rate_limited', 'worker_error', 'lost')),
    unknown_cause      TEXT    CHECK (unknown_cause IN ('lease_lost', 'exited_unreported', 'stop_timeout')),
    recovery           INTEGER NOT NULL DEFAULT 0 CHECK (recovery IN (0, 1)),
    process_ref        TEXT,
    result             TEXT,
    resets_at          INTEGER,
    created_at         INTEGER NOT NULL,
    updated_at         INTEGER NOT NULL,
    accepted_at        INTEGER,
    started_at         INTEGER,
    lease_expires_at   INTEGER,
    progress_at        INTEGER,
    stop_requested_at  INTEGER,
    stop_acked_at      INTEGER,
    stalled_at         INTEGER,
    overrun_at         INTEGER,
    settled_at         INTEGER,
    waiting_since      INTEGER,
    waited_ms          INTEGER NOT NULL DEFAULT 0 CHECK (waited_ms >= 0),
    gate_question_id   TEXT,
    model              TEXT,
    effort             TEXT,
    profile_version_id TEXT    REFERENCES profile_versions (id),
    activity           TEXT,
    fallback_for       TEXT,
    fallback_until     INTEGER,
    handoff            INTEGER NOT NULL DEFAULT 0,
    stalled_reason     TEXT,
    follow_up_id       TEXT    REFERENCES task_follow_ups (id),
    cpu_millis         INTEGER NOT NULL DEFAULT 0,
    memory_bytes       INTEGER NOT NULL DEFAULT 0,
    role_chain         TEXT    NOT NULL DEFAULT '',
    chain_entry        INTEGER,
    declined_low_disk  INTEGER NOT NULL DEFAULT 0,
    CHECK ((status = 'failed') = (failure_class IS NOT NULL)),
    CHECK ((status IN ('unknown', 'stop_unknown')) = (unknown_cause IS NOT NULL))
) STRICT;

INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, epoch, failure_class, unknown_cause,
                        recovery, process_ref, result, resets_at, created_at, updated_at, accepted_at, started_at,
                        lease_expires_at, progress_at, stop_requested_at, stop_acked_at, stalled_at, overrun_at,
                        settled_at, waiting_since, waited_ms, gate_question_id, model, effort, profile_version_id,
                        activity, fallback_for, fallback_until, handoff, stalled_reason, follow_up_id, cpu_millis,
                        memory_bytes, role_chain, chain_entry, declined_low_disk)
SELECT id, task_id, conversation_id, node_id, status, epoch, CASE failure_class WHEN 'policy_refusal' THEN
       'worker_error' ELSE failure_class END, unknown_cause, recovery, process_ref, result, resets_at, created_at,
       updated_at, accepted_at, started_at, lease_expires_at, progress_at, stop_requested_at, stop_acked_at,
       stalled_at, overrun_at, settled_at, waiting_since, waited_ms, gate_question_id, model, effort,
       profile_version_id, activity, fallback_for, fallback_until, handoff, stalled_reason, follow_up_id,
       cpu_millis, memory_bytes, role_chain, chain_entry, declined_low_disk
FROM dispatches_kept;

DROP TABLE dispatches_kept;
DROP TABLE tasks_kept;

CREATE INDEX tasks_run_status ON tasks (run_id, status);
CREATE INDEX tasks_push_branch ON tasks (push_branch) WHERE push_branch IS NOT NULL;
CREATE UNIQUE INDEX dispatches_one_active_per_task ON dispatches (task_id)
    WHERE status IN ('queued', 'starting', 'running', 'stopping', 'unknown', 'stop_unknown');
CREATE UNIQUE INDEX dispatches_one_active_per_conversation ON dispatches (conversation_id)
    WHERE status IN ('queued', 'starting', 'running', 'stopping', 'unknown', 'stop_unknown');
CREATE INDEX dispatches_status ON dispatches (status);
CREATE INDEX dispatches_node_created ON dispatches (node_id, created_at);
CREATE INDEX dispatches_conversation_created ON dispatches (conversation_id, created_at);
CREATE INDEX dispatches_task_created ON dispatches (task_id, created_at);
