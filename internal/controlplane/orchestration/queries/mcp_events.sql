-- name: SetConnectionEvents :execrows
UPDATE connections SET events = @events, updated_at = @now WHERE integration = @integration AND label = @label;

-- name: ListMCPEventCursors :many
SELECT name, cursor FROM mcp_event_cursors WHERE label = @label AND binding = @binding ORDER BY name;

-- name: UpsertMCPEventCursor :exec
INSERT INTO mcp_event_cursors (label, binding, name, cursor, updated_at)
VALUES (@label, @binding, @name, @cursor, @now)
ON CONFLICT (label, name) DO UPDATE SET binding = excluded.binding, cursor = excluded.cursor,
                                        updated_at = excluded.updated_at;

-- name: DeleteMCPEventCursor :exec
DELETE FROM mcp_event_cursors WHERE label = @label AND name = @name;

-- name: DeleteMCPEventCursorsOf :exec
DELETE FROM mcp_event_cursors WHERE label = @label;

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
