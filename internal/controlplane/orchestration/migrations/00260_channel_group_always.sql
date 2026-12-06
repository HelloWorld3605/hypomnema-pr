-- A group a Channel answers in may answer every message, not only one that mentions the bot or replies to it (issue
-- #2153): OpenClaw's per-group requireMention false and its /activation always (docs/channels/groups.md:671-676),
-- Hermes' free_response_chats (gateway/platforms/whatsapp_common.py:266). Off by default: a group answers a mention.

-- +goose Up
ALTER TABLE channel_groups ADD COLUMN always INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE channel_groups DROP COLUMN always;
