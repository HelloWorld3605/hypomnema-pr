-- The state a review start reads (issue #1801, review round 2).

-- +goose Up
-- The last head of each pull request a read of the host saw, and when that read was made (Unix milliseconds). A read
-- made before it that names another head is stale: it neither starts nor cancels a review.
CREATE TABLE review_heads (
    pull_request TEXT    NOT NULL COLLATE NOCASE PRIMARY KEY CHECK (length(pull_request) > 0),
    head         TEXT    NOT NULL CHECK (length(head) BETWEEN 7 AND 40),
    observed_at  INTEGER NOT NULL
) STRICT;

-- The reviews the control plane canceled because a newer head of their pull request was read. A canceled review
-- without a row here was canceled by the owner or the coordinator, whose decision stands: that head is never
-- reviewed automatically again.
CREATE TABLE review_superseded (
    task_id       TEXT    NOT NULL PRIMARY KEY REFERENCES tasks (id),
    superseded_by TEXT    NOT NULL CHECK (length(superseded_by) = 40),
    at            INTEGER NOT NULL
) STRICT;

-- +goose Down
DROP TABLE review_superseded;
DROP TABLE review_heads;
