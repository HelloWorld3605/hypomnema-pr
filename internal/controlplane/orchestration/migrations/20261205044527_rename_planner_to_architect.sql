-- Rename the built-in planner role and profile to architect (issue #2065; owner, 2026-12-05).
--
-- 1. role_routing.source: rename only the top-level `^planner:` key to `architect:`, preserving the chain,
--    its order, comments and anchors verbatim. A server without a row or without a top-level `planner:` key
--    (or already having `architect:`) is untouched.
-- 2. profiles and profile_versions: rename `planner` -> `architect` under deferred foreign keys so version
--    history and dispatches.profile_version_id stay intact, and update top-level `name: planner` in each
--    version's stored YAML so editing and restoring older versions continue to parse.
-- 3. tasks: rename all `tasks.profile = 'planner'` rows to `'architect'` (as 00008 renamed `implement` ->
--    `implementer`) so queued, running, blocked, reopened and follow-up Tasks stay placeable and old finished
--    Tasks stay readable with `tasks.profile` matching `profile_versions.profile`.
-- 4. memories, memory_notes, bots.workers, bot_versions.settings and setup_changes: follow the rename so the
--    role's memory and any Bot worker allow-list stay attached to `architect`.

-- +goose Up
PRAGMA defer_foreign_keys = ON;

UPDATE role_routing
SET source = substr(
    replace(char(10) || source, char(10) || 'planner:', char(10) || 'architect:'),
    2
)
WHERE instr(char(10) || source, char(10) || 'planner:') > 0
  AND instr(char(10) || source, char(10) || 'architect:') = 0;

UPDATE profiles
SET name = 'architect'
WHERE name = 'planner'
  AND NOT EXISTS (SELECT 1 FROM profiles WHERE name = 'architect');

UPDATE profile_versions
SET profile = 'architect',
    source = substr(
        replace(
            replace(
                replace(char(10) || source, char(10) || 'name: planner', char(10) || 'name: architect'),
                char(10) || 'name: "planner"', char(10) || 'name: "architect"'
            ),
            char(10) || 'name: ''planner''', char(10) || 'name: ''architect'''
        ),
        2
    )
WHERE profile = 'planner'
  AND NOT EXISTS (SELECT 1 FROM profiles WHERE name = 'planner')
  AND EXISTS (SELECT 1 FROM profiles WHERE name = 'architect');

UPDATE tasks
SET profile = 'architect'
WHERE profile = 'planner';

UPDATE memories
SET name = 'architect'
WHERE kind = 'agent' AND name = 'planner'
  AND NOT EXISTS (SELECT 1 FROM memories WHERE kind = 'agent' AND name = 'architect');

UPDATE memory_notes
SET name = 'architect'
WHERE kind = 'agent' AND name = 'planner'
  AND NOT EXISTS (
      SELECT 1 FROM memory_notes m2
      WHERE m2.kind = 'agent' AND m2.name = 'architect' AND m2.path = memory_notes.path
  );

UPDATE bots
SET workers = substr(
    replace(',' || workers || ',', ',planner,', ',architect,'),
    2,
    length(replace(',' || workers || ',', ',planner,', ',architect,')) - 2
)
WHERE workers IS NOT NULL
  AND instr(',' || workers || ',', ',planner,') > 0
  AND instr(',' || workers || ',', ',architect,') = 0;

UPDATE bot_versions
SET settings = json_set(settings, '$.workers.names', json((
    SELECT json_group_array(CASE WHEN value = 'planner' THEN 'architect' ELSE value END)
    FROM (
        SELECT value FROM json_each(bot_versions.settings, '$.workers.names') ORDER BY key
    )
)))
WHERE json_type(settings, '$.workers.names') = 'array'
  AND EXISTS (SELECT 1 FROM json_each(bot_versions.settings, '$.workers.names') WHERE value = 'planner')
  AND NOT EXISTS (SELECT 1 FROM json_each(bot_versions.settings, '$.workers.names') WHERE value = 'architect');

UPDATE setup_changes
SET name = 'architect'
WHERE kind = 'profile' AND name = 'planner';

-- +goose Down
PRAGMA defer_foreign_keys = ON;

UPDATE setup_changes
SET name = 'planner'
WHERE kind = 'profile' AND name = 'architect';

UPDATE bot_versions
SET settings = json_set(settings, '$.workers.names', json((
    SELECT json_group_array(CASE WHEN value = 'architect' THEN 'planner' ELSE value END)
    FROM (
        SELECT value FROM json_each(bot_versions.settings, '$.workers.names') ORDER BY key
    )
)))
WHERE json_type(settings, '$.workers.names') = 'array'
  AND EXISTS (SELECT 1 FROM json_each(bot_versions.settings, '$.workers.names') WHERE value = 'architect')
  AND NOT EXISTS (SELECT 1 FROM json_each(bot_versions.settings, '$.workers.names') WHERE value = 'planner');

UPDATE bots
SET workers = substr(
    replace(',' || workers || ',', ',architect,', ',planner,'),
    2,
    length(replace(',' || workers || ',', ',architect,', ',planner,')) - 2
)
WHERE workers IS NOT NULL
  AND instr(',' || workers || ',', ',architect,') > 0
  AND instr(',' || workers || ',', ',planner,') = 0;

UPDATE memory_notes
SET name = 'planner'
WHERE kind = 'agent' AND name = 'architect'
  AND NOT EXISTS (
      SELECT 1 FROM memory_notes m2
      WHERE m2.kind = 'agent' AND m2.name = 'planner' AND m2.path = memory_notes.path
  );

UPDATE memories
SET name = 'planner'
WHERE kind = 'agent' AND name = 'architect'
  AND NOT EXISTS (SELECT 1 FROM memories WHERE kind = 'agent' AND name = 'planner');

UPDATE tasks
SET profile = 'planner'
WHERE profile = 'architect';

UPDATE profiles
SET name = 'planner'
WHERE name = 'architect'
  AND NOT EXISTS (SELECT 1 FROM profiles WHERE name = 'planner');

UPDATE profile_versions
SET profile = 'planner',
    source = substr(
        replace(
            replace(
                replace(char(10) || source, char(10) || 'name: architect', char(10) || 'name: planner'),
                char(10) || 'name: "architect"', char(10) || 'name: "planner"'
            ),
            char(10) || 'name: ''architect''', char(10) || 'name: ''planner'''
        ),
        2
    )
WHERE profile = 'architect'
  AND NOT EXISTS (SELECT 1 FROM profiles WHERE name = 'architect')
  AND EXISTS (SELECT 1 FROM profiles WHERE name = 'planner');

UPDATE role_routing
SET source = substr(
    replace(char(10) || source, char(10) || 'architect:', char(10) || 'planner:'),
    2
)
WHERE instr(char(10) || source, char(10) || 'architect:') > 0
  AND instr(char(10) || source, char(10) || 'planner:') = 0;
