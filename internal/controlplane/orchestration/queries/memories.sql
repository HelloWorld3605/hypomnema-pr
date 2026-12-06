-- name: GetMemory :one
SELECT * FROM memories WHERE kind = @kind AND name = @name;

-- name: SetMemory :exec
-- entry_dates holds when each entry was last written (issue #2176), kept with the entries in one write.
INSERT INTO memories (kind, name, memory, entry_dates, updated_at) VALUES (@kind, @name, @memory, @entry_dates, @now)
ON CONFLICT (kind, name) DO UPDATE SET memory = excluded.memory, entry_dates = excluded.entry_dates,
  updated_at = excluded.updated_at;

-- name: ListMemoryNotes :many
-- The notes of a memory directory (issue #589), by path.
SELECT path, length(CAST(text AS BLOB)) AS bytes, updated_at FROM memory_notes
WHERE kind = @kind AND name = @name ORDER BY path;

-- name: ListMemoryNotesUnder :many
-- The notes of a memory directory whose path matches a GLOB pattern, with their text: the topic notes of the owner's
-- context (issue #1468), by path.
SELECT path, text FROM memory_notes WHERE kind = @kind AND name = @name AND path GLOB @pattern ORDER BY path;

-- name: GetMemoryNote :one
SELECT * FROM memory_notes WHERE kind = @kind AND name = @name AND path = @path;

-- name: SetMemoryNote :exec
INSERT INTO memory_notes (kind, name, path, text, updated_at) VALUES (@kind, @name, @path, @text, @now)
ON CONFLICT (kind, name, path) DO UPDATE SET text = excluded.text, updated_at = excluded.updated_at;

-- name: DeleteMemoryNote :exec
DELETE FROM memory_notes WHERE kind = @kind AND name = @name AND path = @path;

-- name: DeleteMemoryNotesOf :exec
-- Every note of an agent's or a Bot's memory, when the Bot is removed with its memory.
DELETE FROM memory_notes WHERE kind = @kind AND name = @name;

-- name: CountMemoryNotes :one
SELECT count(*) FROM memory_notes WHERE kind = @kind AND name = @name;
