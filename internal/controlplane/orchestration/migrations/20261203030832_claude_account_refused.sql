-- A Claude account Anthropic refused for good (issue #1763).
--
-- off_code takes account_refused beside workspace_deactivated (00211): Anthropic refused the one account for good, a
-- revoked token that a refresh does not bring back (or a setup token, which has no refresh) or a 403
-- permission_error saying its organization is disabled. It is taken out of use alone, with Anthropic's code and short
-- message (off_reason) and when (off_at), until the owner turns it on again, as sub2api keeps the error of an account
-- refused for good (backend/internal/service/ratelimit_service.go:433-583, SetError).
--
-- SQLite cannot change a column's check in place: off_code is added again under a new name with the new check, its
-- values copied, the old column dropped and the new one renamed. No index, view or trigger names it.

-- +goose Up
ALTER TABLE accounts ADD COLUMN off_code_next TEXT
    CHECK (off_code_next IS NULL OR off_code_next IN ('workspace_deactivated', 'account_refused'));
UPDATE accounts SET off_code_next = off_code;
ALTER TABLE accounts DROP COLUMN off_code;
ALTER TABLE accounts RENAME COLUMN off_code_next TO off_code;

-- +goose Down
-- The schema before has no code for an account refused for good: such an account stays off (status disabled), without
-- why or when, which it cannot keep, as an account the owner turned off by hand (as he did the four Claude accounts
-- Anthropic refused before this change, issue #1763).
UPDATE accounts SET off_code = NULL, off_reason = NULL, off_at = NULL WHERE off_code = 'account_refused';
ALTER TABLE accounts ADD COLUMN off_code_next TEXT
    CHECK (off_code_next IS NULL OR off_code_next IN ('workspace_deactivated'));
UPDATE accounts SET off_code_next = off_code;
ALTER TABLE accounts DROP COLUMN off_code;
ALTER TABLE accounts RENAME COLUMN off_code_next TO off_code;
