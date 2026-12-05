-- Event-driven Routine triggers (issue #1983): declarative trigger rules on Routines (Orca
-- src/shared/automation-event-triggers.ts:18-49,107-137), event metadata on runs (with widened started_by CHECK to
-- include 'event'), and a durable debounce buffer for rapid same-entity bursts (Hermes
-- gateway/platforms/webhook_coalesce.py:22-23,66-135).
--
-- SQLite cannot widen a CHECK constraint in place, so routine_runs is rebuilt (as 00110 rebuilt questions); no other
-- table references routine_runs.

-- +goose Up
CREATE TABLE routine_runs_new (
    id                 TEXT    PRIMARY KEY,
    routine_id         TEXT    NOT NULL REFERENCES routines (id) ON DELETE CASCADE,
    started_by         TEXT    NOT NULL CHECK (started_by IN ('schedule', 'manual', 'event')),
    state              TEXT    NOT NULL CHECK (state IN ('running', 'waiting', 'succeeded', 'failed', 'canceled')),
    started_at         INTEGER NOT NULL,
    ended_at           INTEGER,
    exit_code          INTEGER,
    output             TEXT    NOT NULL DEFAULT '',
    error              TEXT    NOT NULL DEFAULT '',
    chat_id            TEXT,
    key_hash           TEXT,
    access             TEXT    NOT NULL DEFAULT 'full' CHECK (access IN ('full', 'read')),
    prompt             TEXT    NOT NULL DEFAULT '',
    script             TEXT    NOT NULL DEFAULT '',
    script_text        TEXT    NOT NULL DEFAULT '',
    timeout_seconds    INTEGER NOT NULL DEFAULT 0,
    resumes_run_id     TEXT,
    builtin_check      TEXT    NOT NULL DEFAULT '',
    delivery           TEXT    NOT NULL DEFAULT '',
    deliveries         TEXT    NOT NULL DEFAULT '',
    event_source       TEXT    NOT NULL DEFAULT '',
    event_kind         TEXT    NOT NULL DEFAULT '',
    event_key          TEXT    NOT NULL DEFAULT '',
    event_subject      TEXT    NOT NULL DEFAULT '',
    event_payload_json TEXT    NOT NULL DEFAULT '',
    event_keys_json    TEXT    NOT NULL DEFAULT ''
) STRICT;

INSERT INTO routine_runs_new (
    id, routine_id, started_by, state, started_at, ended_at, exit_code, output, error, chat_id, key_hash,
    access, prompt, script, script_text, timeout_seconds, resumes_run_id, builtin_check, delivery, deliveries
)
SELECT
    id, routine_id, started_by, state, started_at, ended_at, exit_code, output, error, chat_id, key_hash,
    access, prompt, script, script_text, timeout_seconds, resumes_run_id, builtin_check, delivery, deliveries
FROM routine_runs;

DROP TABLE routine_runs;
ALTER TABLE routine_runs_new RENAME TO routine_runs;

CREATE UNIQUE INDEX routine_runs_live ON routine_runs (routine_id) WHERE state IN ('running', 'waiting');
CREATE INDEX routine_runs_of ON routine_runs (routine_id, started_at DESC, id DESC);
CREATE INDEX routine_runs_chat ON routine_runs (chat_id) WHERE chat_id IS NOT NULL;
CREATE INDEX routine_runs_key ON routine_runs (key_hash) WHERE key_hash IS NOT NULL;
CREATE INDEX routine_runs_event_key ON routine_runs (routine_id, event_key) WHERE event_key != '';

