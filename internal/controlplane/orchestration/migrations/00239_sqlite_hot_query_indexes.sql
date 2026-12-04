-- +goose Up
-- Partial and composite indexes for hot orchestration reads that scanned whole tables (issue #1897).

-- ListAnsweredGatewayModels reads dispatches since @since with a model inside the placement write transaction.
-- Including id makes the index cover the join to gateway_keys without reading dispatches rows.
CREATE INDEX dispatches_model_created ON dispatches (created_at, model, id) WHERE model IS NOT NULL;

-- ListPendingApprovals / CountOwnerAsks read pending Approvals newest first; ListApprovals reads newest first.
-- Leading status lets SQLite prefer this partial index over approvals_status (status, created_at) and avoid sorting.
CREATE INDEX approvals_pending ON approvals (status, created_at DESC, id DESC) WHERE status = 'pending';
CREATE INDEX approvals_created ON approvals (created_at DESC, id DESC);

-- ListOpenQuestions reads open questions in creation order; ListQuestions reads in creation order.
CREATE INDEX questions_open ON questions (created_at, id) WHERE status = 'open';
CREATE INDEX questions_created ON questions (created_at, id);

-- ListOpenTodos / CountOpenTodos read only non-closed to-dos in due order, skipping done/dropped/duplicate rows.
CREATE INDEX todos_open_due ON todos (coalesce(due_at, 9223372036854775807), created_at, id)
    WHERE state NOT IN ('done', 'dropped', 'duplicate');

-- TaskThatPushed looks up the latest completed git_push effect by branch and sha.
CREATE INDEX dispatch_effects_git_push_done
    ON dispatch_effects (ref, payload, updated_at DESC, dispatch_id DESC)
    WHERE kind = 'git_push' AND phase = 'done';

-- ListBoardTasks reads recently updated Tasks alongside Tasks of open Runs.
CREATE INDEX tasks_updated ON tasks (updated_at DESC, id DESC);

-- ListPendingChannelMessages reads only messages whose payload has not been cleared yet.
CREATE INDEX channel_messages_pending ON channel_messages (channel, created_at, message_id)
    WHERE payload IS NOT NULL;

-- +goose Down
DROP INDEX channel_messages_pending;
DROP INDEX tasks_updated;
DROP INDEX dispatch_effects_git_push_done;
DROP INDEX todos_open_due;
DROP INDEX questions_created;
DROP INDEX questions_open;
DROP INDEX approvals_created;
DROP INDEX approvals_pending;
DROP INDEX dispatches_model_created;
