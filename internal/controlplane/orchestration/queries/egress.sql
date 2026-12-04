-- The egress pool (issue #1825): one switch per provider, the nodes in the pool, each subscription account's
-- sticky binding, the account's history of it, and the per-provider node cooldowns.

-- name: GetEgressProvider :one
SELECT enabled FROM gateway_egress_providers WHERE provider = @provider;

-- name: ListEgressProviders :many
SELECT provider, enabled FROM gateway_egress_providers ORDER BY provider;

-- name: UpsertEgressProvider :exec
INSERT INTO gateway_egress_providers (provider, enabled, updated_at)
VALUES (@provider, @enabled, @now)
ON CONFLICT (provider) DO UPDATE SET enabled = excluded.enabled, updated_at = excluded.updated_at;

-- name: ListEgressNodes :many
-- Every node that still exists, with whether it may carry egress (a node without a row is in) and how many accounts
-- are bound to it.
SELECT n.id, n.name, n.status, coalesce(e.in_pool, 1) AS egress, n.last_seen_at,
       (SELECT count(*) FROM gateway_egress_bindings b WHERE b.node_id = n.id) AS bound
FROM nodes n
LEFT JOIN gateway_egress_nodes e ON e.node_id = n.id
WHERE n.status <> 'deleted'
ORDER BY n.name, n.id;

-- name: SetNodeEgress :exec
INSERT INTO gateway_egress_nodes (node_id, in_pool, updated_at)
VALUES (@id, @egress, @now)
ON CONFLICT (node_id) DO UPDATE SET in_pool = excluded.in_pool, updated_at = excluded.updated_at;

-- name: GetAccountEgress :one
SELECT a.id, a.runtime, a.status, b.node_id, coalesce(b.pinned, 0) AS pinned
FROM accounts a
LEFT JOIN gateway_egress_bindings b ON b.account_id = a.id
WHERE a.id = @id;

-- name: CountAccountsBoundPerNode :many
SELECT b.node_id AS node_id, count(*) AS accounts
FROM gateway_egress_bindings b
JOIN accounts a ON a.id = b.account_id
WHERE a.runtime = @runtime
GROUP BY b.node_id;

-- name: SetAccountEgress :exec
INSERT INTO gateway_egress_bindings (account_id, node_id, pinned, updated_at)
VALUES (@id, @node_id, @pinned, @now)
ON CONFLICT (account_id) DO UPDATE SET node_id = excluded.node_id, pinned = excluded.pinned,
    updated_at = excluded.updated_at;

-- name: DeleteAccountEgress :exec
DELETE FROM gateway_egress_bindings WHERE account_id = @id;

-- name: ListAccountsWithEgress :many
SELECT a.id, a.runtime, b.node_id, b.pinned
FROM gateway_egress_bindings b
JOIN accounts a ON a.id = b.account_id
WHERE a.runtime = @runtime
ORDER BY a.position, a.id;

-- name: InsertAccountEgressEvent :exec
INSERT INTO account_egress_events (id, account_id, runtime, node_id, previous_node_id, kind, at)
VALUES (@id, @account_id, @runtime, @node_id, @previous_node_id, @kind, @now);

-- name: ListAccountEgressEvents :many
SELECT id, account_id, runtime, node_id, previous_node_id, kind, at
FROM account_egress_events
WHERE account_id = @account_id
ORDER BY at DESC, id DESC
LIMIT @limit;

-- name: ListEgressCooldowns :many
SELECT provider, node_id, until, code, reason
FROM gateway_egress_cooldowns
WHERE provider = @provider AND until > @now
ORDER BY node_id;

-- name: UpsertEgressCooldown :exec
INSERT INTO gateway_egress_cooldowns (provider, node_id, until, code, reason)
VALUES (@provider, @node_id, @until, @code, @reason)
ON CONFLICT (provider, node_id) DO UPDATE
SET until = max(until, excluded.until),
    code = CASE WHEN excluded.until > until THEN excluded.code ELSE code END,
    reason = CASE WHEN excluded.until > until THEN excluded.reason ELSE reason END;

-- name: DeleteEgressCooldowns :exec
DELETE FROM gateway_egress_cooldowns WHERE until <= @now;

-- name: ListAllAccountEgress :many
-- Every account with a node, for the accounts page (issue #1825).
SELECT a.id, a.runtime, b.node_id, b.pinned
FROM gateway_egress_bindings b
JOIN accounts a ON a.id = b.account_id
ORDER BY a.id;

-- Antigravity through agy on nodes (issue #1867): one mode per Antigravity provider, agy when it has no row.

-- name: GetAntigravityMode :one
SELECT mode FROM gateway_antigravity_modes WHERE provider = @provider;

-- name: ListAntigravityModes :many
SELECT provider, mode FROM gateway_antigravity_modes ORDER BY provider;

-- name: UpsertAntigravityMode :exec
INSERT INTO gateway_antigravity_modes (provider, mode, updated_at)
VALUES (@provider, @mode, @now)
ON CONFLICT (provider) DO UPDATE SET mode = excluded.mode, updated_at = excluded.updated_at;
