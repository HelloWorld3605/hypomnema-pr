-- name: SupersededReviewTasks :many
-- The reviewer Tasks the control plane canceled because a newer head of their pull request was read (issue #1801,
-- review round 2): one row per superseded review, any Run.
SELECT task_id FROM review_superseded;

-- name: RecordSupersededReview :exec
-- The reviewer Task of head was canceled because superseded_by was read: the control plane's own cancel, not the
-- owner's or the coordinator's (issue #1801, review round 2).
INSERT INTO review_superseded (task_id, superseded_by, at)
VALUES (@task_id, @superseded_by, @at)
ON CONFLICT (task_id) DO UPDATE SET superseded_by = excluded.superseded_by, at = excluded.at;
