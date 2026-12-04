-- Look around (issue #1811): a Bot's read-only look, every few hours, for what waits on the owner, after Orca's Look
-- around (src/shared/bots/bot-look-around.ts, src/main/bots/bot-look-around-*.ts).
--
-- bot_look_around is a Bot's setting, kept apart from its settings and versions as Orca keeps a look's record apart
-- from the bot (bot-look-around-store.ts:1-2). A Bot without a row has the default: on for the main Bot, off for
-- the others (Orca: absent means the defaults, bot-look-around.ts:1-2). look_runs are its looks.
--
-- A look's suggestion is an Inbox item of a new source kind, look. SQLite cannot change a column's check in place:
-- todos is rebuilt from its definition now, that of 00212 (its Up, every source kind it allows), in the same order;
-- its events and the review limits that name an item (review_stall_todos) are kept aside and put back, as 00212
-- does, and its indexes are made again, todos_open_due of 00239 included. No other table has a foreign key to
-- todos, and neither table has a trigger. Down puts back 00212's definition with the same indexes and drops only the
-- look items, with their events and the items marked their duplicates.

-- +goose Up

CREATE TABLE bot_look_around (
    bot_id         TEXT    NOT NULL PRIMARY KEY REFERENCES bots (id) ON DELETE CASCADE,
    enabled        INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    -- Hours between looks, from 8 to 20 local time: 4 (8, 12, 16, 20) or 2 (8, 10, ..., 20).
    every_hours    INTEGER NOT NULL CHECK (every_hours IN (2, 4)),
    focus          TEXT    NOT NULL DEFAULT '' CHECK (length(focus) <= 500),
    -- The IANA zone of its hours; '' is the control plane's.
    zone           TEXT    NOT NULL DEFAULT '' CHECK (length(zone) <= 64),
    -- When it was last turned on (Unix milliseconds): a slot before it is never caught up.
    since          INTEGER NOT NULL,
    -- Why the control plane turned it off after failures in a row; '' when it did not.
    stopped_reason TEXT    NOT NULL DEFAULT '' CHECK (length(stopped_reason) <= 2000),
    updated_at     INTEGER NOT NULL
) STRICT;

CREATE TABLE look_runs (
    id          TEXT    NOT NULL PRIMARY KEY,
    bot_id      TEXT    NOT NULL REFERENCES bots (id) ON DELETE CASCADE,
    -- The slot it is the look of (Unix milliseconds), or NULL for a look started by hand.
    slot        INTEGER,
    started_by  TEXT    NOT NULL CHECK (started_by IN ('schedule', 'manual')),
    state       TEXT    NOT NULL CHECK (state IN ('running', 'succeeded', 'failed', 'held')),
    -- What it found, the model that answered, and how many suggestions it kept.
    facts       INTEGER NOT NULL DEFAULT 0,
    model       TEXT    NOT NULL DEFAULT '',
    suggested   INTEGER NOT NULL DEFAULT 0,
    error       TEXT    NOT NULL DEFAULT '' CHECK (length(error) <= 2000),
    -- A look held by a used-up limit: no scheduled look starts before this.
    held_until  INTEGER,
    -- The control plane stopped while it ran: its slot is caught up once (routines' Interrupted, Orca 14945d6b0a0).
    interrupted INTEGER NOT NULL DEFAULT 0 CHECK (interrupted IN (0, 1)),
    -- The owner was told of the failures in a row that this look's failure belongs to.
    alerted     INTEGER NOT NULL DEFAULT 0 CHECK (alerted IN (0, 1)),
    started_at  INTEGER NOT NULL,
    ended_at    INTEGER,
    CHECK ((state = 'running') = (ended_at IS NULL)),
    CHECK ((state = 'held') = (held_until IS NOT NULL))
) STRICT;

CREATE INDEX look_runs_bot ON look_runs (bot_id, started_at);
CREATE UNIQUE INDEX look_runs_running ON look_runs (bot_id) WHERE state = 'running';


PRAGMA defer_foreign_keys = ON;

CREATE TABLE todos_kept AS SELECT * FROM todos;
CREATE TABLE todo_events_kept AS SELECT * FROM todo_events;
CREATE TABLE review_stall_todos_kept AS SELECT * FROM review_stall_todos;

DROP INDEX todo_events_todo;
DROP TABLE todo_events;
DROP INDEX todos_idempotency;
DROP INDEX todos_state_due;
DROP INDEX todos_duplicate_of;
DROP INDEX todos_approval;
DROP INDEX todos_attempt;
DROP INDEX todos_work;
DROP INDEX todos_chat;
DROP INDEX todos_project;
DROP TABLE todos;

CREATE TABLE todos (
    id               TEXT    PRIMARY KEY,
    revision         INTEGER NOT NULL DEFAULT 1,
    title            TEXT    NOT NULL CHECK (length(title) BETWEEN 1 AND 300),
    notes            TEXT    NOT NULL DEFAULT '' CHECK (length(notes) <= 20000),
    done_when        TEXT    NOT NULL DEFAULT '' CHECK (length(done_when) <= 1000),
    -- The reply drafted for the owner to send himself.
    draft            TEXT    NOT NULL DEFAULT '' CHECK (length(draft) <= 20000),
    due_kind         TEXT    NOT NULL DEFAULT 'none' CHECK (due_kind IN ('none', 'unknown', 'date', 'instant')),
    due_date         TEXT,
    due_zone         TEXT,
    due_at           INTEGER,
    overdue_at       INTEGER,
    assignee_kind    TEXT    NOT NULL DEFAULT 'me' CHECK (assignee_kind IN ('me', 'person', 'bot', 'unknown')),
    assignee         TEXT    NOT NULL DEFAULT '' CHECK (length(assignee) <= 100),
    state            TEXT    NOT NULL
        CHECK (state IN ('proposed', 'open', 'doing', 'review', 'done', 'dropped', 'duplicate')),
    snoozed_until    INTEGER,
    -- owner: by hand; chat: source_id is the chat; routine: source_id is the Routine's run; lark, zalo, whatsapp,
    -- telegram: a chat of the owner's own account there, source_id the chat's id at the service and source_ref the
    -- message (lark_message, zalo_message, whatsapp_message, telegram_message); gmail: a thread of the owner's
    -- Gmail, source_id the thread's id and source_ref the mail (mail); meeting: a meeting he recorded, source_id the
    -- meeting and source_ref, when the action has one, its line (meeting_line). source_account is the owner's
    -- Connection the chat or thread is in: set for zalo, whatsapp, telegram and gmail; optional for lark; never for a
    -- meeting, which is the control plane's own. github: a call of the owner's GitHub App on an issue or pull request
    -- (issue #1232), source_id its owner/name#number in lower case and source_ref the first call (url). account: a
    -- problem the control plane found with the owner's subscription accounts (issue #1414), source_id what it is
    -- about, such as a ChatGPT workspace (codex:<external_id>). look: a suggestion of a Bot's Look around (issue
    -- #1811), source_id the look that made it.
    source_kind      TEXT    NOT NULL
        CHECK (source_kind IN ('owner', 'chat', 'routine', 'lark', 'zalo', 'whatsapp', 'telegram', 'gmail', 'meeting',
                               'github', 'account', 'look')),
    source_id        TEXT    NOT NULL DEFAULT '',
    source_account   TEXT    NOT NULL DEFAULT '',
    source_quote     TEXT    NOT NULL DEFAULT '' CHECK (length(source_quote) <= 2000),
    source_ref       TEXT,
    created_by_kind  TEXT    NOT NULL CHECK (created_by_kind IN ('owner', 'bot', 'system')),
    created_by       TEXT    NOT NULL DEFAULT '',
    work_attempt     TEXT,
    work_kind        TEXT    CHECK (work_kind IN ('chat', 'run')),
    work_id          TEXT,
    work_bot         TEXT,
    work_started_at  INTEGER,
    approval_id      TEXT,
    done_by_kind     TEXT    CHECK (done_by_kind IN ('me', 'person', 'bot')),
    done_by          TEXT,
    recorded_by_kind TEXT    CHECK (recorded_by_kind IN ('owner', 'bot', 'system')),
    recorded_by      TEXT,
    closed_how       TEXT    CHECK (closed_how IN ('hand', 'bot', 'ai', 'time')),
    close_reason     TEXT    NOT NULL DEFAULT '' CHECK (length(close_reason) <= 2000),
    evidence         TEXT    NOT NULL DEFAULT '[]',
    closed_at        INTEGER,
    duplicate_of     TEXT    REFERENCES todos (id),
    idempotency_key  TEXT,
    idempotency_hash TEXT,
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL,
    why_open         TEXT    CHECK (why_open IN ('asked_directly', 'promised', 'waiting')),
    chat_id          TEXT,
    passed_by        TEXT,
    priority         INTEGER NOT NULL DEFAULT 0 CHECK (priority BETWEEN 0 AND 4),
    priority_reason  TEXT    NOT NULL DEFAULT '' CHECK (length(priority_reason) <= 300),
    project_id       TEXT    REFERENCES departments (id) ON DELETE SET NULL,
    not_passed       TEXT    CHECK (not_passed IS NULL OR length(not_passed) > 0),
    CHECK ((due_kind IN ('none', 'unknown') AND due_date IS NULL AND due_zone IS NULL AND due_at IS NULL
            AND overdue_at IS NULL)
        OR (due_kind = 'date' AND due_date IS NOT NULL AND due_zone IS NOT NULL AND due_at IS NOT NULL
            AND overdue_at IS NOT NULL)
        OR (due_kind = 'instant' AND due_date IS NULL AND due_zone IS NOT NULL AND due_at IS NOT NULL
            AND overdue_at = due_at)),
    CHECK ((assignee_kind IN ('me', 'unknown')) = (assignee = '')),
    CHECK (snoozed_until IS NULL OR state IN ('proposed', 'open')),
    CHECK ((state IN ('doing', 'review')) = (work_attempt IS NOT NULL AND work_kind IS NOT NULL
        AND work_id IS NOT NULL AND work_bot IS NOT NULL AND work_started_at IS NOT NULL)),
    CHECK ((work_attempt IS NULL) = (work_kind IS NULL) AND (work_kind IS NULL) = (work_id IS NULL)
        AND (work_kind IS NULL) = (work_bot IS NULL) AND (work_kind IS NULL) = (work_started_at IS NULL)),
    CHECK ((state = 'review') = (approval_id IS NOT NULL)),
    CHECK ((state = 'duplicate') = (duplicate_of IS NOT NULL)),
    CHECK (duplicate_of IS NULL OR duplicate_of <> id),
    CHECK ((state IN ('done', 'dropped', 'duplicate')) = (closed_at IS NOT NULL)),
    CHECK (state = 'done' OR done_by_kind IS NULL),
    CHECK ((source_kind = 'owner') = (source_id = '')),
    CHECK (source_kind NOT IN ('lark', 'zalo', 'whatsapp', 'telegram', 'gmail', 'github') OR source_ref IS NOT NULL),
    CHECK (source_kind NOT IN ('zalo', 'whatsapp', 'telegram', 'gmail') OR source_account <> ''),
    CHECK (source_kind IN ('lark', 'zalo', 'whatsapp', 'telegram', 'gmail') OR source_account = '')
) STRICT;

INSERT INTO todos (id, revision, title, notes, done_when, draft, due_kind, due_date, due_zone, due_at, overdue_at,
                   assignee_kind, assignee, state, snoozed_until, source_kind, source_id, source_account,
                   source_quote, source_ref, created_by_kind, created_by, work_attempt, work_kind, work_id, work_bot,
                   work_started_at, approval_id, done_by_kind, done_by, recorded_by_kind, recorded_by, closed_how,
                   close_reason, evidence, closed_at, duplicate_of, idempotency_key, idempotency_hash, created_at,
                   updated_at, why_open, chat_id, passed_by, priority, priority_reason, project_id, not_passed)
SELECT id, revision, title, notes, done_when, draft, due_kind, due_date, due_zone, due_at, overdue_at,
       assignee_kind, assignee, state, snoozed_until, source_kind, source_id, source_account,
       source_quote, source_ref, created_by_kind, created_by, work_attempt, work_kind, work_id, work_bot,
       work_started_at, approval_id, done_by_kind, done_by, recorded_by_kind, recorded_by, closed_how,
       close_reason, evidence, closed_at, duplicate_of, idempotency_key, idempotency_hash, created_at,
       updated_at, why_open, chat_id, passed_by, priority, priority_reason, project_id, not_passed
FROM todos_kept;

CREATE UNIQUE INDEX todos_idempotency ON todos (idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX todos_state_due ON todos (state, overdue_at, created_at);
CREATE INDEX todos_duplicate_of ON todos (duplicate_of) WHERE duplicate_of IS NOT NULL;
CREATE INDEX todos_approval ON todos (approval_id) WHERE approval_id IS NOT NULL;
CREATE INDEX todos_attempt ON todos (work_attempt) WHERE work_attempt IS NOT NULL;
CREATE INDEX todos_work ON todos (work_kind, work_id) WHERE work_kind IS NOT NULL;
CREATE INDEX todos_chat ON todos (chat_id) WHERE chat_id IS NOT NULL;
CREATE INDEX todos_project ON todos (project_id) WHERE project_id IS NOT NULL;
-- 00239's partial index of the to-dos not closed, which the rebuild drops with the table (issue #1897).
CREATE INDEX todos_open_due ON todos (coalesce(due_at, 9223372036854775807), created_at, id)
    WHERE state NOT IN ('done', 'dropped', 'duplicate');

CREATE TABLE todo_events (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    todo_id    TEXT    NOT NULL REFERENCES todos (id) ON DELETE CASCADE,
    at         INTEGER NOT NULL,
    revision   INTEGER NOT NULL,
    actor_kind TEXT    NOT NULL CHECK (actor_kind IN ('owner', 'bot', 'system')),
    actor      TEXT    NOT NULL DEFAULT '',
    kind       TEXT    NOT NULL,
    before     TEXT    NOT NULL DEFAULT '{}',
    after      TEXT    NOT NULL DEFAULT '{}'
) STRICT;

INSERT INTO todo_events (id, todo_id, at, revision, actor_kind, actor, kind, before, after)
SELECT id, todo_id, at, revision, actor_kind, actor, kind, before, after FROM todo_events_kept;

CREATE INDEX todo_events_todo ON todo_events (todo_id, id);

INSERT INTO review_stall_todos (run_id, head_sha, pull_request, todo_id, long_report)
SELECT run_id, head_sha, pull_request, todo_id, long_report FROM review_stall_todos_kept;

DROP TABLE review_stall_todos_kept;
DROP TABLE todo_events_kept;
DROP TABLE todos_kept;

-- +goose Down


PRAGMA defer_foreign_keys = ON;

CREATE TABLE todos_kept AS SELECT * FROM todos
WHERE source_kind <> 'look'
  AND coalesce(duplicate_of, '') NOT IN (SELECT id FROM todos WHERE source_kind = 'look');
CREATE TABLE todo_events_kept AS SELECT * FROM todo_events WHERE todo_id IN (SELECT id FROM todos_kept);
CREATE TABLE review_stall_todos_kept AS SELECT * FROM review_stall_todos WHERE todo_id IN (SELECT id FROM todos_kept);

DROP INDEX todo_events_todo;
DROP TABLE todo_events;
DROP INDEX todos_idempotency;
DROP INDEX todos_state_due;
DROP INDEX todos_duplicate_of;
DROP INDEX todos_approval;
DROP INDEX todos_attempt;
DROP INDEX todos_work;
DROP INDEX todos_chat;
DROP INDEX todos_project;
DROP TABLE todos;

CREATE TABLE todos (
    id               TEXT    PRIMARY KEY,
    revision         INTEGER NOT NULL DEFAULT 1,
    title            TEXT    NOT NULL CHECK (length(title) BETWEEN 1 AND 300),
    notes            TEXT    NOT NULL DEFAULT '' CHECK (length(notes) <= 20000),
    done_when        TEXT    NOT NULL DEFAULT '' CHECK (length(done_when) <= 1000),
    -- The reply drafted for the owner to send himself.
    draft            TEXT    NOT NULL DEFAULT '' CHECK (length(draft) <= 20000),
    due_kind         TEXT    NOT NULL DEFAULT 'none' CHECK (due_kind IN ('none', 'unknown', 'date', 'instant')),
    due_date         TEXT,
    due_zone         TEXT,
    due_at           INTEGER,
    overdue_at       INTEGER,
    assignee_kind    TEXT    NOT NULL DEFAULT 'me' CHECK (assignee_kind IN ('me', 'person', 'bot', 'unknown')),
    assignee         TEXT    NOT NULL DEFAULT '' CHECK (length(assignee) <= 100),
    state            TEXT    NOT NULL
        CHECK (state IN ('proposed', 'open', 'doing', 'review', 'done', 'dropped', 'duplicate')),
    snoozed_until    INTEGER,
    -- owner: by hand; chat: source_id is the chat; routine: source_id is the Routine's run; lark, zalo, whatsapp,
    -- telegram: a chat of the owner's own account there, source_id the chat's id at the service and source_ref the
    -- message (lark_message, zalo_message, whatsapp_message, telegram_message); gmail: a thread of the owner's
    -- Gmail, source_id the thread's id and source_ref the mail (mail); meeting: a meeting he recorded, source_id the
    -- meeting and source_ref, when the action has one, its line (meeting_line). source_account is the owner's
    -- Connection the chat or thread is in: set for zalo, whatsapp, telegram and gmail; optional for lark; never for a
    -- meeting, which is the control plane's own. github: a call of the owner's GitHub App on an issue or pull request
    -- (issue #1232), source_id its owner/name#number in lower case and source_ref the first call (url). account: a
    -- problem the control plane found with the owner's subscription accounts (issue #1414), source_id what it is
    -- about, such as a ChatGPT workspace (codex:<external_id>).
    source_kind      TEXT    NOT NULL
        CHECK (source_kind IN ('owner', 'chat', 'routine', 'lark', 'zalo', 'whatsapp', 'telegram', 'gmail', 'meeting',
                               'github', 'account')),
    source_id        TEXT    NOT NULL DEFAULT '',
    source_account   TEXT    NOT NULL DEFAULT '',
    source_quote     TEXT    NOT NULL DEFAULT '' CHECK (length(source_quote) <= 2000),
    source_ref       TEXT,
    created_by_kind  TEXT    NOT NULL CHECK (created_by_kind IN ('owner', 'bot', 'system')),
    created_by       TEXT    NOT NULL DEFAULT '',
    work_attempt     TEXT,
    work_kind        TEXT    CHECK (work_kind IN ('chat', 'run')),
    work_id          TEXT,
    work_bot         TEXT,
    work_started_at  INTEGER,
    approval_id      TEXT,
    done_by_kind     TEXT    CHECK (done_by_kind IN ('me', 'person', 'bot')),
    done_by          TEXT,
    recorded_by_kind TEXT    CHECK (recorded_by_kind IN ('owner', 'bot', 'system')),
    recorded_by      TEXT,
    closed_how       TEXT    CHECK (closed_how IN ('hand', 'bot', 'ai', 'time')),
    close_reason     TEXT    NOT NULL DEFAULT '' CHECK (length(close_reason) <= 2000),
    evidence         TEXT    NOT NULL DEFAULT '[]',
    closed_at        INTEGER,
    duplicate_of     TEXT    REFERENCES todos (id),
    idempotency_key  TEXT,
    idempotency_hash TEXT,
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL,
    why_open         TEXT    CHECK (why_open IN ('asked_directly', 'promised', 'waiting')),
    chat_id          TEXT,
    passed_by        TEXT,
    priority         INTEGER NOT NULL DEFAULT 0 CHECK (priority BETWEEN 0 AND 4),
    priority_reason  TEXT    NOT NULL DEFAULT '' CHECK (length(priority_reason) <= 300),
    project_id       TEXT    REFERENCES departments (id) ON DELETE SET NULL,
    not_passed       TEXT    CHECK (not_passed IS NULL OR length(not_passed) > 0),
    CHECK ((due_kind IN ('none', 'unknown') AND due_date IS NULL AND due_zone IS NULL AND due_at IS NULL
            AND overdue_at IS NULL)
        OR (due_kind = 'date' AND due_date IS NOT NULL AND due_zone IS NOT NULL AND due_at IS NOT NULL
            AND overdue_at IS NOT NULL)
        OR (due_kind = 'instant' AND due_date IS NULL AND due_zone IS NOT NULL AND due_at IS NOT NULL
            AND overdue_at = due_at)),
    CHECK ((assignee_kind IN ('me', 'unknown')) = (assignee = '')),
    CHECK (snoozed_until IS NULL OR state IN ('proposed', 'open')),
    CHECK ((state IN ('doing', 'review')) = (work_attempt IS NOT NULL AND work_kind IS NOT NULL
        AND work_id IS NOT NULL AND work_bot IS NOT NULL AND work_started_at IS NOT NULL)),
    CHECK ((work_attempt IS NULL) = (work_kind IS NULL) AND (work_kind IS NULL) = (work_id IS NULL)
        AND (work_kind IS NULL) = (work_bot IS NULL) AND (work_kind IS NULL) = (work_started_at IS NULL)),
    CHECK ((state = 'review') = (approval_id IS NOT NULL)),
    CHECK ((state = 'duplicate') = (duplicate_of IS NOT NULL)),
    CHECK (duplicate_of IS NULL OR duplicate_of <> id),
    CHECK ((state IN ('done', 'dropped', 'duplicate')) = (closed_at IS NOT NULL)),
    CHECK (state = 'done' OR done_by_kind IS NULL),
    CHECK ((source_kind = 'owner') = (source_id = '')),
    CHECK (source_kind NOT IN ('lark', 'zalo', 'whatsapp', 'telegram', 'gmail', 'github') OR source_ref IS NOT NULL),
    CHECK (source_kind NOT IN ('zalo', 'whatsapp', 'telegram', 'gmail') OR source_account <> ''),
    CHECK (source_kind IN ('lark', 'zalo', 'whatsapp', 'telegram', 'gmail') OR source_account = '')
) STRICT;

INSERT INTO todos (id, revision, title, notes, done_when, draft, due_kind, due_date, due_zone, due_at, overdue_at,
                   assignee_kind, assignee, state, snoozed_until, source_kind, source_id, source_account,
                   source_quote, source_ref, created_by_kind, created_by, work_attempt, work_kind, work_id, work_bot,
                   work_started_at, approval_id, done_by_kind, done_by, recorded_by_kind, recorded_by, closed_how,
                   close_reason, evidence, closed_at, duplicate_of, idempotency_key, idempotency_hash, created_at,
                   updated_at, why_open, chat_id, passed_by, priority, priority_reason, project_id, not_passed)
SELECT id, revision, title, notes, done_when, draft, due_kind, due_date, due_zone, due_at, overdue_at,
       assignee_kind, assignee, state, snoozed_until, source_kind, source_id, source_account,
       source_quote, source_ref, created_by_kind, created_by, work_attempt, work_kind, work_id, work_bot,
       work_started_at, approval_id, done_by_kind, done_by, recorded_by_kind, recorded_by, closed_how,
       close_reason, evidence, closed_at, duplicate_of, idempotency_key, idempotency_hash, created_at,
       updated_at, why_open, chat_id, passed_by, priority, priority_reason, project_id, not_passed
FROM todos_kept;

CREATE UNIQUE INDEX todos_idempotency ON todos (idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX todos_state_due ON todos (state, overdue_at, created_at);
CREATE INDEX todos_duplicate_of ON todos (duplicate_of) WHERE duplicate_of IS NOT NULL;
CREATE INDEX todos_approval ON todos (approval_id) WHERE approval_id IS NOT NULL;
CREATE INDEX todos_attempt ON todos (work_attempt) WHERE work_attempt IS NOT NULL;
CREATE INDEX todos_work ON todos (work_kind, work_id) WHERE work_kind IS NOT NULL;
CREATE INDEX todos_chat ON todos (chat_id) WHERE chat_id IS NOT NULL;
CREATE INDEX todos_project ON todos (project_id) WHERE project_id IS NOT NULL;
-- 00239's partial index of the to-dos not closed, which the rebuild drops with the table (issue #1897).
CREATE INDEX todos_open_due ON todos (coalesce(due_at, 9223372036854775807), created_at, id)
    WHERE state NOT IN ('done', 'dropped', 'duplicate');

CREATE TABLE todo_events (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    todo_id    TEXT    NOT NULL REFERENCES todos (id) ON DELETE CASCADE,
    at         INTEGER NOT NULL,
    revision   INTEGER NOT NULL,
    actor_kind TEXT    NOT NULL CHECK (actor_kind IN ('owner', 'bot', 'system')),
    actor      TEXT    NOT NULL DEFAULT '',
    kind       TEXT    NOT NULL,
    before     TEXT    NOT NULL DEFAULT '{}',
    after      TEXT    NOT NULL DEFAULT '{}'
) STRICT;

INSERT INTO todo_events (id, todo_id, at, revision, actor_kind, actor, kind, before, after)
SELECT id, todo_id, at, revision, actor_kind, actor, kind, before, after FROM todo_events_kept;

CREATE INDEX todo_events_todo ON todo_events (todo_id, id);

INSERT INTO review_stall_todos (run_id, head_sha, pull_request, todo_id, long_report)
SELECT run_id, head_sha, pull_request, todo_id, long_report FROM review_stall_todos_kept;

DROP TABLE review_stall_todos_kept;
DROP TABLE todo_events_kept;
DROP TABLE todos_kept;

DROP TABLE look_runs;
DROP TABLE bot_look_around;
