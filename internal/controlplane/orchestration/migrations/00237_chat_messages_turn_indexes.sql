-- +goose Up
-- Indexes for ChatDeliveryStamp and LastTurnInput so neither scans a chat's whole history (issue #1790).
--
-- chat_messages_delivered indexes only delivered rows (pi's replies and tool lines keep delivered_at NULL) in
-- delivery order: ChatDeliveryStamp reads the first entry as a covering index lookup, and LastTurnInput reads
-- the latest delivered turn input without a temp B-tree sort.
CREATE INDEX chat_messages_delivered ON chat_messages (chat_id, delivered_at DESC, seq DESC)
WHERE delivered_at IS NOT NULL;

-- chat_messages_non_owner_turn indexes only rows that clear a chat's owner_only mark in LastTurnInput.
-- The WHERE condition is the query's own (queries/chats.sql): changed in one place only, the index is no longer used.
-- typeof(event_seq) = 'null' is equivalent to event_seq IS NULL while keeping SQLite from preferring the
-- UNIQUE (chat_id, event_seq) autoindex over this narrower partial index (issue #1790).
CREATE INDEX chat_messages_non_owner_turn ON chat_messages (chat_id)
WHERE typeof(event_seq) = 'null'
  AND kind <> 'continued' AND kind <> 'approval'
  AND ((role = 'owner' AND sender_id IS NOT NULL)
       OR (role <> 'owner' AND to_coordinator = 1))
  AND (wake_by IS NULL OR (wake_by <> 'owner' AND wake_by <> 'bot_for_owner'));

-- +goose Down
DROP INDEX chat_messages_non_owner_turn;
DROP INDEX chat_messages_delivered;
