-- name: InsertDispatchCheckpoint :one
INSERT INTO dispatch_checkpoints (
    task_id, dispatch_id, phase, ref_name, commit_oid, head_oid, status, created_at
)
VALUES (
    @task_id, @dispatch_id, @phase, @ref_name, @commit_oid, @head_oid, @status, @now
)
ON CONFLICT (task_id, ref_name) DO UPDATE
SET commit_oid = excluded.commit_oid,
    head_oid = excluded.head_oid,
    status = excluded.status
RETURNING *;

-- name: GetDispatchCheckpoint :one
SELECT * FROM dispatch_checkpoints
WHERE id = @id;

-- name: ListTaskCheckpoints :many
SELECT * FROM dispatch_checkpoints
WHERE task_id = @task_id
ORDER BY id ASC;

-- name: MarkCheckpointsStaleAfter :execrows
UPDATE dispatch_checkpoints
SET status = 'stale'
WHERE task_id = @task_id AND id > @after_id AND status = 'ready';

-- name: UpdateDispatchCheckpointStatus :execrows
UPDATE dispatch_checkpoints
SET status = @status
WHERE id = @id;

-- name: ListTaskPublishedHeads :many
SELECT e.ref AS branch, CAST(e.payload AS TEXT) AS sha, e.created_at
FROM dispatches d
JOIN dispatch_effects e ON e.dispatch_id = d.id
WHERE d.task_id = @task_id AND e.kind = 'git_push' AND e.phase = 'done' AND e.payload IS NOT NULL
ORDER BY e.created_at ASC, e.seq ASC;
