-- When each entry of a memory was last written (issue #2176): a JSON object from an entry's text to the Unix
-- milliseconds of the last write of each entry holding that text, in order (memorystore/dates.go), beside the entries
-- it dates, for an agent's memory and the one about the owner
-- (memories) and for a Bot's (bots). An entry the object does not name was written before dates were kept and is shown
-- as undated: no date is made up for it. Kept by the store, not in the text, as Claude Code keeps a memory file's
-- last-modified time beside it (CHANGELOG.md, "Added last-modified timestamps to memory files"), so the entries'
-- character limit and what an agent edits stay as they were.

-- +goose Up
ALTER TABLE memories ADD COLUMN entry_dates TEXT NOT NULL DEFAULT '{}';
ALTER TABLE bots ADD COLUMN memory_dates TEXT NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE bots DROP COLUMN memory_dates;
ALTER TABLE memories DROP COLUMN entry_dates;
