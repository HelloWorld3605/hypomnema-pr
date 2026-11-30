-- +goose Up
-- Partial indexes for the reads that went through a whole table on every wake (issue #1619). Each holds only the
-- rows its read looks for, so it stays small, and a row leaves it when its status changes.

-- A node's queued Dispatches and the stops asked of it, in the order the reads sort them (created_at, then id):
-- NodePending runs both for each connected node on every wake of its session.
CREATE INDEX dispatches_node_queued ON dispatches (node_id, created_at, id) WHERE status = 'queued';
CREATE INDEX dispatches_node_stopping ON dispatches (node_id, created_at, id) WHERE status = 'stopping';

-- The answers to wait questions that no node has acknowledged yet; ListUndeliveredAnswersOfNode reads them first
-- and then each one's Dispatch.
CREATE INDEX questions_undelivered_answers ON questions (dispatch_id)
    WHERE mode = 'wait' AND status = 'answered' AND delivered_at IS NULL;

-- The ready Tasks, which the scheduler lists on every pass.
CREATE INDEX tasks_ready ON tasks (run_id, position) WHERE status = 'ready';

-- Settled Dispatches by when they settled, for the clean-up of old transcript items on every pass. The id makes the
-- index cover the clean-up's read: dispatches.id is not the rowid, and without it each old Dispatch's row, about
-- 2.5 KB, is read on every pass.
CREATE INDEX dispatches_settled ON dispatches (settled_at, id) WHERE settled_at IS NOT NULL;

-- +goose Down
DROP INDEX dispatches_settled;
DROP INDEX tasks_ready;
DROP INDEX questions_undelivered_answers;
DROP INDEX dispatches_node_stopping;
DROP INDEX dispatches_node_queued;
