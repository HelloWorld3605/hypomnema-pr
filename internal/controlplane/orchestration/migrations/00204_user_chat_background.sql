-- +goose Up
ALTER TABLE users ADD COLUMN chat_background TEXT NOT NULL DEFAULT 'none';

-- +goose Down
ALTER TABLE users DROP COLUMN chat_background;
