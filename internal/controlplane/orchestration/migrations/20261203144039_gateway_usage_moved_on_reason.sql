-- Each failure a request moved on from when it gave no answer to keep (issue #1550, reviews of PR #1760): a network
-- failure, or a Bot's attempt cut at its first event deadline, in attempt order joined by "; ", such as
-- `provider of model "primary": no first event for 2m; provider of model "backup": connection closed`. A request
-- whose fallback then answers keeps both, its result and what it moved on from, as cooling_code (00196) keeps the
-- code of a refusal it moved on for. Bifrost keeps each attempt's FailReason in order in its attempt trail
-- (core/bifrost.go settleAttemptAbort, ttft_timeout). The row's error clip (500 characters) bounds it.

-- +goose Up
ALTER TABLE gateway_usage ADD COLUMN moved_on_reason TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE gateway_usage DROP COLUMN moved_on_reason;
