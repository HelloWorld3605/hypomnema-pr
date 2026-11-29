-- +goose Up
-- Issue #1424: when an account last became able to serve again: added, signed in again, enabled, or its rest ended
-- early. A wait stored for a model before it (gateway_model_cooling, a Dispatch's resets_at, a Task's not_before set
-- by a rate limit) no longer says every account rests, and placement does not hold work by it
-- (orchestration placement.freedSince). The accounts there are keep none: no event of theirs is known, so no stored
-- wait changes with this migration.
ALTER TABLE accounts ADD COLUMN freed_at INTEGER;

-- +goose Down
ALTER TABLE accounts DROP COLUMN freed_at;
