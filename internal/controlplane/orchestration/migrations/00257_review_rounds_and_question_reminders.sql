-- What the control plane did by itself after a review and for a question left unanswered (issue #2091).

-- +goose Up
-- The step the control plane took after the verdict of a pull request's head: the fix round it created after an
-- incorrect verdict, or the follow-up asking the author to turn auto-merge on after a correct one with its checks
-- green. One of each per head, so a second read of that head, or a restart, takes it again never.
CREATE TABLE review_rounds (
    pull_request TEXT    NOT NULL COLLATE NOCASE CHECK (length(pull_request) > 0),
    head         TEXT    NOT NULL CHECK (length(head) = 40),
    action       TEXT    NOT NULL CHECK (action IN ('fix_round', 'auto_merge')),
    task_id      TEXT    NOT NULL REFERENCES tasks (id),
    at           INTEGER NOT NULL,
    PRIMARY KEY (pull_request, head, action)
) STRICT;

-- The questions to the coordinator that stayed open an hour, when the control plane woke the coordinator about
-- them again: once each; an hour after that, one still open is forwarded to the owner. No foreign key: the
-- questions table is made again when a migration changes its CHECKs, as 00110 did, which a reference would hold.
CREATE TABLE question_reminders (
    question_id TEXT    NOT NULL PRIMARY KEY,
    at          INTEGER NOT NULL
) STRICT;

-- +goose Down
DROP TABLE question_reminders;
DROP TABLE review_rounds;
