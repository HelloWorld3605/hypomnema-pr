-- Qoder as a built-in provider (issue #1736), as opencode-go is (00120) and OpenRouter (00223): the owner adds a Qoder
-- Personal Access Token as an account (`accounts add qoder <label> --token -`, or the Models page), and the gateway
-- serves the provider's models as qoder/<model>, signing each call as qodercli does (internal/controlplane/qoder). The
-- models are 9router-go's rows for Qoder (internal/providers/registry_models.go "qoder" at 1ff84c8b), Sonus (smodel)
-- and Cantus (cmodel) last, as OmniRoute keeps them (#20351); the gateway makes the provider's list the accounts'
-- own soon after it starts and every hour (VendorModels). No role routing and no fallback order names it: its models
-- are picked by hand.

-- A provider the owner already named qoder, of another kind, is left as it is and nothing is seeded, as for
-- opencode-free (00222): Qoder is then served under a provider of kind qoder the owner names (`providers apply`).

-- +goose Up
INSERT INTO providers (name, kind, source, created_at, updated_at)
SELECT 'qoder', 'qoder',
       'name: qoder
kind: qoder
models: [ultimate, auto, performance, efficient, lite, qmodel_38max, qmodel_latest, qmodel, qfmodel, kmodel_latest,
  kmodel, gmodel, gfmodel, dmodel, dfmodel, mmodel, smodel, cmodel]
', 0, 0
WHERE NOT EXISTS (SELECT 1 FROM providers WHERE kind = 'qoder' OR name = 'qoder');

INSERT OR IGNORE INTO models (provider, name)
SELECT 'qoder', m.name
FROM (SELECT 'ultimate' AS name UNION ALL SELECT 'auto' UNION ALL SELECT 'performance' UNION ALL SELECT 'efficient'
      UNION ALL SELECT 'lite' UNION ALL SELECT 'qmodel_38max' UNION ALL SELECT 'qmodel_latest'
      UNION ALL SELECT 'qmodel' UNION ALL SELECT 'qfmodel' UNION ALL SELECT 'kmodel_latest'
      UNION ALL SELECT 'kmodel' UNION ALL SELECT 'gmodel' UNION ALL SELECT 'gfmodel' UNION ALL SELECT 'dmodel'
      UNION ALL SELECT 'dfmodel' UNION ALL SELECT 'mmodel' UNION ALL SELECT 'smodel' UNION ALL SELECT 'cmodel') AS m
WHERE EXISTS (SELECT 1 FROM providers WHERE name = 'qoder' AND kind = 'qoder');

-- +goose Down
-- The code before has no Qoder. What names this provider is left without it before the provider goes, as 00222's Down
-- does for OpenCode Free, so no foreign key stops the way back and that code reads every row and refuses no Task for
-- it: a Task's Qoder model is taken off, and it runs with its profile's; a profile version, a Bot or a chat on Qoder
-- keeps no model, and runs with its default; a Bot's Qoder fallbacks and the gateway's Qoder targets go, and a gateway
-- model with no other target with them. The qoder accounts stay: the code before keeps an account of any runtime and
-- uses none of these. Only this provider is touched, never one the owner named qoder (see Up).
UPDATE tasks SET model = NULL
WHERE substr(model, 1, 6) = 'qoder/'
  AND EXISTS (SELECT 1 FROM providers WHERE name = 'qoder' AND kind = 'qoder');

UPDATE profile_versions SET provider = NULL, model = NULL
WHERE provider = 'qoder'
  AND EXISTS (SELECT 1 FROM providers WHERE name = 'qoder' AND kind = 'qoder');

UPDATE bots SET provider = NULL, model = NULL
WHERE provider = 'qoder'
  AND EXISTS (SELECT 1 FROM providers WHERE name = 'qoder' AND kind = 'qoder');

-- A Bot's fallbacks are split at their commas, which no fallback has (checkBotFallbacks), never read as JSON (00156).
WITH RECURSIVE parts (id, n, part, rest) AS (
    SELECT id, 0, NULL, fallbacks || ',' FROM bots WHERE instr(fallbacks, 'qoder/') > 0
    UNION ALL
    SELECT id, n + 1, substr(rest, 1, instr(rest, ',') - 1), substr(rest, instr(rest, ',') + 1)
    FROM parts WHERE rest <> ''
)
UPDATE bots
SET fallbacks = coalesce((
    SELECT group_concat(part, ',') FROM (
        SELECT part FROM parts
        WHERE parts.id = bots.id AND n > 0 AND part <> '' AND substr(part, 1, 6) <> 'qoder/'
        ORDER BY n)), '')
WHERE instr(fallbacks, 'qoder/') > 0
  AND EXISTS (SELECT 1 FROM providers WHERE name = 'qoder' AND kind = 'qoder');

UPDATE chats SET provider = NULL, model = NULL
WHERE provider = 'qoder'
  AND EXISTS (SELECT 1 FROM providers WHERE name = 'qoder' AND kind = 'qoder');

DELETE FROM gateway_models
WHERE name IN (SELECT model FROM gateway_model_targets WHERE provider = 'qoder')
  AND NOT EXISTS (SELECT 1 FROM gateway_model_targets t WHERE t.model = gateway_models.name AND t.provider <> 'qoder')
  AND EXISTS (SELECT 1 FROM providers WHERE name = 'qoder' AND kind = 'qoder');

DELETE FROM gateway_model_targets
WHERE provider = 'qoder'
  AND EXISTS (SELECT 1 FROM providers WHERE name = 'qoder' AND kind = 'qoder');

DELETE FROM models
WHERE provider = 'qoder' AND EXISTS (SELECT 1 FROM providers WHERE name = 'qoder' AND kind = 'qoder');
DELETE FROM providers WHERE name = 'qoder' AND kind = 'qoder';
