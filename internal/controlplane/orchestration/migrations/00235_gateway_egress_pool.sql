-- Nodes as an egress pool for the model gateway (issue #1825): one switch per provider, a sticky binding of each
-- subscription account to a node, and per-provider node cooldowns for the free providers. The per-provider switch
-- follows 9router-go's provider setting (internal/db/settings.go:112-124); a bound connection never silently goes
-- direct (internal/db/proxyPools.go:18-28); cooldowns are keyed by provider AND egress, as 9router-go keeps them
-- (internal/handlers/chat/proxy_cooldown.go), so one provider's refusal cannot shrink another's pool.
--
-- The bindings and the node flags are tables of their own rather than columns of accounts and nodes: a migration test
-- opens the schema at an earlier revision and calls the service, and a column added there would make every
-- `SELECT *` of those tables fail against it.

-- +goose Up
-- The owner may leave a node out of the egress pool (owner, 2026-12-04); a node without a row is in it.
CREATE TABLE gateway_egress_nodes (
    node_id    TEXT    NOT NULL PRIMARY KEY REFERENCES nodes (id) ON DELETE CASCADE,
    in_pool    INTEGER NOT NULL CHECK (in_pool IN (0, 1)),
    updated_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

-- The node an account's requests leave through, and whether the owner fixed it by hand: an automatic assignment
-- never moves a pinned account.
CREATE TABLE gateway_egress_bindings (
    account_id TEXT    NOT NULL PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
    node_id    TEXT    NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    pinned     INTEGER NOT NULL DEFAULT 0 CHECK (pinned IN (0, 1)),
    updated_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

CREATE INDEX gateway_egress_bindings_node ON gateway_egress_bindings (node_id);

-- One switch per provider, off until the owner turns it on.
CREATE TABLE gateway_egress_providers (
    provider   TEXT    NOT NULL PRIMARY KEY REFERENCES providers (name) ON DELETE CASCADE,
    enabled    INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    updated_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

-- A node parked for one provider after that provider refused its egress: kept here rather than in memory so a
-- control-plane restart does not forget a six-hour OpenCode park (inference; 9router-go keeps it in memory).
CREATE TABLE gateway_egress_cooldowns (
    provider TEXT    NOT NULL REFERENCES providers (name) ON DELETE CASCADE,
    node_id  TEXT    NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    until    INTEGER NOT NULL,
    code     TEXT    NOT NULL DEFAULT '',
    reason   TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (provider, node_id)
) STRICT, WITHOUT ROWID;

-- The account's history of where its egress went (issue #1825, the rebind row): bound, rebound or unbound, with the
-- node it left and when. A binding deleted for the switch going off says unbound too.
CREATE TABLE account_egress_events (
    id               TEXT    NOT NULL PRIMARY KEY,
    account_id       TEXT    NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    runtime          TEXT    NOT NULL,
    node_id          TEXT REFERENCES nodes (id),
    previous_node_id TEXT REFERENCES nodes (id),
    kind             TEXT    NOT NULL CHECK (kind IN ('bound', 'rebound', 'unbound')),
    at               INTEGER NOT NULL
) STRICT;

CREATE INDEX account_egress_events_account ON account_egress_events (account_id, at DESC);

-- +goose Down
DROP INDEX account_egress_events_account;
DROP TABLE account_egress_events;
DROP TABLE gateway_egress_cooldowns;
DROP TABLE gateway_egress_providers;
DROP INDEX gateway_egress_bindings_node;
DROP TABLE gateway_egress_bindings;
DROP TABLE gateway_egress_nodes;
