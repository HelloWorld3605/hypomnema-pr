-- OpenCode Zen is removed (issue #1707; owner, 2026-12-02): the code has no provider of kind opencode_zen any more,
-- so every such provider goes with its model rows, whatever the owner named it. It is taken off the way 00156's Down
-- took it off (review of PR #1000, round 3): what names one of these providers is left without it before the provider
-- goes, so no foreign key stops the migration and no row names a provider the code cannot serve. A Task's Zen model is
-- taken off, and it runs with its profile's; a profile version, a Bot, a Bot's version or a chat on Zen keeps no model,
-- and runs with its default, and keeps no fallbacks either, since fallbacks follow a primary (CheckFallbacksTx, as
-- OpenClaw's model fallbacks follow its primary; 00198: "a version with no model of its own keeps none"), so it saves
-- again as it is (review of PR #1712, round 1); the Zen fallbacks of one whose own model stays and the gateway's Zen
-- targets go, and a gateway model with no other target with them; hidden models go with the provider (ON DELETE
-- CASCADE). Past gateway_usage and
-- gateway_usage_daily rows stay as history, and Zen's accounts and their vault secrets stay: only the owner deletes
-- an account. A provider of another kind the owner named opencode-zen is left as it is.

-- +goose Up
-- The providers that go, and the fallbacks that name one, are listed once in temporary tables (as 00198 converts
-- fallbacks), so each row is read once however many rows there are.
CREATE TEMP TABLE zen_providers (name TEXT NOT NULL PRIMARY KEY);
INSERT INTO zen_providers (name) SELECT name FROM providers WHERE kind = 'opencode_zen';

UPDATE tasks SET model = NULL
WHERE instr(model, '/') > 0 AND substr(model, 1, instr(model, '/') - 1) IN (SELECT name FROM zen_providers);

UPDATE profile_versions SET provider = NULL, model = NULL, fallbacks = ''
WHERE provider IN (SELECT name FROM zen_providers);
UPDATE bots SET provider = NULL, model = NULL, fallbacks = '' WHERE provider IN (SELECT name FROM zen_providers);
UPDATE chats SET provider = NULL, model = NULL WHERE provider IN (SELECT name FROM zen_providers);

-- Fallbacks are split at their commas, which no fallback has (checkBotFallbacks, CheckFallbacksTx), never read as
-- JSON: a model's name may hold a quote or a backslash (00156's Down, review of PR #1000, round 4). Only the rows
-- whose fallbacks name a Zen provider are split; the parts that name none are kept in their order.
CREATE TEMP TABLE zen_fallbacks (owner TEXT NOT NULL, id TEXT NOT NULL, n INTEGER NOT NULL, part TEXT NOT NULL);

INSERT INTO zen_fallbacks (owner, id, n, part)
WITH RECURSIVE parts (owner, id, n, part, rest) AS (
    SELECT 'bot', id, 0, '', fallbacks || ',' FROM bots
    WHERE EXISTS (SELECT 1 FROM zen_providers z WHERE instr(',' || bots.fallbacks, ',' || z.name || '/') > 0)
    UNION ALL
    SELECT 'profile_version', id, 0, '', fallbacks || ',' FROM profile_versions
    WHERE EXISTS (SELECT 1 FROM zen_providers z WHERE instr(',' || profile_versions.fallbacks, ',' || z.name || '/') > 0)
    UNION ALL
    SELECT owner, id, n + 1, substr(rest, 1, instr(rest, ',') - 1), substr(rest, instr(rest, ',') + 1)
    FROM parts WHERE rest <> ''
)
SELECT owner, id, n, part FROM parts WHERE n > 0;

CREATE INDEX zen_fallbacks_owner ON zen_fallbacks (owner, id, n);

DELETE FROM zen_fallbacks
WHERE part = ''
   OR (instr(part, '/') > 0 AND substr(part, 1, instr(part, '/') - 1) IN (SELECT name FROM zen_providers));

UPDATE bots
SET fallbacks = coalesce((
    SELECT group_concat(part, ',') FROM (
        SELECT part FROM zen_fallbacks f WHERE f.owner = 'bot' AND f.id = bots.id ORDER BY f.n)), '')
WHERE EXISTS (SELECT 1 FROM zen_providers z WHERE instr(',' || bots.fallbacks, ',' || z.name || '/') > 0);

UPDATE profile_versions
SET fallbacks = coalesce((
    SELECT group_concat(part, ',') FROM (
        SELECT part FROM zen_fallbacks f WHERE f.owner = 'profile_version' AND f.id = profile_versions.id
        ORDER BY f.n)), '')
WHERE EXISTS (SELECT 1 FROM zen_providers z WHERE instr(',' || profile_versions.fallbacks, ',' || z.name || '/') > 0);

-- A Bot's versions keep its settings as JSON (botversions.go), each fallback an item of its own: a version on Zen keeps
-- no model and no fallbacks, as the Bot does above, and another keeps its fallbacks but Zen's, in their order.
UPDATE bot_versions SET settings = json_remove(settings, '$.provider', '$.model', '$.fallbacks')
WHERE json_extract(settings, '$.provider') IN (SELECT name FROM zen_providers);

UPDATE bot_versions
SET settings = CASE
    WHEN NOT EXISTS (
        SELECT 1 FROM json_each(bot_versions.settings, '$.fallbacks') f
        WHERE NOT (instr(f.value, '/') > 0
            AND substr(f.value, 1, instr(f.value, '/') - 1) IN (SELECT name FROM zen_providers)))
    THEN json_remove(settings, '$.fallbacks')
    ELSE json_set(settings, '$.fallbacks', json((
        SELECT json_group_array(value) FROM (
            SELECT f.value FROM json_each(bot_versions.settings, '$.fallbacks') f
            WHERE NOT (instr(f.value, '/') > 0
                AND substr(f.value, 1, instr(f.value, '/') - 1) IN (SELECT name FROM zen_providers))
            ORDER BY f.key))))
    END
WHERE EXISTS (
    SELECT 1 FROM json_each(bot_versions.settings, '$.fallbacks') f
    WHERE instr(f.value, '/') > 0
      AND substr(f.value, 1, instr(f.value, '/') - 1) IN (SELECT name FROM zen_providers));

DELETE FROM gateway_models
WHERE name IN (SELECT model FROM gateway_model_targets WHERE provider IN (SELECT name FROM zen_providers))
  AND NOT EXISTS (
    SELECT 1 FROM gateway_model_targets t
    WHERE t.model = gateway_models.name AND t.provider NOT IN (SELECT name FROM zen_providers));

DELETE FROM gateway_model_targets WHERE provider IN (SELECT name FROM zen_providers);
DELETE FROM models WHERE provider IN (SELECT name FROM zen_providers);
DELETE FROM providers WHERE name IN (SELECT name FROM zen_providers);

DROP TABLE zen_fallbacks;
DROP TABLE zen_providers;

-- +goose Down
-- The provider comes back as 00156 seeded it, unless a provider is named opencode-zen or is of kind opencode_zen
-- already, so the schema is what the code before this migration reads. What Up took off a Task, a profile version,
-- a Bot, a Bot's version, a chat or the gateway's table is not put back: the code before serves those without it.
INSERT INTO providers (name, kind, source, created_at, updated_at)
SELECT 'opencode-zen', 'opencode_zen',
       'name: opencode-zen
kind: opencode_zen
models: [glm-5.3, kimi-k3, minimax-m3, claude-sonnet-5-5, gpt-6.1-sol]
', 0, 0
WHERE NOT EXISTS (SELECT 1 FROM providers WHERE kind = 'opencode_zen' OR name = 'opencode-zen');

INSERT OR IGNORE INTO models (provider, name)
SELECT 'opencode-zen', m.name
FROM (SELECT 'glm-5.3' AS name UNION ALL SELECT 'kimi-k3' UNION ALL SELECT 'minimax-m3'
      UNION ALL SELECT 'claude-sonnet-5-5' UNION ALL SELECT 'gpt-6.1-sol') AS m
WHERE EXISTS (SELECT 1 FROM providers WHERE name = 'opencode-zen' AND kind = 'opencode_zen');
