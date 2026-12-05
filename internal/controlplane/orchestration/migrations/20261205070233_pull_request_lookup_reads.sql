-- Every pull request found for a Dispatch of an open Run is read until it merged or closed (issue #2101), a bounded
-- number a pass, the stalest first, as Coder's gitsync worker acquires its stale rows (stale_at,
-- coderd/x/gitsync/worker.go:188) and backs off a row it failed to read (BackoffChatDiffStatus, :235). next_read_at is
-- when the row is due to be read again (NULL: never read by that pass); read_tries counts the failed reads since
-- the last one that succeeded, kept here so a restart does not reset them; unreadable_at is when that count reached
-- its bound: the pull request no longer holds its Run.

-- +goose Up
ALTER TABLE pull_request_lookups ADD COLUMN next_read_at INTEGER;
ALTER TABLE pull_request_lookups ADD COLUMN read_tries INTEGER NOT NULL DEFAULT 0;
ALTER TABLE pull_request_lookups ADD COLUMN unreadable_at INTEGER;

-- +goose Down
ALTER TABLE pull_request_lookups DROP COLUMN unreadable_at;
ALTER TABLE pull_request_lookups DROP COLUMN read_tries;
ALTER TABLE pull_request_lookups DROP COLUMN next_read_at;