CREATE TABLE routine_triggers (
    id               TEXT    PRIMARY KEY,
    routine_id       TEXT    NOT NULL REFERENCES routines (id) ON DELETE CASCADE,
    source           TEXT    NOT NULL CHECK (source IN ('github', 'inbox')),
    kind             TEXT    NOT NULL CHECK (length(kind) > 0),
    in_json          TEXT    NOT NULL DEFAULT '[]',
    subject          TEXT    NOT NULL DEFAULT '',
    label            TEXT    NOT NULL DEFAULT '',
    text_contains    TEXT    NOT NULL DEFAULT '',
    from_json        TEXT    NOT NULL DEFAULT '[]',
    except_from_json TEXT    NOT NULL DEFAULT '[]',
    from_owner       INTEGER NOT NULL DEFAULT 0 CHECK (from_owner IN (0, 1)),
    debounce_seconds INTEGER NOT NULL DEFAULT 0,
    max_wait_seconds INTEGER NOT NULL DEFAULT 0,
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL
) STRICT;

CREATE INDEX routine_triggers_routine ON routine_triggers (routine_id, created_at, id);
CREATE INDEX routine_triggers_event ON routine_triggers (source, kind);

CREATE TABLE routine_pending_events (
    routine_id      TEXT    NOT NULL REFERENCES routines (id) ON DELETE CASCADE,
    group_key       TEXT    NOT NULL,
    trigger_id      TEXT    NOT NULL,
    first_at        INTEGER NOT NULL,
    flush_at        INTEGER NOT NULL,
    event_count     INTEGER NOT NULL DEFAULT 1,
    event_key       TEXT    NOT NULL,
    event_json      TEXT    NOT NULL,
    event_keys_json TEXT    NOT NULL DEFAULT '[]',
    PRIMARY KEY (routine_id, group_key)
) STRICT;

CREATE INDEX routine_pending_events_due ON routine_pending_events (flush_at);

-- +goose Down
DROP TABLE routine_pending_events;
DROP TABLE routine_triggers;

CREATE TABLE routine_runs_old (
    id              TEXT    PRIMARY KEY,
    routine_id      TEXT    NOT NULL REFERENCES routines (id) ON DELETE CASCADE,
    started_by      TEXT    NOT NULL CHECK (started_by IN ('schedule', 'manual')),
    state           TEXT    NOT NULL CHECK (state IN ('running', 'waiting', 'succeeded', 'failed', 'canceled')),
    started_at      INTEGER NOT NULL,
    ended_at        INTEGER,
    exit_code       INTEGER,
    output          TEXT    NOT NULL DEFAULT '',
    error           TEXT    NOT NULL DEFAULT '',
    chat_id         TEXT,
    key_hash        TEXT,
    access          TEXT    NOT NULL DEFAULT 'full' CHECK (access IN ('full', 'read')),
    prompt          TEXT    NOT NULL DEFAULT '',
    script          TEXT    NOT NULL DEFAULT '',
    script_text     TEXT    NOT NULL DEFAULT '',
    timeout_seconds INTEGER NOT NULL DEFAULT 0,
    resumes_run_id  TEXT,
    builtin_check   TEXT    NOT NULL DEFAULT '',
    delivery        TEXT    NOT NULL DEFAULT '',
    deliveries      TEXT    NOT NULL DEFAULT ''
) STRICT;

INSERT INTO routine_runs_old (
    id, routine_id, started_by, state, started_at, ended_at, exit_code, output, error, chat_id, key_hash,
    access, prompt, script, script_text, timeout_seconds, resumes_run_id, builtin_check, delivery, deliveries
)
SELECT
    id, routine_id, started_by, state, started_at, ended_at, exit_code, output, error, chat_id, key_hash,
    access, prompt, script, script_text, timeout_seconds, resumes_run_id, builtin_check, delivery, deliveries
FROM routine_runs
WHERE started_by IN ('schedule', 'manual');

DROP TABLE routine_runs;
ALTER TABLE routine_runs_old RENAME TO routine_runs;

CREATE UNIQUE INDEX routine_runs_live ON routine_runs (routine_id) WHERE state IN ('running', 'waiting');
CREATE INDEX routine_runs_of ON routine_runs (routine_id, started_at DESC, id DESC);
CREATE INDEX routine_runs_chat ON routine_runs (chat_id) WHERE chat_id IS NOT NULL;
CREATE INDEX routine_runs_key ON routine_runs (key_hash) WHERE key_hash IS NOT NULL;
