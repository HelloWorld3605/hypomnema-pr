-- name: ReviewRoundTaken :one
-- Whether the control plane already took action after the verdict of a pull request's head (issue #2091).
SELECT CAST(count(*) AS INTEGER) AS n FROM review_rounds
WHERE pull_request = @pull_request COLLATE NOCASE AND head = @head AND action = @action;

-- name: RecordReviewRound :exec
-- The control plane took action after the verdict of a pull request's head, on task_id: once per head and action.
INSERT INTO review_rounds (pull_request, head, action, task_id, at)
VALUES (@pull_request, @head, @action, @task_id, @at);
