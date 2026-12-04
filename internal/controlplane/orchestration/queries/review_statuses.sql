-- name: QueueReviewVerdictStatus :exec
-- A verdict's status replaces what its head had: a later verdict on the same head is the one posted.
INSERT INTO review_statuses (pull_request, head_sha, task_id, reason, queued_at)
VALUES (@pull_request, @head_sha, @task_id, @reason, @now)
ON CONFLICT (pull_request, head_sha) DO UPDATE SET task_id   = excluded.task_id,
                                                   reason    = excluded.reason,
                                                   queued_at = excluded.queued_at,
                                                   done_at   = NULL,
                                                   outcome   = NULL;

-- name: QueueNoReviewStatus :exec
-- A verified quick head may replace pending, while a verdict always wins.
INSERT INTO review_statuses (pull_request, head_sha, task_id, reason, queued_at)
VALUES (@pull_request, @head_sha, @task_id, 'quick', @now)
ON CONFLICT (pull_request, head_sha) DO UPDATE SET task_id = excluded.task_id,
                                                   reason = excluded.reason,
                                                   queued_at = excluded.queued_at,
                                                   done_at = NULL,
                                                   outcome = NULL
WHERE review_statuses.reason = 'pending';

-- name: QueuePendingReviewStatus :exec
-- A worker head waits for review or proof of exemption. A verdict or a verified quick head wins.
INSERT INTO review_statuses (pull_request, head_sha, task_id, reason, queued_at)
VALUES (@pull_request, @head_sha, @task_id, 'pending', @now)
ON CONFLICT (pull_request, head_sha) DO UPDATE SET task_id = excluded.task_id,
                                                   reason = excluded.reason,
                                                   queued_at = excluded.queued_at,
                                                   done_at = NULL,
                                                   outcome = NULL
WHERE review_statuses.reason = 'unreviewed';

-- name: QueueUnreviewedStatus :exec
-- A head of a pull request no Task made needs no review.
INSERT INTO review_statuses (pull_request, head_sha, task_id, reason, queued_at)
VALUES (@pull_request, @head_sha, NULL, 'unreviewed', @now)
ON CONFLICT (pull_request, head_sha) DO NOTHING;

-- name: ReviewStatusOfHead :one
SELECT * FROM review_statuses
WHERE pull_request = @pull_request AND head_sha = @head_sha;

-- name: RequeueMovedReviewStatus :exec
-- A previously closed PR or displaced head is current again.
UPDATE review_statuses
SET queued_at = @now, done_at = NULL, outcome = NULL
WHERE pull_request = @pull_request AND head_sha = @head_sha
  AND outcome IN ('moved', 'closed');

-- name: ReviewTaskOfBranch :one
-- A Task owns the branch even before it finishes or its push has been reported.
SELECT t.id FROM tasks t JOIN runs r ON r.id = t.run_id
WHERE r.repo_host = 'github.com' AND r.repo = CAST(@repo AS TEXT) COLLATE NOCASE
  AND (t.id IN (SELECT id FROM tasks WHERE push_branch = CAST(@branch AS TEXT))
       OR (t.id = CAST(@default_task AS TEXT) AND t.push_branch IS NULL))
ORDER BY t.created_at DESC, t.id DESC
LIMIT 1;

-- name: ReviewTaskOfPublishedHead :one
-- A commit status is shared by PRs at the same SHA in the repository. Discover a worker's push even
-- if a second PR opens from another branch. Prefer the pusher on the PR's own branch.
SELECT t.id, t.kind, t.profile, e.ref AS branch, e.ref = CAST(@branch AS TEXT) AS same_branch
FROM dispatch_effects e
JOIN dispatches d ON d.id = e.dispatch_id
JOIN tasks t ON t.id = d.task_id
JOIN runs r ON r.id = t.run_id
WHERE e.kind = 'git_push' AND e.phase = 'done' AND e.payload = CAST(@sha AS TEXT)
  AND r.repo_host = 'github.com' AND r.repo = CAST(@repo AS TEXT) COLLATE NOCASE
ORDER BY same_branch DESC, e.updated_at DESC, e.dispatch_id DESC
LIMIT 1;

-- name: WaitingReviewStatuses :many
SELECT * FROM review_statuses
WHERE done_at IS NULL
ORDER BY queued_at, pull_request, head_sha;

-- name: FinishReviewStatus :exec
-- Only the row as it was read: a verdict queued meanwhile waits to be posted.
UPDATE review_statuses
SET done_at = @now,
    outcome = @outcome
WHERE pull_request = @pull_request
  AND head_sha = @head_sha
  AND task_id IS sqlc.narg(task_id)
  AND queued_at = @queued_at
  AND reason = @reason
  AND done_at IS NULL;

-- name: KeepNoReviewRequest :exec
-- A Task that succeeds again (after a follow-up) is looked up again from now.
INSERT INTO no_review_requests (task_id, repo_host, repo, branch, pull_request, since)
VALUES (@task_id, @repo_host, @repo, @branch, @pull_request, @now)
ON CONFLICT (task_id) DO UPDATE SET repo_host    = excluded.repo_host,
                                    repo         = excluded.repo,
                                    branch       = excluded.branch,
                                    pull_request = CASE WHEN excluded.pull_request = ''
                                                        THEN no_review_requests.pull_request
                                                        ELSE excluded.pull_request END,
                                    since        = excluded.since,
                                    done_at      = NULL;

-- name: OpenNoReviewRequests :many
SELECT * FROM no_review_requests
WHERE done_at IS NULL
ORDER BY since, task_id;

-- name: NoteNoReviewRequest :exec
UPDATE no_review_requests
SET pull_request = @pull_request
WHERE task_id = @task_id;

-- name: EndNoReviewRequest :exec
-- Only the request as it was read: a Task that succeeded again meanwhile is looked up again.
UPDATE no_review_requests
SET done_at = @now
WHERE task_id = @task_id
  AND since = @since
  AND done_at IS NULL;

-- name: LookedUpNoReviewRequest :exec
UPDATE no_review_requests
SET looked_at = @now
WHERE task_id = @task_id;

-- name: TaskThatPushed :one
-- The Task whose Dispatch reported publishing sha to branch (published_heads.go), the latest report first.
SELECT t.* FROM tasks t
    JOIN dispatches d ON d.task_id = t.id
    JOIN dispatch_effects e ON e.dispatch_id = d.id
WHERE e.kind = 'git_push' AND e.phase = 'done' AND e.ref = CAST(@branch AS TEXT) AND e.payload = CAST(@sha AS TEXT)
ORDER BY e.updated_at DESC, e.dispatch_id DESC
LIMIT 1;

-- name: BranchHasReviewableWork :one
-- Whether a Task that is not quick, and not a reviewer, reported publishing a head to branch: its work needs a
-- review, which a quick Task that continued it does not waive (issue #1977).
SELECT EXISTS (
    SELECT 1 FROM dispatch_effects e
    JOIN dispatches d ON d.id = e.dispatch_id
    JOIN tasks t ON t.id = d.task_id
    WHERE e.kind = 'git_push' AND e.phase = 'done' AND e.ref = CAST(@branch AS TEXT)
      AND t.kind <> 'quick' AND t.profile <> 'reviewer' AND t.profile NOT LIKE 'reviewer-%'
) AS reviewable;
