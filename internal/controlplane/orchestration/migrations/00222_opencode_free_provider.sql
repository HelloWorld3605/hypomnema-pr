-- OpenCode Free as a built-in provider (issue #1706), as opencode-zen is (00156): the gateway serves OpenCode's free
-- models as opencode-free/<model>, with no account and no key, through the Bun relay on the control plane's host
-- (deploy/controlplane/setup-controlplane.sh). The models are those that answered in the issue's live check of
-- 2026-12-02; the gateway makes the provider's list OpenCode's free chat models soon after it starts and every hour
-- (VendorModels, setFreeModels), as the free tier rotates.

-- A provider the owner already named opencode-free, of another kind, is left as it is and nothing is seeded, as for
-- opencode-zen (review of PR #1000): OpenCode Free is then served under a provider of kind opencode_free the owner
-- names (`providers apply`), which the hourly refresh fills as it fills this.

-- +goose Up
INSERT INTO providers (name, kind, source, created_at, updated_at)
SELECT 'opencode-free', 'opencode_free',
       'name: opencode-free
kind: opencode_free
models: [deepseek-v4.1-flash-free, hy4-flash-free, iceman-free, mimo-v2.6-flash-free, nemotron-3.5-lightning-free, nemotron-3.5-super-vl-free]
', 0, 0
WHERE NOT EXISTS (SELECT 1 FROM providers WHERE kind = 'opencode_free' OR name = 'opencode-free');

INSERT OR IGNORE INTO models (provider, name)
SELECT 'opencode-free', m.name
FROM (SELECT 'deepseek-v4.1-flash-free' AS name UNION ALL SELECT 'hy4-flash-free' UNION ALL SELECT 'iceman-free'
      UNION ALL SELECT 'mimo-v2.6-flash-free' UNION ALL SELECT 'nemotron-3.5-lightning-free'
      UNION ALL SELECT 'nemotron-3.5-super-vl-free') AS m
WHERE EXISTS (SELECT 1 FROM providers WHERE name = 'opencode-free' AND kind = 'opencode_free');

-- +goose Down
-- The code before has no OpenCode Free. What names this provider is left without it before the provider goes, as
-- 00156's Down does for opencode-zen, so no foreign key stops the way back and that code reads every row and refuses
-- no Task for it: a Task's free model is taken off, and it runs with its profile's; a profile version, a Bot or a chat
-- on OpenCode Free keeps no model, and runs with its default; a Bot's free fallbacks and the gateway's free targets go,
-- and a gateway model with no other target with them. Only this provider is touched, never one the owner named
-- opencode-free (see Up).
UPDATE tasks SET model = NULL
WHERE substr(model, 1, 14) = 'opencode-free/'
  AND EXISTS (SELECT 1 FROM providers WHERE name = 'opencode-free' AND kind = 'opencode_free');

UPDATE profile_versions SET provider = NULL, model = NULL
WHERE provider = 'opencode-free'
  AND EXISTS (SELECT 1 FROM providers WHERE name = 'opencode-free' AND kind = 'opencode_free');

UPDATE bots SET provider = NULL, model = NULL
WHERE provider = 'opencode-free'
  AND EXISTS (SELECT 1 FROM providers WHERE name = 'opencode-free' AND kind = 'opencode_free');

-- A Bot's fallbacks are split at their commas, which no fallback has (checkBotFallbacks), never read as JSON (00156).
WITH RECURSIVE parts (id, n, part, rest) AS (
    SELECT id, 0, NULL, fallbacks || ',' FROM bots WHERE instr(fallbacks, 'opencode-free/') > 0
    UNION ALL
    SELECT id, n + 1, substr(rest, 1, instr(rest, ',') - 1), substr(rest, instr(rest, ',') + 1)
    FROM parts WHERE rest <> ''
)
UPDATE bots
SET fallbacks = coalesce((
    SELECT group_concat(part, ',') FROM (
        SELECT part FROM parts
        WHERE parts.id = bots.id AND n > 0 AND part <> '' AND substr(part, 1, 14) <> 'opencode-free/'
        ORDER BY n)), '')
WHERE instr(fallbacks, 'opencode-free/') > 0
  AND EXISTS (SELECT 1 FROM providers WHERE name = 'opencode-free' AND kind = 'opencode_free');

UPDATE chats SET provider = NULL, model = NULL
WHERE provider = 'opencode-free'
  AND EXISTS (SELECT 1 FROM providers WHERE name = 'opencode-free' AND kind = 'opencode_free');

DELETE FROM gateway_models
WHERE name IN (SELECT model FROM gateway_model_targets WHERE provider = 'opencode-free')
  AND NOT EXISTS (SELECT 1 FROM gateway_model_targets t WHERE t.model = gateway_models.name AND t.provider <> 'opencode-free')
  AND EXISTS (SELECT 1 FROM providers WHERE name = 'opencode-free' AND kind = 'opencode_free');

DELETE FROM gateway_model_targets
WHERE provider = 'opencode-free'
  AND EXISTS (SELECT 1 FROM providers WHERE name = 'opencode-free' AND kind = 'opencode_free');

DELETE FROM models
WHERE provider = 'opencode-free' AND EXISTS (SELECT 1 FROM providers WHERE name = 'opencode-free' AND kind = 'opencode_free');
DELETE FROM providers WHERE name = 'opencode-free' AND kind = 'opencode_free';
