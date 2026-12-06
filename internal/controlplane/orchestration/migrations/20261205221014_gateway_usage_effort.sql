-- The reasoning effort a request asked for (issue #2174), read from its body (reasoning_effort, reasoning.effort or
-- output_config.effort), or the level an Antigravity variant's name states (which wins for a known variant). NULL on
-- gateway_usage (and '' on gateway_usage_daily) when the request gave none, and for every row before this column,
-- which the Usage page shows as a dash.

-- +goose Up
ALTER TABLE gateway_usage ADD COLUMN effort TEXT;

CREATE TABLE gateway_usage_daily_next (
    day                     INTEGER NOT NULL,
    caller                  TEXT    NOT NULL,
    model                   TEXT    NOT NULL,
    provider                TEXT    NOT NULL,
    upstream_model          TEXT    NOT NULL,
    account_id              TEXT    NOT NULL,
    effort                  TEXT    NOT NULL DEFAULT '',
    requests                INTEGER NOT NULL DEFAULT 0,
    ok                      INTEGER NOT NULL DEFAULT 0,
    failed                  INTEGER NOT NULL DEFAULT 0,
    client_gone             INTEGER NOT NULL DEFAULT 0,
    prompt_tokens           INTEGER NOT NULL DEFAULT 0,
    completion_tokens       INTEGER NOT NULL DEFAULT 0,
    cached_tokens           INTEGER NOT NULL DEFAULT 0,
    reasoning_tokens        INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens      INTEGER NOT NULL DEFAULT 0,
    web_searches            INTEGER NOT NULL DEFAULT 0,
    audio_ms                INTEGER NOT NULL DEFAULT 0,
    characters              INTEGER NOT NULL DEFAULT 0,
    images                  INTEGER NOT NULL DEFAULT 0,
    cost_micros             INTEGER NOT NULL DEFAULT 0,
    unpriced                INTEGER NOT NULL DEFAULT 0,
    ok_duration_ms          INTEGER NOT NULL DEFAULT 0,
    ttft_ms                 INTEGER NOT NULL DEFAULT 0,
    ttft_count              INTEGER NOT NULL DEFAULT 0,
    generation_ms           INTEGER NOT NULL DEFAULT 0,
    generation_tokens       INTEGER NOT NULL DEFAULT 0,
    estimated_requests      INTEGER NOT NULL DEFAULT 0,
    estimated_prompt_tokens INTEGER NOT NULL DEFAULT 0,
    measured_prompt_tokens  INTEGER NOT NULL DEFAULT 0,
    measured_cached_tokens  INTEGER NOT NULL DEFAULT 0,
    no_account              INTEGER NOT NULL DEFAULT 0,
    policy_refusals         INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day, caller, model, provider, upstream_model, account_id, effort)
) STRICT;

INSERT INTO gateway_usage_daily_next (
    day, caller, model, provider, upstream_model, account_id, effort,
    requests, ok, failed, client_gone, prompt_tokens, completion_tokens, cached_tokens, reasoning_tokens,
    cache_write_tokens, web_searches, audio_ms, characters, images, cost_micros, unpriced,
    ok_duration_ms, ttft_ms, ttft_count, generation_ms, generation_tokens,
    estimated_requests, estimated_prompt_tokens, measured_prompt_tokens, measured_cached_tokens,
    no_account, policy_refusals
)
SELECT day, caller, model, provider, upstream_model, account_id, '',
       requests, ok, failed, client_gone, prompt_tokens, completion_tokens, cached_tokens, reasoning_tokens,
       cache_write_tokens, web_searches, audio_ms, characters, images, cost_micros, unpriced,
       ok_duration_ms, ttft_ms, ttft_count, generation_ms, generation_tokens,
       estimated_requests, estimated_prompt_tokens, measured_prompt_tokens, measured_cached_tokens,
       no_account, policy_refusals
FROM gateway_usage_daily;

