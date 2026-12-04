-- name: InsertSubscriptionLimitChange :exec
INSERT INTO subscription_limit_readings (account_id, window_name, used_percent, resets_at, read_at)
SELECT sqlc.arg(account_id), sqlc.arg(window_name), sqlc.arg(used_percent), sqlc.narg(resets_at), sqlc.arg(read_at)
WHERE NOT EXISTS (
    SELECT 1
    FROM (
        SELECT used_percent, resets_at
        FROM subscription_limit_readings
        WHERE account_id = sqlc.arg(account_id) AND window_name = sqlc.arg(window_name)
        ORDER BY read_at DESC, rowid DESC
        LIMIT 1
    ) AS previous
    WHERE previous.used_percent = sqlc.arg(used_percent)
      AND (previous.resets_at IS sqlc.narg(resets_at)
           OR abs(previous.resets_at - sqlc.narg(resets_at)) <= CAST(sqlc.arg(reset_tolerance_ms) AS INTEGER))
);

-- name: UpdateSubscriptionLimitChange :execrows
UPDATE subscription_limit_readings
SET resets_at = sqlc.narg(resets_at)
WHERE subscription_limit_readings.rowid = (
    SELECT latest.rowid
    FROM subscription_limit_readings AS latest
    WHERE latest.account_id = sqlc.arg(account_id) AND latest.window_name = sqlc.arg(window_name)
    ORDER BY latest.read_at DESC, latest.rowid DESC
    LIMIT 1
)
  AND subscription_limit_readings.used_percent = sqlc.arg(used_percent)
  AND subscription_limit_readings.resets_at < sqlc.narg(resets_at)
  AND abs(subscription_limit_readings.resets_at - sqlc.narg(resets_at)) <= CAST(sqlc.arg(reset_tolerance_ms) AS INTEGER);

-- name: ClearExhaustedSubscriptionLimitWindow :exec
INSERT INTO subscription_limit_readings (account_id, window_name, used_percent, resets_at, read_at)
SELECT sqlc.arg(account_id), sqlc.arg(window_name), -1, NULL, sqlc.arg(read_at)
WHERE EXISTS (
    SELECT 1
    FROM (
        SELECT used_percent, resets_at
        FROM subscription_limit_readings
        WHERE account_id = sqlc.arg(account_id) AND window_name = sqlc.arg(window_name)
        ORDER BY read_at DESC, rowid DESC
        LIMIT 1
    ) AS previous
    WHERE previous.used_percent >= 100
      AND previous.resets_at IS NOT NULL
      AND previous.resets_at > sqlc.arg(read_at)
);

-- name: LatestSubscriptionLimitReadings :many
WITH ranked AS (
    SELECT account_id, window_name, used_percent, resets_at, read_at,
           ROW_NUMBER() OVER (PARTITION BY account_id, window_name ORDER BY read_at DESC, rowid DESC) AS rn
    FROM subscription_limit_readings
)
SELECT account_id, window_name, used_percent, resets_at, read_at
FROM ranked
WHERE rn = 1
ORDER BY account_id, window_name;

-- name: DeleteSubscriptionLimitReadingsBefore :execrows
DELETE FROM subscription_limit_readings WHERE read_at < ?;
