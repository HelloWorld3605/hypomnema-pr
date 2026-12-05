-- name: UpsertGitHost :exec
INSERT INTO git_hosts (host, kind, created_at) VALUES (@host, @kind, @now)
ON CONFLICT (host) DO UPDATE SET kind = excluded.kind;

-- name: GetGitHost :one
SELECT * FROM git_hosts WHERE host = @host;

-- name: ListGitHosts :many
SELECT * FROM git_hosts ORDER BY host;

-- name: DeleteGitHost :execrows
DELETE FROM git_hosts WHERE host = @host;

-- name: CountOpenRunsOnHost :one
SELECT count(*) FROM runs WHERE status = 'open' AND repo IS NOT NULL AND repo_host = @host;

-- name: CountReposOnHost :one
SELECT count(*) FROM repos WHERE host = @host;

-- name: UpsertRepo :exec
INSERT INTO repos (name, host, path, base, connection, ssh_url, ssh_host_key, created_at)
VALUES (@name, @host, @path, @base, @connection, @ssh_url, @ssh_host_key, @now)
ON CONFLICT (name) DO UPDATE
SET host = excluded.host, path = excluded.path, base = excluded.base, connection = excluded.connection,
    ssh_url = excluded.ssh_url, ssh_host_key = excluded.ssh_host_key;

-- name: GetRepo :one
SELECT * FROM repos WHERE name = @name;

-- name: ListRepos :many
SELECT * FROM repos ORDER BY name;

-- name: DeleteRepo :execrows
DELETE FROM repos WHERE name = @name;

-- name: UpsertConnection :exec
-- @chats is a new Connection's "Use in chats" (issue #1412). A label connected again keeps its own: the owner's
-- choice while connecting again is set beside, with SetConnectionChats.
INSERT INTO connections (integration, label, account, secret, services, address, version, app_id, app_label,
    chats, created_at, updated_at)
VALUES (@integration, @label, @account, @secret, @services, @address, @version, @app_id, @app_label, @chats, @now,
    @now)
ON CONFLICT (integration, label) DO UPDATE
SET account = excluded.account, secret = excluded.secret, services = excluded.services,
    address = excluded.address, version = excluded.version, app_id = excluded.app_id, app_label = excluded.app_label,
    sign_in_failed = 0, git_name = NULL, git_email = NULL, git_secret_version_id = NULL,
    updated_at = excluded.updated_at;

-- name: SetConnectionSignInFailed :execrows
-- Whether the service refused the account the last time the control plane signed in. Only a change is written.
UPDATE connections SET sign_in_failed = @failed, updated_at = @now
WHERE integration = @integration AND label = @label AND sign_in_failed <> @failed;

