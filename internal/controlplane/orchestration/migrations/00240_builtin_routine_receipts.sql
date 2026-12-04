-- Built-in Routine provisioning and release-update tracking (issue #1814): each built-in Routine carries its
-- stable key (unique per Bot when set) and the SHA-256 of the last release prompt applied to it; a receipt in
-- builtin_routine_receipts records that it was provisioned once so deleting it is respected across restarts
-- (OpenClaw heartbeat.md:55-58).

-- +goose Up
ALTER TABLE routines ADD COLUMN builtin_key TEXT;
ALTER TABLE routines ADD COLUMN builtin_prompt_hash TEXT NOT NULL DEFAULT '';

CREATE UNIQUE INDEX routines_bot_builtin_key ON routines (bot_id, builtin_key) WHERE builtin_key IS NOT NULL;

CREATE TABLE builtin_routine_receipts (
    bot_id       TEXT    NOT NULL REFERENCES bots (id) ON DELETE CASCADE,
    builtin_key  TEXT    NOT NULL,
    applied_hash TEXT    NOT NULL,
    applied_at   INTEGER NOT NULL,
    PRIMARY KEY (bot_id, builtin_key)
) STRICT;

-- +goose Down
DROP TABLE builtin_routine_receipts;
DROP INDEX routines_bot_builtin_key;
ALTER TABLE routines DROP COLUMN builtin_prompt_hash;
ALTER TABLE routines DROP COLUMN builtin_key;
