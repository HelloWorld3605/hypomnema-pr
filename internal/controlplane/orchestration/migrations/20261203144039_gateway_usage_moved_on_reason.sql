-- The failure a request last moved on from when it gave no answer to keep (issue #1550, review round 1 of PR #1760):
-- a network failure, or a Bot's attempt cut at its first event deadline, such as `provider of model "primary": no
-- first event for 2m`. A request whose fallback then answers keeps both, its result and the miss, as cooling_code
-- (00196) keeps the code of a refusal it moved on for. Bifrost keeps each attempt's FailReason in its attempt trail
-- (core/bifrost.go settleAttemptAbort, ttft_timeout); this keeps the last one, as cooling_code does.

-- +goose Up
ALTER TABLE gateway_usage ADD COLUMN moved_on_reason TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE gateway_usage DROP COLUMN moved_on_reason;
