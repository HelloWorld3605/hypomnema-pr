-- name: GetOpenAlertingFinding :one
SELECT * FROM alerting_findings
WHERE source = @source AND subject = @subject AND rule = @rule AND state <> 'resolved';

-- name: GetAlertingFinding :one
SELECT * FROM alerting_findings WHERE id = @id;

-- name: InsertAlertingFinding :exec
INSERT INTO alerting_findings (id, source, subject, rule, title, severity, labels, blocks, state, starts_at,
                               last_seen_at, state_changed_at)
VALUES (@id, @source, @subject, @rule, @title, @severity, @labels, @blocks, @state, @now, @now, @now);

-- name: UpdateOpenAlertingFinding :exec
-- What the condition looks like now; its state and its times but the last seen stay.
UPDATE alerting_findings
SET title = @title, severity = @severity, labels = @labels, blocks = @blocks, last_seen_at = @now
WHERE id = @id AND state <> 'resolved';

-- name: SetAlertingFindingState :execrows
-- A guarded move between the open states: nothing changes unless the finding is still in the state the caller read.
UPDATE alerting_findings SET state = @to_state, state_changed_at = @now
WHERE id = @id AND state = @from_state AND @to_state <> 'resolved';

-- name: ResolveAlertingFinding :execrows
UPDATE alerting_findings SET state = 'resolved', ends_at = CAST(@now AS INTEGER), state_changed_at = @now
WHERE id = @id AND state <> 'resolved';

-- name: RecordAlertingNotice :execrows
UPDATE alerting_findings SET notified_at = CAST(@now AS INTEGER), notified_severity = CAST(@severity AS TEXT) WHERE id = @id;

-- name: ListOpenAlertingFindings :many
-- An empty source matches every source. The oldest first.
SELECT * FROM alerting_findings
WHERE state <> 'resolved' AND (CAST(@source AS TEXT) = '' OR source = @source)
ORDER BY starts_at, id;

-- name: ListRecentAlertingFindings :many
-- Open and resolved findings, the newest first. An empty source matches every source.
SELECT * FROM alerting_findings
WHERE CAST(@source AS TEXT) = '' OR source = @source
ORDER BY starts_at DESC, id DESC
LIMIT @max_rows;

-- name: UpsertAlertingCost :exec
-- A fresh answer replaces the day's row and clears its stale mark.
INSERT INTO alerting_costs (source, day, service, amount, unit, read_at, stale)
VALUES (@source, @day, @service, @amount, @unit, @now, 0)
ON CONFLICT (source, day, service) DO UPDATE
SET amount = excluded.amount, unit = excluded.unit, read_at = excluded.read_at, stale = 0;

-- name: ListAlertingCosts :many
-- The rows of the days from first_day to last_day, both included.
SELECT * FROM alerting_costs
WHERE source = @source AND day >= @first_day AND day <= @last_day
ORDER BY day, service;

-- name: LatestAlertingCostDay :one
-- The last day stored for a source; an empty day for none.
SELECT CAST(COALESCE(MAX(day), '') AS TEXT) AS day FROM alerting_costs WHERE source = @source;

-- name: MarkAlertingCostsStale :execrows
UPDATE alerting_costs SET stale = 1
WHERE source = @source AND day >= @first_day AND day <= @last_day AND stale = 0;

-- name: GetAlertingSource :one
SELECT * FROM alerting_sources WHERE name = @name;

-- name: ListAlertingSources :many
SELECT * FROM alerting_sources ORDER BY name;

-- name: UpsertAlertingSource :exec
-- The owner's settings of a source; its counters stay, but the end of its last read belongs to the Connection it
-- read: another Connection starts with none.
INSERT INTO alerting_sources (name, enabled, connection, bot_id, created_at, updated_at)
VALUES (@name, @enabled, @connection, @bot, @now, @now)
ON CONFLICT (name) DO UPDATE
SET enabled = excluded.enabled, connection = excluded.connection, bot_id = excluded.bot_id,
    last_collected_at = CASE WHEN connection = excluded.connection THEN last_collected_at END,
    updated_at = excluded.updated_at;

-- name: TakeAlertingPaidRequest :execrows
-- Counts one paid request on day when fewer than max_requests were made that day; a later day starts at one, and an
-- earlier day than the one counted is refused, so the count never goes back to a day already past.
UPDATE alerting_sources
SET paid_requests = CASE WHEN paid_day = @day THEN paid_requests + 1 ELSE 1 END, paid_day = @day
WHERE name = @name AND (paid_day < @day OR (paid_day = @day AND paid_requests < @max_requests))
  AND @max_requests > 0;

-- name: TakeAlertingWake :execrows
-- Records a Bot's wake-up when the last was at or before not_after, or there was none.
UPDATE alerting_sources SET last_woke_at = CAST(@now AS INTEGER)
WHERE name = @name AND (last_woke_at IS NULL OR last_woke_at <= CAST(@not_after AS INTEGER));

-- name: RecordAlertingCollected :execrows
-- Only while the source still reads the Connection the read was of.
UPDATE alerting_sources SET last_collected_at = CAST(@at AS INTEGER) WHERE name = @name AND connection = @connection;
