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
-- Whether the pull request a Dispatch reported was already settled (issue #1053): it has an escalation of kind
-- pull_request, the last of them not a reopening (issue #1802: a reopened pull request is followed again).
SELECT CAST(coalesce((
    SELECT CASE WHEN json_extract(payload, '$.state') = 'reopened' THEN 0 ELSE 1 END FROM events
    WHERE task_id = @task_id AND dispatch_id = @dispatch_id AND kind = 'escalation'
      AND json_extract(payload, '$.kind') = 'pull_request'
    ORDER BY seq DESC LIMIT 1), 0) AS INTEGER) AS n;

-- name: ReviewEscalationOf :one
-- Whether the coordinator was told that the reviewer Task of a pull request at a head could not be created or cannot
-- run (issue #1801): an escalation of kind review on that Task for that head.
SELECT CAST(count(*) AS INTEGER) AS n FROM events
WHERE task_id = @task_id AND kind = 'escalation' AND json_extract(payload, '$.kind') = 'review'
  AND json_extract(payload, '$.head') = CAST(@head AS TEXT);

-- name: PullRequestLookupOf :one
-- The pull request found on a Dispatch's Task's branch, and when it was first looked up (issue #1168).
SELECT * FROM pull_request_lookups WHERE dispatch_id = @dispatch_id;

-- name: NotePullRequestLookup :exec
-- Keeps what a lookup found: since stays the first lookup's time, and a found pull request is not forgotten by a
-- later lookup that found none (issue #1168).
INSERT INTO pull_request_lookups (dispatch_id, url, since) VALUES (@dispatch_id, @url, @now)
ON CONFLICT (dispatch_id) DO UPDATE SET url = excluded.url WHERE excluded.url <> '';

-- name: RecordPullRequestState :exec
-- Stores the last read state of a Dispatch's pull request (issue #1887). Keeps since on conflict and preserves
-- prior checks/review_decision when a partial update (such as a GitHub App closed/merged webhook) passes ''.
INSERT INTO pull_request_lookups (dispatch_id, url, since, state, checks, review_decision, read_at)
VALUES (@dispatch_id, @url, @now, @state, @checks, @review_decision, @read_at)
ON CONFLICT (dispatch_id) DO UPDATE SET
    url = CASE WHEN excluded.url <> '' THEN excluded.url ELSE pull_request_lookups.url END,
    state = excluded.state,
    checks = CASE WHEN excluded.checks <> '' THEN excluded.checks ELSE pull_request_lookups.checks END,
    review_decision = CASE WHEN excluded.checks <> '' THEN excluded.review_decision ELSE pull_request_lookups.review_decision END,
    read_at = excluded.read_at;

-- name: PullRequestLookupsOfDispatches :many
-- Batch reads the pull request states of the latest Dispatches on a board (issue #1887).
SELECT * FROM pull_request_lookups
WHERE dispatch_id IN (sqlc.slice('dispatch_ids')) AND url <> '' AND state <> '';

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

-- name: PullRequestURLsOfRun :many
-- The pull requests the control plane found for the Dispatches of a Run's Tasks (issue #1802), whichever Task ended
-- how: by pull_request_lookups, from the Run's Tasks by tasks_run.
SELECT DISTINCT l.url FROM pull_request_lookups l
JOIN dispatches d ON d.id = l.dispatch_id JOIN tasks t ON t.id = d.task_id
WHERE t.run_id = @run_id AND l.url <> '';

-- name: ListDispatchResultsOfRun :many
-- The reports of the Dispatches of a Run's Tasks that are not reviews (issue #1802), for the pull requests their
-- evidence names.
SELECT d.id, d.result FROM dispatches d JOIN tasks t ON t.id = d.task_id
WHERE t.run_id = @run_id AND d.result IS NOT NULL AND t.profile <> 'reviewer' AND substr(t.profile, 1, 9) <> 'reviewer-';

-- name: ListUnlookedReportDispatches :many
-- Non-reviewer Dispatches of open Runs with a repository whose report may name a pull request that has no
-- pull_request_lookups URL yet (issue #2128).
SELECT d.id AS dispatch_id, d.result, r.repo_host, r.repo
FROM dispatches d
JOIN tasks t ON t.id = d.task_id
JOIN runs r ON r.id = t.run_id
LEFT JOIN pull_request_lookups l ON l.dispatch_id = d.id
WHERE r.status = 'open'
  AND coalesce(r.repo, '') <> '' AND coalesce(r.repo_host, '') <> ''
  AND d.result IS NOT NULL
  AND t.profile <> 'reviewer' AND substr(t.profile, 1, 9) <> 'reviewer-'
  AND (l.dispatch_id IS NULL OR l.url = '');

-- name: PullRequestLatestState :one
-- What the Run's last pull_request escalation about a pull request said (issue #1802): merged, closed, reopened,
-- or another state of a follow; '' when none was written.
SELECT CAST(coalesce((
    SELECT json_extract(payload, '$.state') FROM events
    WHERE run_id = @run_id AND kind = 'escalation' AND json_extract(payload, '$.kind') = 'pull_request'
      AND lower(json_extract(payload, '$.pull_request')) = lower(CAST(@url AS TEXT))
      AND json_extract(payload, '$.state') IN ('merged', 'closed', 'reopened')
    ORDER BY seq DESC LIMIT 1), '') AS TEXT) AS state;

-- name: CountFreshMergedCIWaitsOfRun :one
-- The merges of a Run whose CI on the base no wake-up has told yet and that were recorded after since (issue #1802):
-- MergedCIWaits of one Run, bounded.
SELECT count(*) FROM events e
WHERE e.run_id = @run_id AND e.kind = 'escalation' AND json_extract(e.payload, '$.kind') = 'pull_request'
  AND json_extract(e.payload, '$.state') = 'merged'
  AND coalesce(json_extract(e.payload, '$.merge_commit'), '') <> ''
  AND e.created_at > @since
  AND NOT EXISTS (
    SELECT 1 FROM events w
    WHERE w.task_id = e.task_id AND w.kind = 'escalation' AND json_extract(w.payload, '$.kind') = 'merged_ci'
      AND json_extract(w.payload, '$.merge_commit') = json_extract(e.payload, '$.merge_commit'));

-- name: CountUndeliveredWakesOfRun :one
-- The wake-ups for events of a Run that pi of its chat was not given yet (issue #1802): its Bot is busy, or they
-- wait in the queue. From the chat's messages by chat_messages (chat_id, event_seq).
SELECT count(*) FROM chat_messages m JOIN runs r ON r.chat_id = m.chat_id
WHERE r.id = @run_id AND m.event_seq IS NOT NULL AND m.delivered_at IS NULL
  AND m.event_seq IN (SELECT seq FROM events WHERE run_id = @run_id);

-- name: LastWakeActivityOfRun :one
-- When the last wake-up for an event of a Run was written or given to pi (issue #1802): the turn it starts is the
-- coordinator's time to act.
SELECT CAST(coalesce(max(coalesce(m.delivered_at, m.created_at)), 0) AS INTEGER) AS at
FROM chat_messages m JOIN runs r ON r.chat_id = m.chat_id
WHERE r.id = @run_id AND m.event_seq IN (SELECT seq FROM events WHERE run_id = @run_id);

-- name: ListSettledPullRequestDispatches :many
-- The Dispatches of open Runs whose pull request, found at url, was last settled closed (issue #1802): the ones a
-- reopening makes followed again. GitHub compares repository names without case, and the App lower-cases them
-- (RepositoryName), while a report's evidence keeps the owner's capitals, so the URLs are compared without case.
SELECT d.id AS dispatch_id, d.task_id, t.run_id FROM pull_request_lookups l
JOIN dispatches d ON d.id = l.dispatch_id JOIN tasks t ON t.id = d.task_id JOIN runs r ON r.id = t.run_id
WHERE lower(l.url) = lower(CAST(@url AS TEXT)) AND r.status = 'open';

-- name: ListEndedTaskPullRequests :many
-- The pull requests found for the Dispatches of Tasks of open Runs that ended other than succeeded (issue #1802).
-- The Run still waits for their merge or close, so they are read and settled on the Dispatch that found them, even
-- though no branch of a followed Task leads to it. A Task still at work or succeeded is left to the followed pass,
-- which reads its last Dispatch.
SELECT l.dispatch_id, l.url, d.task_id, t.run_id, r.repo_host, r.repo FROM pull_request_lookups l
JOIN dispatches d ON d.id = l.dispatch_id JOIN tasks t ON t.id = d.task_id JOIN runs r ON r.id = t.run_id
WHERE r.status = 'open' AND l.url <> '' AND t.status IN ('failed', 'canceled')
ORDER BY l.dispatch_id;

-- name: ListUnsettledPullRequestLookups :many
-- The pull requests found for the Dispatches of open Runs whose Run's last word about them is not merged or closed
-- and that are due to be read (issue #2101), whichever Task found them and however it ended: the stalest first, as
-- Coder's gitsync acquires its stale rows (coderd/x/gitsync/worker.go:188). One marked unreadable is left out.
SELECT l.dispatch_id, l.url, d.task_id, d.created_at AS dispatch_created_at, t.run_id, r.repo_host, r.repo
FROM pull_request_lookups l
JOIN dispatches d ON d.id = l.dispatch_id JOIN tasks t ON t.id = d.task_id JOIN runs r ON r.id = t.run_id
WHERE r.status = 'open' AND l.url <> '' AND l.unreadable_at IS NULL AND coalesce(l.next_read_at, 0) <= CAST(@now AS INTEGER)
  AND coalesce(r.repo, '') <> '' AND coalesce(r.repo_host, '') <> ''
  AND coalesce((
    SELECT json_extract(e.payload, '$.state') FROM events e
    WHERE e.run_id = t.run_id AND e.kind = 'escalation' AND json_extract(e.payload, '$.kind') = 'pull_request'
      AND lower(json_extract(e.payload, '$.pull_request')) = lower(l.url)
      AND json_extract(e.payload, '$.state') IN ('merged', 'closed', 'reopened')
    ORDER BY e.seq DESC LIMIT 1), '') NOT IN ('merged', 'closed')
ORDER BY coalesce(l.next_read_at, 0), l.since, l.dispatch_id;

-- name: NotePullRequestRead :exec
-- A read of the pull request at url succeeded (issue #2101): its failed tries start over, and it is due again at
-- next_read_at. Every lookup that found it is one pull request, so all are noted, without case as GitHub compares.
UPDATE pull_request_lookups SET read_tries = 0, unreadable_at = NULL, next_read_at = CAST(@next_read_at AS INTEGER)
WHERE lower(url) = lower(CAST(@url AS TEXT));

-- name: NotePullRequestStateChanged :exec
-- The App said the pull request at url merged, closed or reopened (issue #2101): a read of it that began before is
-- stale, whether or not an escalation was written for it.
UPDATE pull_request_lookups SET state_changes = state_changes + 1
WHERE lower(url) = lower(CAST(@url AS TEXT));

-- name: PullRequestStateChanges :one
-- How many times the App said the pull request at url merged, closed or reopened (NotePullRequestStateChanged).
SELECT CAST(coalesce(max(state_changes), 0) AS INTEGER) AS changes FROM pull_request_lookups
WHERE lower(url) = lower(CAST(@url AS TEXT));

-- name: ResetPullRequestReadTries :exec
-- Another part of the pass read the pull request at url (issue #2101): its failed tries start over, and when it is due
-- stays as it was.
UPDATE pull_request_lookups SET read_tries = 0, unreadable_at = NULL
WHERE lower(url) = lower(CAST(@url AS TEXT)) AND (read_tries > 0 OR unreadable_at IS NOT NULL);

-- name: PostponePullRequestRead :exec
-- The host failed to answer about the pull request at url, saying nothing of it (issue #2101): no try, due again at
-- next_read_at.
UPDATE pull_request_lookups SET next_read_at = CAST(@next_read_at AS INTEGER)
WHERE lower(url) = lower(CAST(@url AS TEXT)) AND unreadable_at IS NULL;

-- name: NotePullRequestReadFailed :exec
-- A read showed the pull request at url cannot be read (issue #2101): one more try, due again at next_read_at; at
-- @tries in a row it is marked unreadable.
UPDATE pull_request_lookups SET read_tries = read_tries + 1, next_read_at = CAST(@next_read_at AS INTEGER),
    unreadable_at = CASE WHEN read_tries + 1 >= CAST(@tries AS INTEGER) THEN CAST(@now AS INTEGER) ELSE NULL END
WHERE lower(url) = lower(CAST(@url AS TEXT)) AND unreadable_at IS NULL;

-- name: UnreadablePullRequestURLsOfRun :many
-- The pull requests of a Run the control plane could not read (issue #2101): every lookup of the Run that found it is
-- marked unreadable. They no longer hold the Run, and its finish names them.
SELECT CAST(min(l.url) AS TEXT) AS url FROM pull_request_lookups l
JOIN dispatches d ON d.id = l.dispatch_id JOIN tasks t ON t.id = d.task_id
WHERE t.run_id = @run_id AND l.url <> ''
GROUP BY lower(l.url)
HAVING sum(l.unreadable_at IS NULL) = 0
ORDER BY 1;
