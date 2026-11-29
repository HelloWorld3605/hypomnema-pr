-- Issue #1438: an account's usage-limit cooldown is ended early only when it is the one read before a reset or a
-- fresh reading, compared and deleted in one transaction, as OmniRoute clears a connection's error only if it is
-- unchanged (clearConnectionErrorIfUnchanged). A 429 that arrives meanwhile may write the same until, code and reason,
-- so each write of a cooldown raises its revision, which tells the two apart.

-- +goose Up
ALTER TABLE account_cooldowns ADD COLUMN revision INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE account_cooldowns DROP COLUMN revision;
