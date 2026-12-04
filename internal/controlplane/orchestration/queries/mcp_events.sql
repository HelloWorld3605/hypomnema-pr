-- name: SetConnectionEvents :execrows
UPDATE connections SET events = @events, updated_at = @now WHERE integration = @integration AND label = @label;

-- name: ListMCPEventSubscriptionsOf :many
SELECT binding, name, cursor FROM mcp_event_subscriptions WHERE label = @label ORDER BY binding, name;

-- name: UpsertMCPEventSubscription :exec
INSERT INTO mcp_event_subscriptions (label, binding, name, cursor, updated_at)
VALUES (@label, @binding, @name, @cursor, @now)
ON CONFLICT (binding, name) DO UPDATE SET cursor = excluded.cursor, updated_at = excluded.updated_at;

-- name: DeleteMCPEventSubscription :exec
DELETE FROM mcp_event_subscriptions WHERE binding = @binding AND name = @name;

-- name: DeleteMCPEventSubscriptionsOf :exec
DELETE FROM mcp_event_subscriptions WHERE label = @label;

-- name: CountMCPEventWakesSince :one
SELECT COUNT(*) FROM mcp_event_deliveries
WHERE label = @label AND bot = @bot AND woke = 1 AND received_at >= @since;

-- name: CountMCPEventsSkippedSinceWake :one
SELECT COUNT(*) FROM mcp_event_deliveries AS d
WHERE d.label = @label AND d.bot = @bot AND d.woke = 0
  AND d.rowid > COALESCE((SELECT MAX(w.rowid) FROM mcp_event_deliveries AS w
                          WHERE w.label = d.label AND w.bot = d.bot AND w.woke = 1), 0);

-- name: InsertMCPEventDelivery :execrows
INSERT INTO mcp_event_deliveries (label, bot, name, event_id, received_at, woke)
VALUES (@label, @bot, @name, @event_id, @now, @woke)
ON CONFLICT (label, bot, name, event_id) DO NOTHING;

-- name: PruneMCPEventDeliveries :exec
DELETE FROM mcp_event_deliveries WHERE received_at < @before;
