-- The reasoning effort a request asked for (issue #2174), read from its body (reasoning_effort, reasoning.effort or
-- output_config.effort), else the level an Antigravity variant's name states. NULL when the request gave none, and for
-- every row before this column, which the Usage page shows as a dash. The daily ledger keeps no effort.

-- +goose Up
ALTER TABLE gateway_usage ADD COLUMN effort TEXT;

-- +goose Down
ALTER TABLE gateway_usage DROP COLUMN effort;
