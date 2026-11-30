-- When each gateway key was last used (issue #1592, part of #1512): the keys page and every ListKeys read the latest
-- request of each key. With the index on key_id alone, that read looked every request up in the table (516 MiB at
-- 131k requests); with created_at in the index it reads the index alone. The index keeps its name and still serves
-- the lookups by key_id of 00097 (the foreign key, a revoked key's clean-up and the answered models).

-- +goose Up
DROP INDEX gateway_usage_key;
CREATE INDEX gateway_usage_key ON gateway_usage (key_id, created_at);

-- +goose Down
DROP INDEX gateway_usage_key;
CREATE INDEX gateway_usage_key ON gateway_usage (key_id);
