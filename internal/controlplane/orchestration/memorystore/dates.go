package memorystore

import (
	"encoding/json"
	"time"
)

// When each entry of a memory was last written (issue #2176): MEMORY.md and USER.md are entries one per line, and
// beside the text the store keeps a JSON object from an entry's text to the Unix milliseconds of its last write
// (memories.entry_dates, bots.memory_dates). Each entry is dated so that the agent and the owner can tell a fresh fact
// from a stale one, as Codex treats a memory's updated_at as "a first-class signal: fresher validated evidence usually
// wins" (codex-rs/memories/write/templates/memories/consolidation.md:241, 344) and Claude Code gives its memory files
// last-modified timestamps "helping Claude reason about which memories are fresh vs. stale" (CHANGELOG.md:10696,
// 2.1.75). The date is kept by the store, not written into the text, as Claude Code's comes from the file and not
// from what the model wrote: the 2,200 characters (Hermes's limit) stay the entries', and neither an agent nor the
// owner edits or forges it. An entry from before dates were kept has none and is shown as undated: the memory's own updated_at is
// when any entry last changed, so it would date an old entry as fresh.

// Entry is one entry of a memory and when it was last written; UpdatedAt is zero for an undated entry.
type Entry struct {
	Text      string
	UpdatedAt time.Time
}

// Dated is a memory's entries with their dates, from its text and the dates kept beside it. Dates that cannot be read
// leave every entry undated rather than failing a read.
func Dated(text, dates string) []Entry {
	stamps := readDates(dates)
	entries := memoryEntries(text)
	out := make([]Entry, 0, len(entries))

	for _, e := range entries {
		entry := Entry{Text: e}
		if ms, ok := stamps[e]; ok {
			entry.UpdatedAt = time.UnixMilli(ms).UTC()
		}

		out = append(out, entry)
	}

	return out
}

// Stamp is the dates to keep with a memory after a write that turned before into after: an entry the memory already
// held keeps its date, or stays undated, and every other entry, added or changed, was written now.
func Stamp(before, beforeDates, after string, now int64) string {
	stamps := readDates(beforeDates)
	held := map[string]bool{}

	for _, e := range memoryEntries(before) {
		held[e] = true
	}

	out := map[string]int64{}

	for _, e := range memoryEntries(after) {
		switch ms, ok := stamps[e]; {
		case ok && held[e]:
			out[e] = ms
		case held[e]:
		default:
			out[e] = now
		}
	}

	raw, err := json.Marshal(out)
	if err != nil {
		return "{}"
	}

	return string(raw)
}

func readDates(dates string) map[string]int64 {
	stamps := map[string]int64{}
	if dates == "" {
		return stamps
	}

	if err := json.Unmarshal([]byte(dates), &stamps); err != nil {
		return map[string]int64{}
	}

	return stamps
}
