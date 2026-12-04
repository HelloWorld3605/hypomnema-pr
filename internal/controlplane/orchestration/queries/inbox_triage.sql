-- Owner filter settings and per-Routine state for the secretary triage Go pre-check (issue #1814).

-- name: GetInboxTriageSettings :one
SELECT settings_json, updated_at FROM inbox_triage_settings WHERE id = 1;

-- name: UpsertInboxTriageSettings :exec
INSERT INTO inbox_triage_settings (id, settings_json, updated_at)
VALUES (1, @settings_json, @now)
ON CONFLICT (id) DO UPDATE SET settings_json = excluded.settings_json, updated_at = excluded.updated_at;

-- name: GetInboxTriageState :one
SELECT state_json, updated_at FROM inbox_triage_state WHERE routine_id = @routine_id;

-- name: UpsertInboxTriageState :exec
INSERT INTO inbox_triage_state (routine_id, state_json, updated_at)
VALUES (@routine_id, @state_json, @now)
ON CONFLICT (routine_id) DO UPDATE SET state_json = excluded.state_json, updated_at = excluded.updated_at;
