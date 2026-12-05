-- Keep a deleted chat's id on its revoked gateway keys so Usage By Task keeps
-- all keys of one deleted chat (e.g. across model changes) in a single row while
-- chat_id is cleared (issue #2168).

-- +goose Up
ALTER TABLE gateway_keys ADD COLUMN deleted_chat_id TEXT;

-- +goose Down
ALTER TABLE gateway_keys DROP COLUMN deleted_chat_id;
