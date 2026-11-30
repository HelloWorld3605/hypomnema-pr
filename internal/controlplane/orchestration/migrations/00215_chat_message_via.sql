-- +goose Up
-- How an owner-role message reached the server (issue #1563). Existing and unknown sources stay NULL.
ALTER TABLE chat_messages ADD COLUMN via TEXT CHECK (via IS NULL OR (role = 'owner' AND via IN ('web', 'api', 'channel')));
ALTER TABLE chat_queue ADD COLUMN via TEXT CHECK (via IN ('web', 'api', 'channel'));

-- +goose Down
ALTER TABLE chat_queue DROP COLUMN via;
ALTER TABLE chat_messages DROP COLUMN via;
