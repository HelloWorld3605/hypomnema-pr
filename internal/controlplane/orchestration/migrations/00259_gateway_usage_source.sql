-- Who reported a usage row (issue #2118): the gateway for a request it served, as every row before; the worker for
-- a turn of a worker that called its model from its node with no gateway between (the native agy worker), recorded
-- from the turn's usage report. The Usage page filters by it; a Task's gateway requests count the gateway's rows only.

-- +goose Up
ALTER TABLE gateway_usage ADD COLUMN source TEXT NOT NULL DEFAULT 'gateway' CHECK (source IN ('gateway', 'worker'));

-- +goose Down
DELETE FROM gateway_usage WHERE source = 'worker';
ALTER TABLE gateway_usage DROP COLUMN source;
