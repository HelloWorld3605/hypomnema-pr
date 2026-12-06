-- name: UpsertGatewayModel :exec
INSERT INTO gateway_models (name, capability, source, created_at, updated_at)
VALUES (@name, @capability, @source, @now, @now)
ON CONFLICT (name) DO UPDATE SET capability = excluded.capability, source = excluded.source,
                                 updated_at = excluded.updated_at;

-- name: DeleteGatewayModelTargets :exec
DELETE FROM gateway_model_targets WHERE model = @model;

-- name: InsertGatewayModelTarget :exec
INSERT INTO gateway_model_targets (model, position, provider, upstream_model)
VALUES (@model, @position, @provider, @upstream_model);

-- name: GetGatewayModel :one
SELECT * FROM gateway_models WHERE name = @name;

-- name: ListGatewayModels :many
SELECT * FROM gateway_models ORDER BY name;

-- name: ListGatewayModelTargets :many
SELECT * FROM gateway_model_targets ORDER BY model, position;

-- name: ListGatewayModelTargetsOf :many
SELECT * FROM gateway_model_targets WHERE model = @model ORDER BY position;

-- name: DeleteGatewayModel :execrows
DELETE FROM gateway_models WHERE name = @name;

-- name: InsertGatewayKey :exec
INSERT INTO gateway_keys (id, name, key_hash, key_prefix, models, endpoints, dispatch_id, chat_id, bot_id, created_at,
                          secret_version_id, masked_value, coordinator_token_id,
                          expires_at, rpm_limit, tpm_limit, token_quota, omit_error_text)
VALUES (@id, @name, @key_hash, @key_prefix, @models, @endpoints, @dispatch_id, @chat_id, @bot_id, @now,
        @secret_version_id, @masked_value, @coordinator_token_id,
        @expires_at, @rpm_limit, @tpm_limit, @token_quota, @omit_error_text);

-- name: RevokeGatewayKeysOfChat :execrows
UPDATE gateway_keys SET revoked_at = @now, revoke_reason = @reason WHERE chat_id = @chat_id AND revoked_at IS NULL;

