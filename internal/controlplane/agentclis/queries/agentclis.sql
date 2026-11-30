-- The agent CLIs the control plane names for the fleet (issue #919).

-- name: FleetOn :one
SELECT enabled FROM agent_cli_fleet WHERE id = 1;

-- name: SetFleetOn :exec
UPDATE agent_cli_fleet SET enabled = @enabled, updated_at = @now WHERE id = 1;

-- name: ListAgentCLIs :many
SELECT name, fixed_version, retry, latest, looked_at, lookup_error FROM agent_clis ORDER BY name;

-- The release each CLI names now: the fixed version, else the latest a lookup found; none before a lookup found one.
-- name: AgentCLITargets :many
SELECT c.name, c.retry, r.version, r.files
FROM agent_clis c
LEFT JOIN agent_cli_releases r ON r.cli = c.name AND r.version = COALESCE(c.fixed_version, c.latest)
ORDER BY c.name;

-- name: SetAgentCLIFixed :execrows
UPDATE agent_clis SET fixed_version = @fixed_version, updated_at = @now WHERE name = @name;

-- A person's retry only raises the count: a node takes a lower one for a new try at once (#1591).
-- name: RaiseAgentCLIRetry :execrows
UPDATE agent_clis SET retry = retry + 1, updated_at = @now WHERE name = @name;

-- name: AgentCLILookedUp :exec
UPDATE agent_clis SET latest = @latest, looked_at = CAST(@now AS INTEGER), lookup_error = NULL,
    updated_at = CAST(@now AS INTEGER)
WHERE name = @name;

-- A failed lookup keeps the last good one.
-- name: AgentCLILookupFailed :exec
UPDATE agent_clis SET looked_at = CAST(@now AS INTEGER), lookup_error = @lookup_error,
    updated_at = CAST(@now AS INTEGER) WHERE name = @name;

-- A release published again with other files is another release: a node's use of the old files is not its.
-- name: SaveAgentCLIRelease :exec
INSERT INTO agent_cli_releases (cli, version, files, found_at) VALUES (@cli, @version, @files, @now)
ON CONFLICT (cli, version) DO UPDATE SET files = excluded.files,
    passed_at = CASE WHEN agent_cli_releases.files = excluded.files THEN agent_cli_releases.passed_at END;

-- name: KeepAgentCLIPin :exec
INSERT INTO agent_cli_releases (cli, version, files, found_at) VALUES (@cli, @version, @files, @now)
ON CONFLICT (cli, version) DO NOTHING;

-- name: GetAgentCLIRelease :one
SELECT cli, version, files, found_at, passed_at FROM agent_cli_releases WHERE cli = @cli AND version = @version;

-- name: ListAgentCLIReleases :many
SELECT cli, version, files, found_at, passed_at FROM agent_cli_releases ORDER BY cli, found_at DESC, version DESC;

-- name: AgentCLIPassed :exec
UPDATE agent_cli_releases SET passed_at = CAST(@now AS INTEGER) WHERE cli = @cli AND version = @version AND passed_at IS NULL;
