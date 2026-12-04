-- name: InsertDispatchMessage :one
INSERT INTO dispatch_messages (
    msg_id, task_id, dispatch_id, sender_kind, sender_id, body, mode, status, client_msg_id, follow_up_id, created_at
)
VALUES (
    @msg_id, @task_id, @dispatch_id, @sender_kind, @sender_id, @body, @mode, @status, @client_msg_id, @follow_up_id, @now
)
RETURNING *;

-- name: GetDispatchMessageByClientID :one
SELECT * FROM dispatch_messages
WHERE task_id = @task_id AND client_msg_id = @client_msg_id;

-- name: GetDispatchMessageByMsgID :one
SELECT * FROM dispatch_messages
WHERE msg_id = @msg_id;

-- name: ListDispatchMessagesOfTask :many
SELECT * FROM dispatch_messages
WHERE task_id = @task_id
ORDER BY id ASC;

-- name: ListUndeliveredMessagesOfDispatch :many
-- Active steer messages waiting to be delivered to a running Dispatch (excludes follow_up-only messages).
SELECT * FROM dispatch_messages
WHERE dispatch_id = @dispatch_id AND status IN ('pending', 'sent') AND mode IN ('auto', 'steer')
ORDER BY id ASC;

-- name: ListUndeliveredMessagesOfNode :many
-- Active steer messages waiting for running Dispatches on this node.
SELECT m.* FROM dispatch_messages m
JOIN dispatches d ON d.id = m.dispatch_id
WHERE d.node_id = @node_id AND d.status = 'running' AND m.status IN ('pending', 'sent') AND m.mode IN ('auto', 'steer')
ORDER BY m.id ASC;

-- name: ListUnackedMessagesOfDispatch :many
-- All un-acked messages on a Dispatch (for atomic promotion to follow-up when the Dispatch settles).
SELECT * FROM dispatch_messages
WHERE dispatch_id = @dispatch_id AND status IN ('pending', 'sent')
ORDER BY id ASC;

-- name: AckDispatchMessage :execrows
UPDATE dispatch_messages
SET status = 'acked', acked_at = @now
WHERE msg_id = @msg_id AND dispatch_id = @dispatch_id AND status IN ('pending', 'sent');

-- name: PromoteDispatchMessageToFollowUp :exec
UPDATE dispatch_messages
SET status = 'promoted_followup', follow_up_id = @follow_up_id
WHERE id = @id AND status IN ('pending', 'sent');

-- name: SupersedePendingMessagesOfDispatch :exec
UPDATE dispatch_messages
SET status = 'superseded'
WHERE dispatch_id = @dispatch_id AND status IN ('pending', 'sent');
