-- MCP Events, webhook delivery (issue #1772, decision 20). A remote MCP server's Connection gets the owner's switch
-- for its events, off until he turns it on, as Hermes turns them on per server (tools/mcp/events.py:4-5, `events:
-- true`) and fast-agent wakes an agent only when the user opts in (fast_agent/mcp/events_subscriptions.py:195-196).
--
-- mcp_event_subscriptions keeps each subscription the control plane made: a server's event type at one callback
-- binding, the random part of the address a Bot's events are delivered to (one binding a Bot, as OpenClaw binds a
-- subscription to its automation, extensions/mcp-events/src/state.ts:4-30, and Hermes a route to its destination,
-- events.py:342-388). It keeps the name whether or not the type replays, so a removal after a restart still ends
-- it, and the cursor the next subscribe resumes from, NULL for a type without replay: the client owns it
-- (events.mdx, "Cursor Lifecycle"), and OpenClaw and Hermes keep it across a restart (state.ts:21-23, events.py:116-173).
--
-- mcp_event_deliveries keeps each event delivered, by its binding (so, its Bot), its type and the server's eventId, which the
-- receiver deduplicates on (events.mdx, "Webhook event delivery": scoped to the subscription; OpenClaw http.ts:143
-- keys its queue on the binding and the eventId), and whether it woke the Bots: the rate limit counts the wake-ups of
-- the last hour from it. Rows older than the replay window are pruned as events arrive.

-- +goose Up
ALTER TABLE connections ADD COLUMN events INTEGER NOT NULL DEFAULT 0 CHECK (events IN (0, 1));

CREATE TABLE mcp_event_subscriptions (
    label      TEXT    NOT NULL,
    binding    TEXT    NOT NULL,
    name       TEXT    NOT NULL,
    cursor     TEXT,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (binding, name)
);

CREATE INDEX mcp_event_subscriptions_by_label ON mcp_event_subscriptions (label);

CREATE TABLE mcp_event_deliveries (
    label       TEXT    NOT NULL,
    binding     TEXT    NOT NULL,
    name        TEXT    NOT NULL,
    event_id    TEXT    NOT NULL,
    received_at INTEGER NOT NULL,
    woke        INTEGER NOT NULL CHECK (woke IN (0, 1)),
    PRIMARY KEY (binding, name, event_id)
);

CREATE INDEX mcp_event_deliveries_by_time ON mcp_event_deliveries (binding, received_at);

-- +goose Down
DROP INDEX mcp_event_deliveries_by_time;
DROP TABLE mcp_event_deliveries;
DROP INDEX mcp_event_subscriptions_by_label;
DROP TABLE mcp_event_subscriptions;
ALTER TABLE connections DROP COLUMN events;
