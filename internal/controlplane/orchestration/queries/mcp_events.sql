-- name: SetConnectionEvents :execrows
UPDATE connections SET events = @events, updated_at = @now WHERE integration = @integration AND label = @label;

-- name: ListMCPEventSubscriptions :many
SELECT name, cursor FROM mcp_event_subscriptions WHERE binding = @binding ORDER BY name;

-- name: UpsertMCPEventSubscription :exec
INSERT INTO mcp_event_subscriptions (label, binding, name, cursor, updated_at)
VALUES (@label, @binding, @name, @cursor, @now)
ON CONFLICT (binding, name) DO UPDATE SET cursor = excluded.cursor, updated_at = excluded.updated_at;

-- name: DeleteMCPEventSubscription :exec
DELETE FROM mcp_event_subscriptions WHERE binding = @binding AND name = @name;

-- name: DeleteMCPEventSubscriptionsOfBinding :exec
DELETE FROM mcp_event_subscriptions WHERE binding = @binding;

-- name: DeleteMCPEventDeliveriesOfBinding :exec
DELETE FROM mcp_event_deliveries WHERE binding = @binding;

-- name: DeleteMCPEventSubscriptionsOf :exec
DELETE FROM mcp_event_subscriptions WHERE label = @label;

-- name: DeleteMCPEventDeliveriesOf :exec
DELETE FROM mcp_event_deliveries WHERE label = @label;

-- name: CountMCPEventWakesSince :one
SELECT COUNT(*) FROM mcp_event_deliveries WHERE binding = @binding AND woke = 1 AND received_at >= @since;

-- name: CountMCPEventsSkippedSinceWake :one
SELECT COUNT(*) FROM mcp_event_deliveries AS d
WHERE d.binding = @binding AND d.woke = 0
  AND d.rowid > COALESCE((SELECT MAX(w.rowid) FROM mcp_event_deliveries AS w
                          WHERE w.binding = d.binding AND w.woke = 1), 0);

-- name: InsertMCPEventDelivery :execrows
INSERT INTO mcp_event_deliveries (label, binding, name, event_id, received_at, woke)
VALUES (@label, @binding, @name, @event_id, @now, @woke)
ON CONFLICT (binding, name, event_id) DO NOTHING;

-- name: PruneMCPEventDeliveries :exec
DELETE FROM mcp_event_deliveries WHERE binding = @binding AND received_at < @before;
