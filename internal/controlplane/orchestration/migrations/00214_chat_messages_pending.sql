-- +goose Up
-- The messages that wait for pi, so that ChatsWithUndelivered reads them alone instead of all of chat_messages on
-- every wake of the coordinator (issue #1521). pi's replies and tool lines keep delivered_at empty for good, so
-- delivered_at IS NULL alone would hold most of the table. The condition is the query's own (queries/chats.sql):
-- changed in one place only, the index is no longer used.
CREATE INDEX chat_messages_pending ON chat_messages (chat_id)
WHERE delivered_at IS NULL AND (role = 'owner' OR event_seq IS NOT NULL OR to_coordinator = 1);

-- +goose Down
DROP INDEX chat_messages_pending;
