package memorystore

import (
	"encoding/json"
	"slices"
	"time"
)

// When each entry of a memory was last written (issue #2176): MEMORY.md and USER.md are entries one per line, and
// beside the text the store keeps a JSON object from an entry's text to the Unix milliseconds of its last write
// (memories.entry_dates, bots.memory_dates; its shape is below). Each entry is dated so that the agent and the owner can tell a fresh fact
// from a stale one, as Codex treats a memory's updated_at as "a first-class signal: fresher validated evidence usually
// wins" (codex-rs/memories/write/templates/memories/consolidation.md:241, 344) and Claude Code gives its memory files
// last-modified timestamps "helping Claude reason about which memories are fresh vs. stale" (CHANGELOG.md:10696,
// 2.1.75). The date is kept by the store, not written into the text, as Claude Code's comes from the file and not
// from what the model wrote: the 2,200 characters (Hermes's limit) stay the entries', and neither an agent nor the
// owner edits or forges it. An entry from before dates were kept has none and is shown as undated: the memory's own
// updated_at is when any entry last changed, so it would date an old entry as fresh.

// The dates are kept by text, not by line number, so that an entry keeps its date when a write adds or removes an
// entry before it. Two entries may hold the same text (a replace can make one the copy of another), so each text maps
// to the dates of its entries in their order, 0 for one that is undated: {"Reviews on Fridays.": [1764838800000, 0]}
// (issue #2176 review; keying by text and order is this store's own inference, no reference dates lines).

// Entry is one entry of a memory and when it was last written; UpdatedAt is zero for an undated entry.
type Entry struct {
	Text      string
	UpdatedAt time.Time
}

// Dated is a memory's entries with their dates, from its text and the dates kept beside it. Dates that cannot be read
// leave every entry undated rather than failing a read.
func Dated(text, dates string) []Entry {
	stamps := readDates(dates)
	seen := map[string]int{}
	entries := memoryEntries(text)
	out := make([]Entry, 0, len(entries))

	for _, e := range entries {
		entry := Entry{Text: e}
		if ms := nth(stamps[e], seen[e]); ms != 0 {
			entry.UpdatedAt = time.UnixMilli(ms).UTC()
		}

		seen[e]++

		out = append(out, entry)
	}

	return out
}

// Stamp is the dates to keep with a memory after a write that turned before into after: an entry the memory already
// held keeps its date, or stays undated, and every other entry, added or changed, was written now. Of the entries
// with one text, the first as many as before held keep the dates they had, in order, and any more were written now.
func Stamp(before, beforeDates, after string, now int64) string {
	return StampWritten(before, beforeDates, after, -1, now)
}

// StampWritten is Stamp after a change that wrote the entry at position written of after (Apply), -1 for none. That
// entry was written now even when another entry holds its text: of two entries with one text, the one the change
// wrote is dated by it, wherever it stands, and the other keeps its date (issue #2176 review).
func StampWritten(before, beforeDates, after string, written int, now int64) string {
	stamps := readDates(beforeDates)
	held := map[string]int{}

	for _, e := range memoryEntries(before) {
		held[e]++
	}

	out := map[string][]int64{}
	kept := map[string]int{}

	for i, e := range memoryEntries(after) {
		if k := kept[e]; i != written && k < held[e] {
			out[e] = append(out[e], nth(stamps[e], k))
			kept[e]++
		} else {
			out[e] = append(out[e], now)
		}
	}

	for e, ms := range out {
		if !slices.ContainsFunc(ms, func(m int64) bool { return m != 0 }) {
			delete(out, e)
		}
	}

	raw, err := json.Marshal(out)
	if err != nil {
		return "{}"
	}

	return string(raw)
}

// nth is the date of the k-th entry with one text, 0 when it has none.
func nth(ms []int64, k int) int64 {
	if k < len(ms) {
		return ms[k]
	}

	return 0
}

func readDates(dates string) map[string][]int64 {
	stamps := map[string][]int64{}
	if dates == "" {
		return stamps
	}

	if err := json.Unmarshal([]byte(dates), &stamps); err != nil {
		return map[string][]int64{}
	}

	return stamps
}
