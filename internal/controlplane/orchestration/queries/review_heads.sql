-- name: ObservedHeadOfRequest :one
-- The newest head of a pull request that a read of the host saw, and when that read was made (issue #1801, review
-- round 2).
SELECT * FROM review_heads WHERE pull_request = @pull_request COLLATE NOCASE;

-- name: ObserveReviewHead :exec
-- A read of the host saw head of a pull request at observed_at: a read made at or after the recorded one replaces it,
-- an older one changes nothing (issue #1801, review round 2).
INSERT INTO review_heads (pull_request, head, observed_at)
VALUES (@pull_request, @head, @observed_at)
ON CONFLICT (pull_request) DO UPDATE SET head = excluded.head, observed_at = excluded.observed_at
WHERE excluded.observed_at >= review_heads.observed_at;