DROP TABLE gateway_usage_daily;
ALTER TABLE gateway_usage_daily_next RENAME TO gateway_usage_daily;

-- +goose Down
CREATE TABLE gateway_usage_daily_prev (
    day                     INTEGER NOT NULL,
    caller                  TEXT    NOT NULL,
    model                   TEXT    NOT NULL,
    provider                TEXT    NOT NULL,
    upstream_model          TEXT    NOT NULL,
    account_id              TEXT    NOT NULL,
    requests                INTEGER NOT NULL DEFAULT 0,
    ok                      INTEGER NOT NULL DEFAULT 0,
    failed                  INTEGER NOT NULL DEFAULT 0,
    client_gone             INTEGER NOT NULL DEFAULT 0,
    prompt_tokens           INTEGER NOT NULL DEFAULT 0,
    completion_tokens       INTEGER NOT NULL DEFAULT 0,
    cached_tokens           INTEGER NOT NULL DEFAULT 0,
    reasoning_tokens        INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens      INTEGER NOT NULL DEFAULT 0,
    web_searches            INTEGER NOT NULL DEFAULT 0,
    audio_ms                INTEGER NOT NULL DEFAULT 0,
    characters              INTEGER NOT NULL DEFAULT 0,
    images                  INTEGER NOT NULL DEFAULT 0,
    cost_micros             INTEGER NOT NULL DEFAULT 0,
    unpriced                INTEGER NOT NULL DEFAULT 0,
    ok_duration_ms          INTEGER NOT NULL DEFAULT 0,
    ttft_ms                 INTEGER NOT NULL DEFAULT 0,
    ttft_count              INTEGER NOT NULL DEFAULT 0,
    generation_ms           INTEGER NOT NULL DEFAULT 0,
    generation_tokens       INTEGER NOT NULL DEFAULT 0,
    estimated_requests      INTEGER NOT NULL DEFAULT 0,
    estimated_prompt_tokens INTEGER NOT NULL DEFAULT 0,
    measured_prompt_tokens  INTEGER NOT NULL DEFAULT 0,
    measured_cached_tokens  INTEGER NOT NULL DEFAULT 0,
    no_account              INTEGER NOT NULL DEFAULT 0,
    policy_refusals         INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day, caller, model, provider, upstream_model, account_id)
) STRICT;

INSERT INTO gateway_usage_daily_prev (
    day, caller, model, provider, upstream_model, account_id,
    requests, ok, failed, client_gone, prompt_tokens, completion_tokens, cached_tokens, reasoning_tokens,
    cache_write_tokens, web_searches, audio_ms, characters, images, cost_micros, unpriced,
    ok_duration_ms, ttft_ms, ttft_count, generation_ms, generation_tokens,
    estimated_requests, estimated_prompt_tokens, measured_prompt_tokens, measured_cached_tokens,
    no_account, policy_refusals
)
SELECT day, caller, model, provider, upstream_model, account_id,
       SUM(requests), SUM(ok), SUM(failed), SUM(client_gone), SUM(prompt_tokens), SUM(completion_tokens),
       SUM(cached_tokens), SUM(reasoning_tokens), SUM(cache_write_tokens), SUM(web_searches), SUM(audio_ms),
       SUM(characters), SUM(images), SUM(cost_micros), SUM(unpriced), SUM(ok_duration_ms), SUM(ttft_ms),
       SUM(ttft_count), SUM(generation_ms), SUM(generation_tokens), SUM(estimated_requests),
       SUM(estimated_prompt_tokens), SUM(measured_prompt_tokens), SUM(measured_cached_tokens), SUM(no_account),
       SUM(policy_refusals)
FROM gateway_usage_daily
GROUP BY day, caller, model, provider, upstream_model, account_id;

DROP TABLE gateway_usage_daily;
ALTER TABLE gateway_usage_daily_prev RENAME TO gateway_usage_daily;

ALTER TABLE gateway_usage DROP COLUMN effort;
