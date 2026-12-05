-- +goose Up
-- +goose StatementBegin
-- Keys created for offline benchmarks (e.g. router-bench, issue #2008) omit upstream error text from
-- gateway_usage rows so private chat turns echoed by upstream errors are never persisted to SQLite.
ALTER TABLE gateway_keys ADD COLUMN omit_error_text INTEGER NOT NULL DEFAULT 0;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE gateway_keys DROP COLUMN omit_error_text;
-- +goose StatementEnd
