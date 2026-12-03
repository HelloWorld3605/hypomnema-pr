-- +goose Up
-- The open Runs of a repository (issue #1780, review round 1 of PR #1783): every completed check suite or workflow run
-- of the GitHub App asks which open Runs of its repository wait for the CI after a merge, which read all of runs
-- (SCAN r) before. Only open Runs are kept in it, and the repository as the query compares it.
CREATE INDEX runs_open_repo ON runs (repo_host, lower(repo)) WHERE status = 'open';

-- +goose Down
DROP INDEX runs_open_repo;
