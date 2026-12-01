-- +goose Up
-- A message a Channel takes is kept with what the service sent before any work is done on it, and stays pending until
-- it is handled, so a restart in between handles it at the next start instead of losing it (issue #1171; OpenClaw's
-- durable receive journal, src/channels/message/durable-receive.ts). payload is the message while it is pending and
-- NULL once it is done. Every row before this migration was handled when it was taken, so each is done: none is
-- handled again.
ALTER TABLE channel_messages ADD COLUMN payload TEXT;

-- +goose Down
-- A message still pending is taken as done: the code before has no way to handle it.
ALTER TABLE channel_messages DROP COLUMN payload;
