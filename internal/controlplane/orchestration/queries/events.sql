-- name: InsertEvent :exec
INSERT INTO events (kind, run_id, task_id, dispatch_id, question_id, node_id, payload, created_at)
VALUES (@kind, @run_id, @task_id, @dispatch_id, @question_id, @node_id, @payload, @now);

-- name: ListEvents :many
-- Empty filters match everything.
SELECT * FROM events
WHERE seq > @after
  AND (CAST(@run_id AS TEXT) = '' OR run_id = @run_id)
  AND (CAST(@task_id AS TEXT) = '' OR task_id = @task_id)
ORDER BY seq
LIMIT @lim;

-- name: LastEventSeq :one
SELECT CAST(coalesce(max(seq), 0) AS INTEGER) AS seq FROM events;

-- name: LatestRunTaskEvent :one
SELECT CAST(coalesce((
    SELECT e.payload FROM events e JOIN runs r ON r.id = e.run_id
    WHERE e.run_id = @run_id AND r.status = 'open' AND e.kind IN ('task.created', 'task.status')
    ORDER BY e.seq DESC LIMIT 1
), '{}') AS TEXT) AS payload;

-- name: ListLatestTaskEventsOfOpenRuns :many
SELECT r.id AS run_id, CAST(coalesce((
    SELECT e.payload FROM events e
    WHERE e.run_id = r.id AND e.kind IN ('task.created', 'task.status')
    ORDER BY e.seq DESC LIMIT 1
), '{}') AS TEXT) AS payload
FROM runs r
WHERE r.status = 'open' AND r.id IN (sqlc.slice('run_ids'));

-- name: PullRequestEscalationOf :one
-- Whether the pull request a Dispatch reported was already settled (issue #1053): its escalation of kind
-- pull_request.
SELECT CAST(count(*) AS INTEGER) AS n FROM events
WHERE task_id = @task_id AND dispatch_id = @dispatch_id AND kind = 'escalation' AND json_extract(payload, '$.kind') = 'pull_request';

-- name: PullRequestLookupOf :one
-- The pull request found on a Dispatch's Task's branch, and when it was first looked up (issue #1168).
SELECT * FROM pull_request_lookups WHERE dispatch_id = @dispatch_id;

-- name: NotePullRequestLookup :exec
-- Keeps what a lookup found: since stays the first lookup's time, and a found pull request is not forgotten by a
-- later lookup that found none (issue #1168).
INSERT INTO pull_request_lookups (dispatch_id, url, since) VALUES (@dispatch_id, @url, @now)
ON CONFLICT (dispatch_id) DO UPDATE SET url = excluded.url WHERE excluded.url <> '';

-- name: MergedCIWaits :many
-- The merged pull requests of the open Runs of a repository whose CI on their base no wake-up has told yet (issue
-- #1780): a Task's pull_request escalation that says it merged, with the commit its merge made, and no merged_ci
-- escalation of that Task for that commit. From the open Runs of the repository by runs_open_repo to their events by
-- events_run.
SELECT r.repo_host, r.repo, e.run_id, e.task_id, e.dispatch_id, e.payload FROM runs r CROSS JOIN events e ON e.run_id = r.id
WHERE r.status = 'open' AND r.repo_host = @repo_host AND lower(r.repo) = lower(@repo)
  AND e.kind = 'escalation' AND json_extract(e.payload, '$.kind') = 'pull_request'
  AND json_extract(e.payload, '$.state') = 'merged'
  AND coalesce(json_extract(e.payload, '$.merge_commit'), '') <> ''
  AND NOT EXISTS (
    SELECT 1 FROM events w
    WHERE w.task_id = e.task_id AND w.kind = 'escalation' AND json_extract(w.payload, '$.kind') = 'merged_ci'
      AND json_extract(w.payload, '$.merge_commit') = json_extract(e.payload, '$.merge_commit')
  )
ORDER BY e.seq;

-- name: OpenMergedCIWaits :many
-- MergedCIWaits of every repository: what the minute's pass reads once after it recorded a merge (review round 1 of
-- PR #1783). From the open Runs with a repository by runs_open_repo.
SELECT r.repo_host, r.repo, e.run_id, e.task_id, e.dispatch_id, e.payload FROM runs r CROSS JOIN events e ON e.run_id = r.id
WHERE r.status = 'open' AND r.repo_host IS NOT NULL
  AND e.kind = 'escalation' AND json_extract(e.payload, '$.kind') = 'pull_request'
  AND json_extract(e.payload, '$.state') = 'merged'
  AND coalesce(json_extract(e.payload, '$.merge_commit'), '') <> ''
  AND NOT EXISTS (
    SELECT 1 FROM events w
    WHERE w.task_id = e.task_id AND w.kind = 'escalation' AND json_extract(w.payload, '$.kind') = 'merged_ci'
      AND json_extract(w.payload, '$.merge_commit') = json_extract(e.payload, '$.merge_commit')
  )
ORDER BY e.seq;

-- name: MergedCIWakesOf :one
-- How many times a Task's Run was told of the CI on its base after its pull request merged at merge_commit.
SELECT CAST(count(*) AS INTEGER) AS n FROM events
WHERE task_id = @task_id AND kind = 'escalation' AND json_extract(payload, '$.kind') = 'merged_ci'
  AND json_extract(payload, '$.merge_commit') = CAST(@merge_commit AS TEXT);

-- name: PullRequestStatesOf :many
-- What was settled of the pull request a Dispatch reported (issue #1802): the state of each of its pull_request
-- escalations, oldest first.
SELECT CAST(coalesce(json_extract(payload, '$.state'), '') AS TEXT) AS state FROM events
WHERE task_id = @task_id AND dispatch_id = @dispatch_id AND kind = 'escalation' AND json_extract(payload, '$.kind') = 'pull_request'
ORDER BY seq;

-- name: LastEventAtOfRun :one
-- When the last event of a Run was written (issue #1802): its Tasks' ends, its pull requests' settling, its wakes.
SELECT CAST(coalesce(max(created_at), 0) AS INTEGER) AS at FROM events WHERE run_id = @run_id;

-- name: ListOpenRunIDs :many
-- The open Runs that have at least one Task (issue #1802), by runs_open.
SELECT id FROM runs WHERE status = 'open' AND EXISTS (SELECT 1 FROM tasks WHERE run_id = runs.id) ORDER BY created_at, id;
