-- +goose Up
-- Issue #1424: a used-up OpenCode Go allowance rests only the key's paid models; its free models are still served.
-- Until now the gateway wrote that every Go model waits until the allowance's reset, and a Dispatch that failed on a
-- free model kept that reset, which placement holds its Task by (orchestration gatewayCoolingUntil). Neither can tell a
-- free model from a paid one, as the prices are the gateway's, read from Go's list: every Go model's wait still to
-- come is forgotten once. A paid model is then tried again under the resting key, which the gateway refuses at once
-- without asking Go, and its wait is written again.
DELETE FROM gateway_model_cooling WHERE model LIKE 'opencode-go/%';

UPDATE dispatches SET resets_at = NULL
WHERE model LIKE 'opencode-go/%' AND failure_class = 'rate_limited'
  AND resets_at > CAST(strftime('%s', 'now') AS INTEGER) * 1000;

-- +goose Down
-- The waits forgotten are not brought back: the gateway writes them again when it refuses.
SELECT 1;
