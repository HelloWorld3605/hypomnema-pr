-- Plain display text for system messages whose pi-facing text carries internal ids or instructions (issue #2156).

-- +goose Up
ALTER TABLE chat_messages ADD COLUMN display_text TEXT;

-- +goose Down
ALTER TABLE chat_messages DROP COLUMN display_text;