-- name: RevokeGatewayKeysOfDeletedChat :exec
-- A deleted chat's keys (issue #405): revoked and kept, so the usage records stay whole, and they lose the chat, as
-- its Runs do (issue #484). Recording the old chat id in deleted_chat_id keeps all keys of the same deleted chat
-- (e.g. across model changes) grouped together in Usage By Task (issue #2168).
UPDATE gateway_keys SET revoke_reason = CASE WHEN revoked_at IS NULL THEN @reason ELSE revoke_reason END,
                        revoked_at = coalesce(revoked_at, @now),
                        deleted_chat_id = chat_id,
                        chat_id = NULL
WHERE chat_id = CAST(@chat_id AS TEXT);

-- name: RevokeGatewayChatKeys :execrows
UPDATE gateway_keys SET revoked_at = @now, revoke_reason = @reason WHERE chat_id IS NOT NULL AND revoked_at IS NULL;

-- name: RevokeGatewayKeysOfDispatch :execrows
UPDATE gateway_keys SET revoked_at = @now, revoke_reason = @reason
WHERE dispatch_id = @dispatch_id AND revoked_at IS NULL;

-- name: RevokeGatewayKeysOfCoordinatorToken :exec
-- A revoked coordinator token's children (issue #996): the keys of the chats whose pi ran under it, and the keys of
-- the Dispatches of the Runs it created.
UPDATE gateway_keys SET revoked_at = @now, revoke_reason = @reason
WHERE revoked_at IS NULL AND (coordinator_token_id = CAST(@token_id AS TEXT) OR dispatch_id IN (
    SELECT d.id FROM dispatches d JOIN tasks t ON t.id = d.task_id JOIN runs r ON r.id = t.run_id
    WHERE r.coordinator_token_id = CAST(@token_id AS TEXT)));

-- name: RevokeGatewayKeysOfNode :exec
-- The keys of a removed node's Dispatches (issue #996).
UPDATE gateway_keys SET revoked_at = @now, revoke_reason = @reason
WHERE revoked_at IS NULL AND dispatch_id IN (SELECT id FROM dispatches WHERE node_id = CAST(@node_id AS TEXT));

-- name: RevokeGatewayKeysOfBot :exec
-- A deleted Bot's keys (issue #996), kept for the usage they name.
UPDATE gateway_keys SET revoked_at = @now, revoke_reason = @reason
WHERE revoked_at IS NULL AND bot_id = CAST(@bot_id AS TEXT);

-- name: TouchGatewayKey :exec
-- A key's last use, written at most once an hour (issue #996), as a node token's is.
UPDATE gateway_keys SET last_used_at = CAST(@now AS INTEGER)
WHERE id = @id AND (last_used_at IS NULL OR last_used_at <= CAST(@before AS INTEGER));

-- name: ListDispatchesWithGatewayKeys :many
SELECT DISTINCT dispatch_id FROM gateway_keys WHERE dispatch_id IS NOT NULL AND revoked_at IS NULL;

-- name: GetGatewayKey :one
SELECT * FROM gateway_keys WHERE id = @id;

-- name: GetLiveOwnerGatewayKey :one
SELECT * FROM gateway_keys WHERE id = @id AND revoked_at IS NULL
  AND dispatch_id IS NULL AND chat_id IS NULL AND bot_id IS NULL;

-- name: UpdateGatewayKey :one
UPDATE OR IGNORE gateway_keys
SET name = coalesce(sqlc.narg(name), name),
    models = coalesce(sqlc.narg(models), models),
    endpoints = CASE WHEN CAST(sqlc.arg(set_endpoints) AS BOOLEAN) THEN sqlc.narg(endpoints) ELSE endpoints END,
    expires_at = CASE WHEN CAST(sqlc.arg(set_expires_at) AS BOOLEAN) THEN sqlc.narg(expires_at) ELSE expires_at END,
    rpm_limit = CASE WHEN CAST(sqlc.arg(set_rpm_limit) AS BOOLEAN) THEN sqlc.narg(rpm_limit) ELSE rpm_limit END,
    tpm_limit = CASE WHEN CAST(sqlc.arg(set_tpm_limit) AS BOOLEAN) THEN sqlc.narg(tpm_limit) ELSE tpm_limit END,
    token_quota = CASE WHEN CAST(sqlc.arg(set_token_quota) AS BOOLEAN) THEN sqlc.narg(token_quota) ELSE token_quota END
WHERE id = @id RETURNING *;

-- name: RotateGatewayKey :one
UPDATE gateway_keys
SET key_hash = @key_hash, key_prefix = @key_prefix, secret_version_id = @secret_version_id, masked_value = @masked_value
WHERE id = @id AND revoked_at IS NULL RETURNING *;

-- name: ResetGatewayKeyQuota :one
UPDATE gateway_keys SET quota_reset_at = @now WHERE id = @id AND revoked_at IS NULL RETURNING *;

-- name: GatewayKeyUsedTokens :one
SELECT CAST(COALESCE(SUM(prompt_tokens + completion_tokens), 0) AS INTEGER) AS total_tokens
FROM gateway_usage
WHERE key_id = @key_id AND created_at >= @since;

-- The newest live key for calls on a Dispatch's behalf (issues #354, #1500).
-- name: GetLiveGatewayKeyOfDispatch :one
SELECT * FROM gateway_keys WHERE dispatch_id = @dispatch_id AND revoked_at IS NULL
ORDER BY created_at DESC, rowid DESC LIMIT 1;

-- The newest key of a chat, working or not (issue #723): a voice message heard before the chat's pi starts is
-- recorded on it. Two keys made in the same millisecond are told apart by their rowid, the order they were made.
-- name: GetLatestGatewayKeyOfChat :one
SELECT * FROM gateway_keys WHERE chat_id = @chat_id ORDER BY created_at DESC, rowid DESC LIMIT 1;

-- name: GetLatestGatewayKeyOfDispatch :one
SELECT * FROM gateway_keys WHERE dispatch_id = @dispatch_id ORDER BY created_at DESC, rowid DESC LIMIT 1;

-- name: GetGatewayKeyByHash :one
SELECT * FROM gateway_keys WHERE key_hash = @key_hash;

-- name: ListGatewayKeys :many
SELECT * FROM gateway_keys ORDER BY name;

-- name: GatewayKeysLastUsed :many
SELECT key_id, CAST(MAX(created_at) AS INTEGER) AS last_used FROM gateway_usage GROUP BY key_id;

-- name: GatewayKeyLastUsed :one
SELECT created_at FROM gateway_usage WHERE key_id = @key_id ORDER BY created_at DESC LIMIT 1;

-- name: RevokeGatewayKey :execrows
UPDATE gateway_keys SET revoked_at = @now, revoke_reason = @reason, secret_version_id = NULL, masked_value = ''
WHERE id = @id AND revoked_at IS NULL;

-- name: InsertGatewayUsage :exec
INSERT INTO gateway_usage (id, key_id, model, provider, upstream_model, stream, attempts, outcome, status,
                           prompt_tokens, completion_tokens, cached_tokens, reasoning_tokens, estimated, duration_ms,
                           account_id, error, cache_write_tokens, cache_write_1h_tokens, cost_micros, priced_model,
                           audio_ms, characters, web_searches, images, ttft_ms, video_id, video_rev, cooling_code,
                           refusal, moved_on_reason, effort, created_at)
VALUES (@id, @key_id, @model, @provider, @upstream_model, @stream, @attempts, @outcome, @status,
        @prompt_tokens, @completion_tokens, @cached_tokens, @reasoning_tokens, @estimated, @duration_ms,
        @account_id, @error, @cache_write_tokens, @cache_write_1h_tokens, @cost_micros, @priced_model,
        @audio_ms, @characters, @web_searches, @images, @ttft_ms, @video_id, @video_rev, @cooling_code,
        @refusal, @moved_on_reason, sqlc.narg('effort'), @now);

-- name: InsertWorkerUsage :execrows
-- A turn of a worker that called its model from its node (issue #2118), under an id its Dispatch and turn make, so a
-- report sent again writes nothing: none when the row is there.
INSERT INTO gateway_usage (id, key_id, model, provider, upstream_model, stream, attempts, outcome, status,
                           prompt_tokens, completion_tokens, cached_tokens, reasoning_tokens, estimated, duration_ms,
                           account_id, error, cache_write_tokens, cache_write_1h_tokens, cost_micros, priced_model,
                           source, effort, created_at)
VALUES (@id, @key_id, @model, @provider, @upstream_model, 0, 1, 'ok', 0,
        @prompt_tokens, @completion_tokens, @cached_tokens, @reasoning_tokens, 0, @duration_ms,
        @account_id, '', @cache_write_tokens, 0, @cost_micros, @priced_model, 'worker', sqlc.narg('effort'), @created_at)
ON CONFLICT (id) DO NOTHING;

-- name: AddGatewayUsageDaily :exec
-- One request added to the daily ledger (issue #856), in the transaction that writes its row: its UTC day, and the
-- caller its key counts under, as UsageByKey groups them, without the key.
INSERT INTO gateway_usage_daily (day, caller, model, provider, upstream_model, account_id, effort, requests, ok, failed,
                                 client_gone, no_account, prompt_tokens, completion_tokens, cached_tokens, reasoning_tokens,
                                 cache_write_tokens, web_searches, audio_ms, characters, images, cost_micros, unpriced,
                                 ok_duration_ms, ttft_ms, ttft_count, generation_ms, generation_tokens,
                                 estimated_requests, estimated_prompt_tokens, measured_prompt_tokens, measured_cached_tokens,
                                 policy_refusals)
SELECT CAST(@day AS INTEGER),
       CAST(CASE
           WHEN k.bot_id IS NOT NULL THEN k.bot_id
           WHEN k.dispatch_id IS NOT NULL OR (k.name LIKE 'dispatch-%' AND length(k.name) = 35) THEN 'workers'
           WHEN k.chat_id IS NOT NULL OR (k.name LIKE 'chat-%' AND length(k.name) = 31) THEN 'chats'
           ELSE 'owner' END AS TEXT),
       CAST(@model AS TEXT), CAST(@provider AS TEXT), CAST(@upstream_model AS TEXT), CAST(@account_id AS TEXT),
       CAST(@effort AS TEXT), 1,
       CAST(@ok AS INTEGER), CAST(@failed AS INTEGER), CAST(@client_gone AS INTEGER), CAST(@no_account AS INTEGER),
       CAST(@prompt_tokens AS INTEGER), CAST(@completion_tokens AS INTEGER), CAST(@cached_tokens AS INTEGER),
       CAST(@reasoning_tokens AS INTEGER), CAST(@cache_write_tokens AS INTEGER), CAST(@web_searches AS INTEGER),
       CAST(@audio_ms AS INTEGER), CAST(@characters AS INTEGER), CAST(@images AS INTEGER),
       CAST(@cost_micros AS INTEGER), CAST(@unpriced AS INTEGER), CAST(@ok_duration_ms AS INTEGER),
       CAST(@ttft_ms AS INTEGER), CAST(@ttft_count AS INTEGER), CAST(@generation_ms AS INTEGER),
       CAST(@generation_tokens AS INTEGER), CAST(@estimated AS INTEGER),
       CASE WHEN @estimated = 1 THEN @prompt_tokens ELSE 0 END,
       CASE WHEN @estimated = 0 THEN @prompt_tokens ELSE 0 END,
       CASE WHEN @estimated = 0 THEN @cached_tokens ELSE 0 END, CAST(@policy_refusals AS INTEGER)
FROM gateway_keys k WHERE k.id = CAST(@key_id AS TEXT)
ON CONFLICT (day, caller, model, provider, upstream_model, account_id, effort) DO UPDATE SET
    requests = requests + excluded.requests, ok = ok + excluded.ok, failed = failed + excluded.failed,
    client_gone = client_gone + excluded.client_gone, no_account = no_account + excluded.no_account,
    prompt_tokens = prompt_tokens + excluded.prompt_tokens,
    completion_tokens = completion_tokens + excluded.completion_tokens,
    cached_tokens = cached_tokens + excluded.cached_tokens, reasoning_tokens = reasoning_tokens + excluded.reasoning_tokens,
    cache_write_tokens = cache_write_tokens + excluded.cache_write_tokens,
    web_searches = web_searches + excluded.web_searches, audio_ms = audio_ms + excluded.audio_ms,
    characters = characters + excluded.characters, images = images + excluded.images,
    cost_micros = cost_micros + excluded.cost_micros, unpriced = unpriced + excluded.unpriced,
    ok_duration_ms = ok_duration_ms + excluded.ok_duration_ms, ttft_ms = ttft_ms + excluded.ttft_ms,
    ttft_count = ttft_count + excluded.ttft_count, generation_ms = generation_ms + excluded.generation_ms,
    generation_tokens = generation_tokens + excluded.generation_tokens,
    estimated_requests = estimated_requests + excluded.estimated_requests,
    estimated_prompt_tokens = estimated_prompt_tokens + excluded.estimated_prompt_tokens,
    measured_prompt_tokens = measured_prompt_tokens + excluded.measured_prompt_tokens,
    measured_cached_tokens = measured_cached_tokens + excluded.measured_cached_tokens,
    policy_refusals = policy_refusals + excluded.policy_refusals;

-- name: ListGatewayUsageDaily :many
-- The ledger's rows from a UTC day on, for the periods longer than the request rows are kept.
SELECT * FROM gateway_usage_daily WHERE day >= @since ORDER BY day, caller, model, provider, upstream_model, account_id, effort;

-- name: ListPerformanceSamples :many
-- The requests to the text models since a moment (issue #856), for the speed by provider and model and by
-- account: the percentiles need each request, not sums.
SELECT provider, upstream_model, account_id, outcome, duration_ms, ttft_ms, completion_tokens, estimated, cost_micros
FROM gateway_usage
WHERE created_at >= @since AND model NOT LIKE 'web/%' AND model NOT LIKE 'audio/%' AND model NOT LIKE 'image/%'
ORDER BY created_at;

-- name: ListGatewayUsage :many
SELECT u.*, k.name AS key_name FROM gateway_usage u JOIN gateway_keys k ON k.id = u.key_id
ORDER BY u.created_at DESC, u.rowid DESC LIMIT @row_limit;

-- The Usage page (issue #199, step 4). A request failed when its outcome is upstream_error, transport_error or
-- truncated; a client that left is not the gateway's failure.

-- name: UsageTotals :one
SELECT CAST(COUNT(*) AS INTEGER) AS requests,
       CAST(COALESCE(SUM(outcome IN ('upstream_error', 'transport_error', 'truncated')), 0) AS INTEGER) AS failed,
       CAST(COALESCE(SUM(prompt_tokens), 0) AS INTEGER) AS prompt_tokens,
       CAST(COALESCE(SUM(CASE WHEN estimated = 0 THEN cached_tokens ELSE 0 END), 0) AS INTEGER) AS cached_tokens,
       CAST(COALESCE(SUM(estimated = 1), 0) AS INTEGER) AS estimated_requests,
       CAST(COALESCE(SUM(CASE WHEN estimated = 1 THEN prompt_tokens ELSE 0 END), 0) AS INTEGER) AS estimated_prompt_tokens,
       CAST(COALESCE(SUM(CASE WHEN estimated = 0 THEN prompt_tokens ELSE 0 END), 0) AS INTEGER) AS measured_prompt_tokens,
       CAST(COALESCE(SUM(completion_tokens), 0) AS INTEGER) AS completion_tokens,
       CAST(COALESCE(SUM(reasoning_tokens), 0) AS INTEGER) AS reasoning_tokens,
       CAST(COALESCE(SUM(web_searches), 0) AS INTEGER) AS web_searches,
       CAST(COALESCE(SUM(audio_ms), 0) AS INTEGER) AS audio_ms,
       CAST(COALESCE(SUM(characters), 0) AS INTEGER) AS characters,
       CAST(COALESCE(SUM(images), 0) AS INTEGER) AS images,
       CAST(COALESCE(SUM(cost_micros), 0) AS INTEGER) AS cost_micros,
       CAST(COALESCE(SUM(cost_micros IS NULL AND prompt_tokens + completion_tokens + web_searches + audio_ms + characters > 0), 0) AS INTEGER) AS unpriced
FROM gateway_usage WHERE created_at >= @since;

-- name: UsageBuckets :many
SELECT CAST((created_at - @origin) / @bucket_ms AS INTEGER) AS bucket,
       CAST(COUNT(*) AS INTEGER) AS requests,
       CAST(SUM(outcome IN ('upstream_error', 'transport_error', 'truncated')) AS INTEGER) AS failed,
       CAST(SUM(prompt_tokens) AS INTEGER) AS prompt_tokens,
       CAST(SUM(CASE WHEN estimated = 0 THEN cached_tokens ELSE 0 END) AS INTEGER) AS cached_tokens,
       CAST(SUM(estimated = 1) AS INTEGER) AS estimated_requests,
       CAST(SUM(CASE WHEN estimated = 1 THEN prompt_tokens ELSE 0 END) AS INTEGER) AS estimated_prompt_tokens,
       CAST(SUM(CASE WHEN estimated = 0 THEN prompt_tokens ELSE 0 END) AS INTEGER) AS measured_prompt_tokens,
       CAST(SUM(completion_tokens) AS INTEGER) AS completion_tokens,
       CAST(SUM(reasoning_tokens) AS INTEGER) AS reasoning_tokens,
       CAST(SUM(web_searches) AS INTEGER) AS web_searches,
       CAST(SUM(audio_ms) AS INTEGER) AS audio_ms,
       CAST(SUM(characters) AS INTEGER) AS characters,
       CAST(SUM(images) AS INTEGER) AS images,
       CAST(COALESCE(SUM(cost_micros), 0) AS INTEGER) AS cost_micros,
       CAST(COALESCE(SUM(cost_micros IS NULL AND prompt_tokens + completion_tokens + web_searches + audio_ms + characters > 0), 0) AS INTEGER) AS unpriced
FROM gateway_usage WHERE created_at >= @origin
GROUP BY bucket ORDER BY bucket;

-- name: UsageByModel :many
-- One row for each model, provider and effort a request asked for ('' when none was recorded).
SELECT model AS name,
       provider,
       CAST(COALESCE(effort, '') AS TEXT) AS effort,
       CAST(COUNT(*) AS INTEGER) AS requests,
       CAST(SUM(outcome IN ('upstream_error', 'transport_error', 'truncated')) AS INTEGER) AS failed,
       CAST(SUM(prompt_tokens) AS INTEGER) AS prompt_tokens,
       CAST(SUM(CASE WHEN estimated = 0 THEN cached_tokens ELSE 0 END) AS INTEGER) AS cached_tokens,
       CAST(SUM(estimated = 1) AS INTEGER) AS estimated_requests,
       CAST(SUM(CASE WHEN estimated = 1 THEN prompt_tokens ELSE 0 END) AS INTEGER) AS estimated_prompt_tokens,
       CAST(SUM(CASE WHEN estimated = 0 THEN prompt_tokens ELSE 0 END) AS INTEGER) AS measured_prompt_tokens,
       CAST(SUM(completion_tokens) AS INTEGER) AS completion_tokens,
       CAST(SUM(reasoning_tokens) AS INTEGER) AS reasoning_tokens,
       CAST(SUM(web_searches) AS INTEGER) AS web_searches,
       CAST(SUM(audio_ms) AS INTEGER) AS audio_ms,
       CAST(SUM(characters) AS INTEGER) AS characters,
       CAST(SUM(images) AS INTEGER) AS images,
       CAST(COALESCE(SUM(cost_micros), 0) AS INTEGER) AS cost_micros,
       CAST(COALESCE(SUM(cost_micros IS NULL AND prompt_tokens + completion_tokens + web_searches + audio_ms + characters > 0), 0) AS INTEGER) AS unpriced
FROM gateway_usage WHERE created_at >= @since
GROUP BY model, provider, 3 ORDER BY SUM(prompt_tokens + completion_tokens) DESC, model, provider, 3;

-- name: UsageByKey :many
-- A key the control plane made for a chat's pi counts under the chat's Bot, and one made for a worker's Dispatch
-- under the workers (issue #626): each pi and each Dispatch gets a new key, named at random. A chat key made before
-- keys named their Bot, whose chat was deleted since, is told by its name alone (chat- or dispatch- and an id).
-- The owner's own keys count each under its name.
SELECT CAST(CASE
         WHEN k.bot_id IS NOT NULL THEN k.bot_id
         WHEN k.dispatch_id IS NOT NULL OR (k.name LIKE 'dispatch-%' AND length(k.name) = 35) THEN 'workers'
         WHEN k.chat_id IS NOT NULL OR (k.name LIKE 'chat-%' AND length(k.name) = 31) THEN 'chats'
         ELSE k.id END AS TEXT) AS id,
       CAST(CASE
         WHEN k.bot_id IS NOT NULL OR k.dispatch_id IS NOT NULL OR k.chat_id IS NOT NULL
           OR (k.name LIKE 'dispatch-%' AND length(k.name) = 35) OR (k.name LIKE 'chat-%' AND length(k.name) = 31)
           THEN '' ELSE k.name END AS TEXT) AS name,
       CAST(COUNT(*) AS INTEGER) AS requests,
       CAST(SUM(u.outcome IN ('upstream_error', 'transport_error', 'truncated')) AS INTEGER) AS failed,
       CAST(SUM(u.prompt_tokens) AS INTEGER) AS prompt_tokens,
       CAST(SUM(CASE WHEN u.estimated = 0 THEN u.cached_tokens ELSE 0 END) AS INTEGER) AS cached_tokens,
       CAST(SUM(u.estimated = 1) AS INTEGER) AS estimated_requests,
       CAST(SUM(CASE WHEN u.estimated = 1 THEN u.prompt_tokens ELSE 0 END) AS INTEGER) AS estimated_prompt_tokens,
       CAST(SUM(CASE WHEN u.estimated = 0 THEN u.prompt_tokens ELSE 0 END) AS INTEGER) AS measured_prompt_tokens,
       CAST(SUM(u.completion_tokens) AS INTEGER) AS completion_tokens,
       CAST(SUM(u.reasoning_tokens) AS INTEGER) AS reasoning_tokens,
       CAST(SUM(u.web_searches) AS INTEGER) AS web_searches,
       CAST(SUM(u.audio_ms) AS INTEGER) AS audio_ms,
       CAST(SUM(u.characters) AS INTEGER) AS characters,
       CAST(SUM(u.images) AS INTEGER) AS images,
       CAST(COALESCE(SUM(u.cost_micros), 0) AS INTEGER) AS cost_micros,
       CAST(COALESCE(SUM(u.cost_micros IS NULL AND u.prompt_tokens + u.completion_tokens + u.web_searches + u.audio_ms + u.characters > 0), 0) AS INTEGER) AS unpriced
FROM gateway_usage u JOIN gateway_keys k ON k.id = u.key_id WHERE u.created_at >= @since
GROUP BY 1, 2 ORDER BY SUM(u.prompt_tokens + u.completion_tokens) DESC, 2, 1;

-- name: UsageByAccount :many
SELECT account_id AS id,
       CAST(COUNT(*) AS INTEGER) AS requests,
       CAST(SUM(outcome IN ('upstream_error', 'transport_error', 'truncated')) AS INTEGER) AS failed,
       CAST(SUM(prompt_tokens) AS INTEGER) AS prompt_tokens,
       CAST(SUM(CASE WHEN estimated = 0 THEN cached_tokens ELSE 0 END) AS INTEGER) AS cached_tokens,
       CAST(SUM(estimated = 1) AS INTEGER) AS estimated_requests,
       CAST(SUM(CASE WHEN estimated = 1 THEN prompt_tokens ELSE 0 END) AS INTEGER) AS estimated_prompt_tokens,
       CAST(SUM(CASE WHEN estimated = 0 THEN prompt_tokens ELSE 0 END) AS INTEGER) AS measured_prompt_tokens,
       CAST(SUM(completion_tokens) AS INTEGER) AS completion_tokens,
       CAST(SUM(reasoning_tokens) AS INTEGER) AS reasoning_tokens,
       CAST(SUM(web_searches) AS INTEGER) AS web_searches,
       CAST(SUM(audio_ms) AS INTEGER) AS audio_ms,
       CAST(SUM(characters) AS INTEGER) AS characters,
       CAST(SUM(images) AS INTEGER) AS images,
       CAST(COALESCE(SUM(cost_micros), 0) AS INTEGER) AS cost_micros,
       CAST(COALESCE(SUM(cost_micros IS NULL AND prompt_tokens + completion_tokens + web_searches + audio_ms + characters > 0), 0) AS INTEGER) AS unpriced
FROM gateway_usage WHERE created_at >= @since AND account_id != ''
GROUP BY account_id ORDER BY SUM(prompt_tokens + completion_tokens) DESC, account_id;

-- name: ListUsageRequests :many
SELECT u.*, k.name AS key_name FROM gateway_usage u JOIN gateway_keys k ON k.id = u.key_id
WHERE u.created_at >= @since
  AND (CAST(@failed_only AS INTEGER) = 0 OR u.outcome IN ('upstream_error', 'transport_error', 'truncated'))
  AND (
    CAST(@status AS TEXT) = ''
    OR CAST(@status AS TEXT) = 'all'
    OR (CAST(@status AS TEXT) = 'ok' AND u.outcome = 'ok')
    OR (CAST(@status AS TEXT) = 'failed' AND u.outcome IN ('upstream_error', 'transport_error', 'truncated'))
    OR (CAST(@status AS TEXT) = 'retried' AND u.attempts > 1)
  )
  AND (CAST(@provider AS TEXT) = '' OR u.provider = CAST(@provider AS TEXT))
  AND (CAST(@model AS TEXT) = '' OR u.model = CAST(@model AS TEXT))
  AND (CAST(@key_id AS TEXT) = '' OR u.key_id = CAST(@key_id AS TEXT))
  AND (CAST(@account_id AS TEXT) = '' OR u.account_id = CAST(@account_id AS TEXT))
  AND (CAST(@source AS TEXT) = '' OR u.source = CAST(@source AS TEXT))
  AND (
    CAST(@search AS TEXT) = ''
    OR INSTR(LOWER(u.model), LOWER(CAST(@search AS TEXT))) > 0
    OR INSTR(LOWER(u.upstream_model), LOWER(CAST(@search AS TEXT))) > 0
    OR INSTR(LOWER(u.provider), LOWER(CAST(@search AS TEXT))) > 0
    OR INSTR(LOWER(k.name), LOWER(CAST(@search AS TEXT))) > 0
    OR INSTR(LOWER(u.error), LOWER(CAST(@search AS TEXT))) > 0
    OR INSTR(LOWER(u.moved_on_reason), LOWER(CAST(@search AS TEXT))) > 0
    OR INSTR(LOWER(u.id), LOWER(CAST(@search AS TEXT))) > 0
  )
ORDER BY u.created_at DESC, u.rowid DESC LIMIT @row_limit OFFSET @row_offset;

-- name: ListUsageByTask :many
-- One row per Dispatch or Bot chat over the retained gateway_usage rows (issue #2168), including both gateway
-- requests and worker-reported turns (#2125), reusing UsageByKey's legacy-name fallback for keys whose dispatch_id
-- or chat_id was not stored or whose chat was deleted. Sorted by last active, newest first.
WITH filtered AS (
    SELECT
        CASE
            WHEN k.dispatch_id IS NOT NULL OR (k.name LIKE 'dispatch-%' AND length(k.name) = 35) THEN 'dispatch'
            ELSE 'chat'
        END AS kind,
        CASE
            WHEN k.dispatch_id IS NOT NULL THEN k.dispatch_id
            WHEN k.name LIKE 'dispatch-%' AND length(k.name) = 35 THEN k.name
            WHEN k.chat_id IS NOT NULL THEN k.chat_id
            WHEN k.deleted_chat_id IS NOT NULL THEN k.deleted_chat_id
            ELSE k.name
        END AS group_id,
        k.dispatch_id,
        k.chat_id,
        k.bot_id,
        u.model,
        u.provider,
        u.account_id,
        u.source,
        u.outcome,
        u.prompt_tokens,
        u.cached_tokens,
        u.cache_write_tokens,
        u.completion_tokens,
        u.reasoning_tokens,
        u.estimated,
        u.cost_micros,
        u.web_searches,
        u.audio_ms,
        u.characters,
        u.duration_ms,
        u.created_at
    FROM gateway_usage u
    JOIN gateway_keys k ON k.id = u.key_id
    WHERE u.created_at >= @since
      AND (
          k.dispatch_id IS NOT NULL
          OR k.chat_id IS NOT NULL
          OR k.deleted_chat_id IS NOT NULL
          OR k.bot_id IS NOT NULL
          OR (k.name LIKE 'dispatch-%' AND length(k.name) = 35)
          OR (k.name LIKE 'chat-%' AND length(k.name) = 31)
      )
      AND (CAST(@model AS TEXT) = '' OR u.model = CAST(@model AS TEXT))
      AND (CAST(@account_id AS TEXT) = '' OR u.account_id = CAST(@account_id AS TEXT))
),
grouped AS (
    SELECT
        kind,
        group_id,
        MAX(dispatch_id) AS dispatch_id,
        MAX(chat_id) AS chat_id,
        MAX(bot_id) AS bot_id,
        CAST(MIN(CASE WHEN created_at > duration_ms AND duration_ms > 0 THEN created_at - duration_ms ELSE created_at END) AS INTEGER) AS started_at,
        CAST(MAX(created_at) AS INTEGER) AS last_active_at,
        CAST(COUNT(*) AS INTEGER) AS requests,
        CAST(SUM(source = 'gateway') AS INTEGER) AS gateway_requests,
        CAST(SUM(source = 'worker') AS INTEGER) AS worker_turns,
        CAST(SUM(outcome IN ('upstream_error', 'transport_error', 'truncated')) AS INTEGER) AS failed,
        CAST(SUM(prompt_tokens) AS INTEGER) AS prompt_tokens,
        CAST(SUM(CASE WHEN estimated = 0 THEN cached_tokens ELSE 0 END) AS INTEGER) AS cached_tokens,
        CAST(SUM(cache_write_tokens) AS INTEGER) AS cache_write_tokens,
        CAST(SUM(completion_tokens) AS INTEGER) AS completion_tokens,
        CAST(SUM(reasoning_tokens) AS INTEGER) AS reasoning_tokens,
        CAST(COALESCE(SUM(cost_micros), 0) AS INTEGER) AS cost_micros,
        CAST(COALESCE(SUM(cost_micros IS NULL AND prompt_tokens + completion_tokens + web_searches + audio_ms + characters > 0), 0) AS INTEGER) AS unpriced,
        CAST(COUNT(DISTINCT model) AS INTEGER) AS model_count,
        CAST(COUNT(DISTINCT NULLIF(account_id, '')) AS INTEGER) AS account_count
    FROM filtered
    GROUP BY kind, group_id
    ORDER BY last_active_at DESC, group_id DESC
    LIMIT @row_limit OFFSET @row_offset
),
top_model AS (
    SELECT kind, group_id, model,
           ROW_NUMBER() OVER (PARTITION BY kind, group_id ORDER BY COUNT(*) DESC, MAX(created_at) DESC, model ASC) AS rn
    FROM filtered
    WHERE EXISTS (SELECT 1 FROM grouped g WHERE g.kind = filtered.kind AND g.group_id = filtered.group_id)
    GROUP BY kind, group_id, model
),
top_provider AS (
    SELECT kind, group_id, provider,
           ROW_NUMBER() OVER (PARTITION BY kind, group_id ORDER BY COUNT(*) DESC, MAX(created_at) DESC, provider ASC) AS rn
    FROM filtered
    WHERE EXISTS (SELECT 1 FROM grouped g WHERE g.kind = filtered.kind AND g.group_id = filtered.group_id)
    GROUP BY kind, group_id, provider
),
top_account AS (
    SELECT kind, group_id, account_id,
           ROW_NUMBER() OVER (PARTITION BY kind, group_id ORDER BY COUNT(*) DESC, MAX(created_at) DESC, account_id ASC) AS rn
    FROM filtered
    WHERE account_id != ''
      AND EXISTS (SELECT 1 FROM grouped g WHERE g.kind = filtered.kind AND g.group_id = filtered.group_id)
    GROUP BY kind, group_id, account_id
)
SELECT
    CAST(g.kind AS TEXT) AS kind,
    CAST(g.group_id AS TEXT) AS group_id,
    CAST(COALESCE(g.dispatch_id, '') AS TEXT) AS dispatch_id,
    CAST(COALESCE(d.task_id, '') AS TEXT) AS task_id,
    CAST(COALESCE(t.spec, '') AS TEXT) AS task_spec,
    CAST(COALESCE(r.repo, '') AS TEXT) AS repo,
    CAST(COALESCE(conv.runtime, '') AS TEXT) AS runtime,
    CAST(COALESCE(d.status, '') AS TEXT) AS dispatch_status,
    CAST(COALESCE(g.chat_id, '') AS TEXT) AS chat_id,
    CAST(COALESCE(c.title, '') AS TEXT) AS chat_title,
    CAST(COALESCE(c.bot_id, g.bot_id, '') AS TEXT) AS bot_id,
    CAST(COALESCE(b.name, '') AS TEXT) AS bot_name,
    CAST(COALESCE(tm.model, '') AS TEXT) AS model,
    g.model_count,
    CAST(COALESCE(tp.provider, '') AS TEXT) AS provider,
    CAST(COALESCE(ta.account_id, '') AS TEXT) AS account_id,
    g.account_count,
    g.started_at,
    g.last_active_at,
    g.requests,
    g.gateway_requests,
    g.worker_turns,
    g.failed,
    g.prompt_tokens,
    g.cached_tokens,
    g.cache_write_tokens,
    g.completion_tokens,
    g.reasoning_tokens,
    g.cost_micros,
    g.unpriced
FROM grouped g
LEFT JOIN top_model tm ON tm.kind = g.kind AND tm.group_id = g.group_id AND tm.rn = 1
LEFT JOIN top_provider tp ON tp.kind = g.kind AND tp.group_id = g.group_id AND tp.rn = 1
LEFT JOIN top_account ta ON ta.kind = g.kind AND ta.group_id = g.group_id AND ta.rn = 1
LEFT JOIN dispatches d ON d.id = g.dispatch_id
LEFT JOIN tasks t ON t.id = d.task_id
LEFT JOIN runs r ON r.id = t.run_id
LEFT JOIN conversations conv ON conv.id = d.conversation_id
LEFT JOIN chats c ON c.id = g.chat_id
LEFT JOIN bots b ON b.id = COALESCE(c.bot_id, g.bot_id)
ORDER BY g.last_active_at DESC, g.group_id DESC;

-- What the owner set for the web search providers (issues #354, #393).
-- name: ListGatewaySearchProviders :many
SELECT * FROM gateway_search_providers ORDER BY provider;

-- name: SetGatewaySearchOff :exec
INSERT INTO gateway_search_providers (provider, off, updated_at) VALUES (@provider, @off, @now)
ON CONFLICT (provider) DO UPDATE SET off = excluded.off, updated_at = excluded.updated_at;

-- name: SetGatewaySearchPosition :exec
INSERT INTO gateway_search_providers (provider, position, updated_at) VALUES (@provider, @position, @now)
ON CONFLICT (provider) DO UPDATE SET position = excluded.position, updated_at = excluded.updated_at;

-- Each web search call, counted by its UTC day (issue #393).
-- name: CountGatewaySearch :exec
INSERT INTO gateway_search_usage (provider, key, day, answered, failed, cost_micros)
VALUES (@provider, @key, @day, @answered, @failed, @cost_micros)
ON CONFLICT (provider, key, day) DO UPDATE SET
    answered = answered + excluded.answered, failed = failed + excluded.failed,
    cost_micros = cost_micros + excluded.cost_micros;

-- name: PruneGatewaySearchUsage :exec
DELETE FROM gateway_search_usage WHERE day < @before;

-- name: ListGatewaySearchUsage :many
SELECT * FROM gateway_search_usage WHERE day >= @since ORDER BY provider, key, day;

-- What the owner set on Settings, Gateway, Images (issue #431).
-- name: ListGatewayImageProviders :many
SELECT * FROM gateway_image_providers ORDER BY provider;

-- name: SetGatewayImageOff :exec
INSERT INTO gateway_image_providers (provider, off, updated_at) VALUES (@provider, @off, @now)
ON CONFLICT (provider) DO UPDATE SET off = excluded.off, updated_at = excluded.updated_at;

-- name: SetGatewayImagePosition :exec
INSERT INTO gateway_image_providers (provider, position, updated_at) VALUES (@provider, @position, @now)
ON CONFLICT (provider) DO UPDATE SET position = excluded.position, updated_at = excluded.updated_at;

-- Each image provider's requests since a moment: what answered and what failed, for the Images page.
-- name: CountGatewayImageCalls :many
SELECT provider,
       CAST(SUM(outcome = 'ok') AS INTEGER) AS answered,
       CAST(SUM(outcome IN ('upstream_error', 'transport_error', 'truncated')) AS INTEGER) AS failed
FROM gateway_usage WHERE model LIKE 'image/%' AND created_at >= @since
GROUP BY provider ORDER BY provider;

-- The order of the decision models, as the owner set it on Settings, Decisions (issue #1751).
-- name: ListGatewayDecisionModels :many
SELECT model FROM gateway_decision_models ORDER BY position;

-- name: ClearGatewayDecisionModels :exec
DELETE FROM gateway_decision_models;

-- name: AddGatewayDecisionModel :exec
INSERT INTO gateway_decision_models (model, position, updated_at) VALUES (@model, @position, @now);

-- Each decision model's requests since a moment: what answered, what failed, and what the answers cost, for the
-- Decisions page.
-- name: CountGatewayDecisionCalls :many
SELECT model,
       CAST(SUM(outcome = 'ok') AS INTEGER) AS answered,
       CAST(SUM(outcome IN ('upstream_error', 'transport_error', 'truncated')) AS INTEGER) AS failed,
       CAST(COALESCE(SUM(cost_micros), 0) AS INTEGER) AS cost_micros
FROM gateway_usage WHERE created_at >= @since AND model IN (sqlc.slice('models'))
GROUP BY model ORDER BY model;

-- What the owner set on Settings, Gateway, Audio (issue #694).
-- name: ListGatewayAudioProviders :many
SELECT * FROM gateway_audio_providers ORDER BY provider;

-- name: SetGatewayAudioOff :exec
INSERT INTO gateway_audio_providers (provider, off, updated_at) VALUES (@provider, @off, @now)
ON CONFLICT (provider) DO UPDATE SET off = excluded.off, updated_at = excluded.updated_at;

-- name: SetGatewayAudioVoice :exec
INSERT INTO gateway_audio_providers (provider, voice, updated_at) VALUES (@provider, @voice, @now)
ON CONFLICT (provider) DO UPDATE SET voice = excluded.voice, updated_at = excluded.updated_at;

-- name: SetGatewayAudioModel :exec
INSERT INTO gateway_audio_providers (provider, tts_model, updated_at) VALUES (@provider, @model, @now)
ON CONFLICT (provider) DO UPDATE SET tts_model = excluded.tts_model, updated_at = excluded.updated_at;

-- The transcription model a provider hears with (issue #1285, row 1); empty: its newest.
-- name: SetGatewayAudioSTTModel :exec
INSERT INTO gateway_audio_providers (provider, stt_model, updated_at) VALUES (@provider, @model, @now)
ON CONFLICT (provider) DO UPDATE SET stt_model = excluded.stt_model, updated_at = excluded.updated_at;

-- The realtime model a provider streams a meeting recorded live to (issue #1732); empty: its default.
-- name: SetGatewayAudioLiveModel :exec
INSERT INTO gateway_audio_providers (provider, live_model, updated_at) VALUES (@provider, @model, @now)
ON CONFLICT (provider) DO UPDATE SET live_model = excluded.live_model, updated_at = excluded.updated_at;

-- name: SetGatewayAudioSTTPosition :exec
INSERT INTO gateway_audio_providers (provider, stt_position, updated_at) VALUES (@provider, @position, @now)
ON CONFLICT (provider) DO UPDATE SET stt_position = excluded.stt_position, updated_at = excluded.updated_at;

-- name: SetGatewayAudioTTSPosition :exec
INSERT INTO gateway_audio_providers (provider, tts_position, updated_at) VALUES (@provider, @position, @now)
ON CONFLICT (provider) DO UPDATE SET tts_position = excluded.tts_position, updated_at = excluded.updated_at;

-- Each audio provider's requests since a moment, by the model it was asked with (speech.KindOf tells its kind):
-- what answered, what failed, the milliseconds transcribed and the characters spoken, for the Audio page.
-- name: CountGatewayAudioCalls :many
SELECT provider, model,
       CAST(SUM(outcome = 'ok') AS INTEGER) AS answered,
       CAST(SUM(outcome IN ('upstream_error', 'transport_error', 'truncated')) AS INTEGER) AS failed,
       CAST(COALESCE(SUM(audio_ms), 0) AS INTEGER) AS audio_ms,
       CAST(COALESCE(SUM(characters), 0) AS INTEGER) AS characters
FROM gateway_usage WHERE model LIKE 'audio/%' AND created_at >= @since
GROUP BY provider, model ORDER BY provider, model;

-- name: ListAntigravityRewrites :many
SELECT position, find, replacement FROM antigravity_prompt_rewrites ORDER BY position;

-- name: DeleteAntigravityRewrites :exec
DELETE FROM antigravity_prompt_rewrites;

-- name: InsertAntigravityRewrite :exec
INSERT INTO antigravity_prompt_rewrites (position, find, replacement, updated_at)
VALUES (@position, @find, @replacement, @now);

-- name: DeleteGatewayUsageBefore :execrows
DELETE FROM gateway_usage WHERE created_at < @before;

-- name: DeleteUnusedRevokedGatewayKeys :execrows
-- A revoked key no request names (issue #628); a live key is never deleted. The newest key of a chat that names its
-- coordinator token stays too: a key made again for the chat without one takes that token from it, and is refused
-- once the token is revoked (issue #996).
DELETE FROM gateway_keys
WHERE revoked_at IS NOT NULL AND NOT EXISTS (SELECT 1 FROM gateway_usage u WHERE u.key_id = gateway_keys.id)
  AND NOT (coordinator_token_id IS NOT NULL AND chat_id IS NOT NULL AND id = (
      SELECT k.id FROM gateway_keys k WHERE k.chat_id = gateway_keys.chat_id
      ORDER BY k.created_at DESC, k.rowid DESC LIMIT 1));

-- name: DispatchKeysEnded :one
-- Whether what a Dispatch's keys hang from has ended (issue #996): the coordinator token that created its Run is
-- revoked, or its node removed or being removed; read in the transaction that would make a key. A Dispatch not found is not refused.
SELECT count(*) FROM dispatches d
LEFT JOIN nodes n ON n.id = d.node_id
LEFT JOIN tasks t ON t.id = d.task_id
LEFT JOIN runs r ON r.id = t.run_id
LEFT JOIN client_tokens c ON c.id = r.coordinator_token_id
WHERE d.id = @dispatch_id
  AND (n.status = 'deleted' OR n.machine_state IN ('deleting', 'delete_failed') OR c.revoked_at IS NOT NULL);

-- name: CountLiveClientToken :one
SELECT count(*) FROM client_tokens WHERE id = @id AND revoked_at IS NULL;

-- name: GetChatBotForKey :one
-- The Bot a chat is with, when the chat and that Bot are there (issue #996): a chat's key is made only then, in the
-- transaction that makes it, so a key made from a read of the chat before its deletion, or its Bot's, is refused.
SELECT c.bot_id FROM chats c JOIN bots b ON b.id = c.bot_id WHERE c.id = @chat_id;

-- A key's own routing (issue #1277): the accounts it may use when own_accounts is set, each with its runtime, and
-- its own web search order.
-- name: ListGatewayKeyAccounts :many
SELECT ka.key_id, ka.account_id, a.runtime FROM gateway_key_accounts ka JOIN accounts a ON a.id = ka.account_id
WHERE ka.key_id = @key_id ORDER BY a.runtime, a.position, a.id;

-- name: ListAllGatewayKeyAccounts :many
SELECT ka.key_id, ka.account_id, a.runtime FROM gateway_key_accounts ka JOIN accounts a ON a.id = ka.account_id
ORDER BY ka.key_id, a.runtime, a.position, a.id;

-- name: SetGatewayKeyOwnAccounts :exec
UPDATE gateway_keys SET own_accounts = @own_accounts WHERE id = @id;

-- name: ClearGatewayKeyAccounts :exec
DELETE FROM gateway_key_accounts WHERE key_id = @key_id;

-- name: AddGatewayKeyAccount :exec
INSERT INTO gateway_key_accounts (key_id, account_id) VALUES (@key_id, @account_id);

-- name: AccountExists :one
SELECT count(*) FROM accounts WHERE id = @id;

-- name: ListGatewayKeySearchOrder :many
SELECT key_id, provider FROM gateway_key_search_order WHERE key_id = @key_id ORDER BY position;

-- name: ListAllGatewayKeySearchOrders :many
SELECT key_id, provider FROM gateway_key_search_order ORDER BY key_id, position;

-- name: ClearGatewayKeySearchOrder :exec
DELETE FROM gateway_key_search_order WHERE key_id = @key_id;

-- name: AddGatewayKeySearchProvider :exec
INSERT INTO gateway_key_search_order (key_id, provider, position) VALUES (@key_id, @provider, @position);
