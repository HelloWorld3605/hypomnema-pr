-- The `hypomnema/review` status gates a worker's merge (issue #1937). A narrow or broad Task's head gets `pending` while its
-- review is owed, as bors-ng marks a queued commit "Waiting in queue" before its result (lib/worker/batcher.ex:334,
-- batcher/message.ex:6-8); a pull request no Task made gets success "no review needed" when the control plane first
-- sees its head, as Kodiak leaves a pull request without its label alone (bot/kodiak/evaluation.py:928-940). That
-- status has no Task: task_id is NULL for it and only for it. A CHECK cannot change in SQLite, so the table is
-- rebuilt, as migration 00181 rebuilt artifact_shares.

-- +goose Up
CREATE TABLE review_statuses_new (
    -- The canonical URL of the pull or merge request.
    pull_request TEXT    NOT NULL COLLATE NOCASE CHECK (length(pull_request) > 0),
    -- The full commit SHA, lowercase hex: the verdict's head, or the head read from the host.
    head_sha     TEXT    NOT NULL CHECK (length(head_sha) = 40),
    -- The review Task whose verdict it is, the quick Task whose pull request it is, or the narrow or broad Task
    -- whose head waits for its review; NULL for a pull request no Task made.
    task_id      TEXT REFERENCES tasks (id),
    reason       TEXT    NOT NULL CHECK (reason IN ('correct', 'incorrect', 'blocked', 'quick', 'pending',
                                                    'unreviewed')),
    queued_at    INTEGER NOT NULL,
    done_at      INTEGER,
    outcome      TEXT CHECK (outcome IN ('posted', 'closed', 'moved', 'unfollowed', 'expired', 'superseded')),
    PRIMARY KEY (pull_request, head_sha),
    CHECK ((reason = 'unreviewed') = (task_id IS NULL))
) STRICT;

INSERT INTO review_statuses_new (pull_request, head_sha, task_id, reason, queued_at, done_at, outcome)
SELECT pull_request, head_sha, task_id, reason, queued_at, done_at, outcome
FROM review_statuses;

DROP INDEX review_statuses_waiting;
DROP TABLE review_statuses;
ALTER TABLE review_statuses_new RENAME TO review_statuses;
CREATE INDEX review_statuses_waiting ON review_statuses (queued_at) WHERE done_at IS NULL;

-- The previous GitHub context was "review". Repost statuses for active Runs and quick PRs still
-- followed so the new context covers their current heads after rollout.
UPDATE review_statuses
SET queued_at = unixepoch() * 1000, done_at = NULL, outcome = NULL
WHERE outcome = 'posted' AND pull_request LIKE 'https://%/pull/%'
  AND task_id IN (
    SELECT t.id FROM tasks t JOIN runs r ON r.id = t.run_id WHERE r.status = 'open'
    UNION
    SELECT task_id FROM no_review_requests WHERE done_at IS NULL
  );

-- A commit can be shared by several branches, whereas the quick-head lookup keys on branch and commit.
CREATE INDEX dispatch_effects_git_push_sha
    ON dispatch_effects (payload)
    WHERE kind = 'git_push' AND phase = 'done';

-- +goose Down
DROP INDEX dispatch_effects_git_push_sha;
-- The table as migration 00191 made it; the pending and no-Task statuses go with it.
CREATE TABLE review_statuses_old (
    pull_request TEXT    NOT NULL COLLATE NOCASE CHECK (length(pull_request) > 0),
    head_sha     TEXT    NOT NULL CHECK (length(head_sha) = 40),
    task_id      TEXT    NOT NULL REFERENCES tasks (id),
    reason       TEXT    NOT NULL CHECK (reason IN ('correct', 'incorrect', 'blocked', 'quick')),
    queued_at    INTEGER NOT NULL,
    done_at      INTEGER,
    outcome      TEXT CHECK (outcome IN ('posted', 'closed', 'moved', 'unfollowed', 'expired', 'superseded')),
    PRIMARY KEY (pull_request, head_sha)
) STRICT;

INSERT INTO review_statuses_old (pull_request, head_sha, task_id, reason, queued_at, done_at, outcome)
SELECT pull_request, head_sha, task_id, reason, queued_at, done_at, outcome
FROM review_statuses
WHERE reason IN ('correct', 'incorrect', 'blocked', 'quick');

DROP INDEX review_statuses_waiting;
DROP TABLE review_statuses;
ALTER TABLE review_statuses_old RENAME TO review_statuses;
CREATE INDEX review_statuses_waiting ON review_statuses (queued_at) WHERE done_at IS NULL;
