-- Unified inline permission requests in chat (issue #2230): generalize connection_requests to carry capability kind
-- ('connection' | 'skill' | 'repo'), target, and optional display_label while keeping existing rows valid 'connection'
-- grants. SQLite cannot drop the length(integration) > 0 / length(label) > 0 CHECK constraints in place, so
-- connection_requests is rebuilt (no other table references connection_requests).

-- +goose Up
CREATE TABLE connection_requests_new (
    id            TEXT    NOT NULL PRIMARY KEY,
    bot_id        TEXT    NOT NULL REFERENCES bots (id),
    chat_id       TEXT    NOT NULL REFERENCES chats (id),
    kind          TEXT    NOT NULL DEFAULT 'connection' CHECK (kind IN ('connection', 'skill', 'repo')),
    target        TEXT    NOT NULL CHECK (length(target) > 0),
    display_label TEXT    NOT NULL DEFAULT '',
    integration   TEXT    NOT NULL DEFAULT '',
    label         TEXT    NOT NULL DEFAULT '',
    reason        TEXT    NOT NULL,
    turn          TEXT    NOT NULL,
    state         TEXT    NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'granted', 'declined', 'stale')),
    created_at    INTEGER NOT NULL,
    decided_at    INTEGER,
    CHECK (kind != 'connection' OR (length(integration) > 0 AND length(label) > 0))
) STRICT;

INSERT INTO connection_requests_new (
    id, bot_id, chat_id, kind, target, display_label, integration, label, reason, turn, state, created_at, decided_at
)
SELECT
    id, bot_id, chat_id, 'connection', integration || ':' || label, '', integration, label, reason, turn, state,
    created_at, decided_at
FROM connection_requests;

DROP TABLE connection_requests;
ALTER TABLE connection_requests_new RENAME TO connection_requests;

CREATE UNIQUE INDEX connection_requests_pending ON connection_requests (bot_id, chat_id, kind, target)
    WHERE state = 'pending';

CREATE INDEX connection_requests_chat ON connection_requests (chat_id, created_at);

-- +goose Down
CREATE TABLE connection_requests_old (
    id          TEXT    NOT NULL PRIMARY KEY,
    bot_id      TEXT    NOT NULL REFERENCES bots (id),
    chat_id     TEXT    NOT NULL REFERENCES chats (id),
    integration TEXT    NOT NULL CHECK (length(integration) > 0),
    label       TEXT    NOT NULL CHECK (length(label) > 0),
    reason      TEXT    NOT NULL,
    turn        TEXT    NOT NULL,
    state       TEXT    NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'granted', 'declined', 'stale')),
    created_at  INTEGER NOT NULL,
    decided_at  INTEGER
) STRICT;

INSERT INTO connection_requests_old (
    id, bot_id, chat_id, integration, label, reason, turn, state, created_at, decided_at
)
SELECT
    id, bot_id, chat_id, integration, label, reason, turn, state, created_at, decided_at
FROM connection_requests
WHERE kind = 'connection';

DROP TABLE connection_requests;
ALTER TABLE connection_requests_old RENAME TO connection_requests;

CREATE UNIQUE INDEX connection_requests_pending ON connection_requests (bot_id, chat_id, integration, label)
    WHERE state = 'pending';

CREATE INDEX connection_requests_chat ON connection_requests (chat_id, created_at);