-- name: SetConnectionAccess :execrows
-- What the account can do, action by action (issue #567). It is not a change of the Connection: updated_at stays.
UPDATE connections SET access = @access WHERE integration = @integration AND label = @label;

-- name: SetConnectionGitIdentity :execrows
-- The account a git host Connection's token belongs to (issue #991), read with the token of the vault secret
-- version @git_secret_version_id. It is kept only while that version is still the Connection's secret's current
-- one, so a read that ends after a newer token's never overwrites the newer account. It is not a change of the
-- Connection: updated_at stays.
UPDATE connections SET git_name = @git_name, git_email = @git_email, git_secret_version_id = @git_secret_version_id
WHERE integration = @integration AND label = @label
  AND EXISTS (SELECT 1 FROM secrets
              WHERE secrets.name = connections.secret AND secrets.current_version_id = @git_secret_version_id);

-- name: SetConnectionProxy :execrows
UPDATE connections SET proxy = @proxy, updated_at = @now WHERE integration = @integration AND label = @label;

-- name: SetConnectionDialAddress :execrows
UPDATE connections SET dial_address = @dial_address, updated_at = @now
WHERE integration = @integration AND label = @label;

-- name: SetConnectionTimeouts :execrows
-- The timeouts of a remote MCP server (issue #1772); NULL is the client's default.
UPDATE connections SET connect_timeout_ms = @connect_timeout_ms, call_timeout_ms = @call_timeout_ms, updated_at = @now
WHERE integration = @integration AND label = @label;

-- name: SetConnectionToolFilter :execrows
-- The tools of a remote MCP server agents are given (issue #1772): JSON arrays of names; NULL is none.
UPDATE connections SET tools_include = @tools_include, tools_exclude = @tools_exclude, updated_at = @now
WHERE integration = @integration AND label = @label;

-- name: SetConnectionChats :execrows
UPDATE connections SET chats = @chats, updated_at = @now WHERE integration = @integration AND label = @label;

-- name: SetConnectionWorkers :execrows
UPDATE connections SET workers = @workers, updated_at = @now WHERE integration = @integration AND label = @label;

-- name: ListWorkerConnections :many
SELECT integration, label FROM connections WHERE workers = 1 ORDER BY integration, label;

-- name: InsertAgentSession :exec
INSERT INTO agent_sessions (id, key_hash, dispatch_id, uses, created_at)
VALUES (@id, @key_hash, @dispatch_id, @uses, @now);

-- name: GetAgentSessionByHash :one
SELECT * FROM agent_sessions WHERE key_hash = @key_hash AND revoked_at IS NULL;

-- name: RevokeAgentSessionsOfDispatch :execrows
UPDATE agent_sessions SET revoked_at = @now, revoke_reason = @reason
WHERE dispatch_id = @dispatch_id AND revoked_at IS NULL;

-- name: RevokeAgentSessionsOfNode :exec
-- The agent sessions of a removed node's Dispatches (issue #996).
UPDATE agent_sessions SET revoked_at = @now, revoke_reason = @reason
WHERE revoked_at IS NULL AND dispatch_id IN (SELECT id FROM dispatches WHERE node_id = CAST(@node_id AS TEXT));

-- name: TouchAgentSession :exec
-- A session's last use, written at most once an hour (issue #996).
UPDATE agent_sessions SET last_used_at = CAST(@now AS INTEGER)
WHERE id = @id AND (last_used_at IS NULL OR last_used_at <= CAST(@before AS INTEGER));

-- name: ListDispatchesWithAgentSessions :many
SELECT DISTINCT dispatch_id FROM agent_sessions WHERE revoked_at IS NULL ORDER BY dispatch_id;

-- name: UpsertIntegrationClient :exec
INSERT INTO integration_clients (integration, client_id, secret, created_at, updated_at)
VALUES (@integration, @client_id, @secret, @now, @now)
ON CONFLICT (integration) DO UPDATE
SET client_id = excluded.client_id, secret = excluded.secret, updated_at = excluded.updated_at;

-- name: GetIntegrationClient :one
SELECT * FROM integration_clients WHERE integration = @integration;

-- name: ListIntegrationClientsBySecret :many
SELECT * FROM integration_clients WHERE secret = @secret ORDER BY integration;

-- name: GetConnection :one
SELECT * FROM connections WHERE integration = @integration AND label = @label;

-- name: ListConnections :many
SELECT * FROM connections ORDER BY integration, created_at, label;

-- name: ListConnectionsOf :many
SELECT * FROM connections WHERE integration = @integration ORDER BY created_at, label;

-- name: SecretReadVersionExists :one
-- A read can race deletion or refresh. Do not release a value unless its version is still in the vault when
-- its audit row commits. A later removal can then retain the sealed version using that same row.
SELECT CAST(EXISTS (SELECT 1 FROM secret_versions WHERE id = @id) AS BOOLEAN);

-- name: InsertSecretRead :exec
-- A worker's read names its Dispatch's Run, read from the Dispatch in the same write.
INSERT INTO secret_reads (secret, token_id, actor, tool, bot, chat_id, run_id, dispatch_id, version_id, created_at)
VALUES (@secret, @token_id, @actor, @tool, @bot, @chat_id,
        COALESCE((SELECT t.run_id FROM dispatches d JOIN tasks t ON t.id = d.task_id WHERE d.id = @dispatch_id), ''),
        @dispatch_id, @version_id, @now);

-- name: ListSecretReads :many
-- The newest reads, of one secret or, with an empty name, of all.
SELECT id, secret, token_id, actor, tool, bot, chat_id, run_id, dispatch_id, created_at FROM secret_reads
WHERE secret = @secret OR @secret = '' ORDER BY id DESC LIMIT @lim;

-- name: ListSecretsReadByTool :many
-- The secrets, and the versions of them, an agent read through its tool, whose values are masked.
SELECT DISTINCT secret, version_id FROM secret_reads WHERE tool = 1 ORDER BY secret, version_id;


-- name: ListConnectionsBySecret :many
SELECT * FROM connections WHERE secret = @secret ORDER BY integration, label;

-- name: DeleteConnection :execrows
DELETE FROM connections WHERE integration = @integration AND label = @label;

-- name: ListUserConnectionsOfApp :many
-- The user Connections that sign in with an app Connection's app (issue #468).
SELECT label FROM connections WHERE integration = @integration AND app_label = @app_label ORDER BY label;

-- name: CountReposUsingConnection :one
SELECT count(*) FROM repos WHERE host = @host AND connection = @connection;

-- name: ConnectionOfRepo :one
-- The Connection a repository registered at this host and path names; several names may register one repository.
SELECT connection FROM repos
WHERE host = @host AND path = @path AND connection IS NOT NULL ORDER BY name LIMIT 1;

-- name: SSHURLOfRepo :one
-- The SSH address a repository registered at this host and path is cloned from (issue #625).
SELECT ssh_url FROM repos
WHERE host = @host AND path = @path AND ssh_url IS NOT NULL ORDER BY name LIMIT 1;

-- name: SSHOfDispatch :one
-- The SSH address and host keys of the repository a Dispatch's Run works on, when it is registered with an
-- address (issue #625).
SELECT repos.ssh_url, repos.ssh_host_key FROM dispatches
JOIN tasks ON tasks.id = dispatches.task_id
JOIN runs ON runs.id = tasks.run_id
JOIN repos ON repos.host = runs.repo_host AND repos.path = runs.repo
WHERE dispatches.id = @dispatch_id AND repos.ssh_url IS NOT NULL
ORDER BY repos.name LIMIT 1;

-- name: DispatchCredentialsEnded :one
-- Whether what a Dispatch's keys hang from has ended (issue #996): the coordinator token that created its Run is
-- revoked, or its node removed or being removed (a provider's machine deleting or failing to be). A key is not made then, in the transaction that would make it, so an offer read
-- before the revocation and sent after it carries none. A Dispatch not found is not refused here.
SELECT count(*) FROM dispatches d
LEFT JOIN nodes n ON n.id = d.node_id
LEFT JOIN tasks t ON t.id = d.task_id
LEFT JOIN runs r ON r.id = t.run_id
LEFT JOIN client_tokens c ON c.id = r.coordinator_token_id
WHERE d.id = @dispatch_id
  AND (n.status = 'deleted' OR n.machine_state IN ('deleting', 'delete_failed') OR c.revoked_at IS NOT NULL);
