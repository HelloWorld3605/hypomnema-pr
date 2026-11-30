-- Whether this node queued the Dispatch's start report in the transaction that recorded its process reference
-- (issue #1444). A node before it wrote the reference first and queued the start after, so a reference alone is no
-- proof that the start was queued; such a row starts at 0 and has its start reported again.

-- +goose Up
ALTER TABLE dispatches ADD COLUMN start_queued INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE dispatches DROP COLUMN start_queued;
