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

-- name: DeleteSubscriptionLimitReadingsBefore :execrows
DELETE FROM subscription_limit_readings WHERE read_at < ?;
