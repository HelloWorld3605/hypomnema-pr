-- When a chat's last model turn finished (issue #1928): separate from chats.updated_at, which advances on incoming
-- user messages before coordinator.deliver runs. NULL until a turn settles, so existing chats without a recorded turn
-- end do not trigger idle compaction (as OpenClaw's cache-ttl.ts treats no marker as no clock).

-- +goose Up
ALTER TABLE chats ADD COLUMN last_turn_at INTEGER;

-- +goose Down
ALTER TABLE chats DROP COLUMN last_turn_at;
