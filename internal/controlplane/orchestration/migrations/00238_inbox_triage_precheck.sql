-- Secretary triage Go pre-check (issue #1814): built-in pre-run check key on Routines and their run snapshots,
-- owner filter settings for the triage pre-check, and per-Routine pre-check state (source marks, gaps, carry, woke).

-- +goose Up
ALTER TABLE routines ADD COLUMN builtin_check TEXT NOT NULL DEFAULT '';
ALTER TABLE routine_runs ADD COLUMN builtin_check TEXT NOT NULL DEFAULT '';

CREATE TABLE inbox_triage_settings (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    settings_json TEXT    NOT NULL,
    updated_at    INTEGER NOT NULL
) STRICT;

CREATE TABLE inbox_triage_state (
    routine_id TEXT PRIMARY KEY REFERENCES routines (id) ON DELETE CASCADE,
    state_json TEXT    NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;

-- +goose Down
DROP TABLE inbox_triage_state;
DROP TABLE inbox_triage_settings;
ALTER TABLE routine_runs DROP COLUMN builtin_check;
ALTER TABLE routines DROP COLUMN builtin_check;
