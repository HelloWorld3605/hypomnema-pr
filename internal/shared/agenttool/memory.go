package agenttool

import (
	"fmt"
	"strconv"
	"time"
)

// ToolMemory is the memory's tool (issues #21, #536), one definition in the
// control plane for a worker and a Bot's pi.
const ToolMemory = "memory"

// From this share of its limit a memory's writer is asked to make room, and to
// what share: Coder's 80% and 70% (coderd/x/chatd/chattool/memory.go,
// MemoryConsolidateThreshold), which follow the nudge Claude Code gives.
const (
	memoryFullPercent   = 80
	memoryTargetPercent = 70
)

// MemoryUsage is the line a change's result gives its writer: how full the
// memory is, as Hermes's memory tool says in every result (usage), and from
// 80% a request to make room, as Coder's consolidateNudge. It goes to the
// model only, in a tool's result, never into a prompt the provider caches.
func MemoryUsage(used, limit int) string {
	if limit <= 0 {
		return ""
	}

	percent := used * 100 / limit
	line := fmt.Sprintf("memory: %s of %s characters (%d%%)", thousands(used), thousands(limit), percent)

	if percent >= memoryFullPercent {
		line += fmt.Sprintf(". It is nearly full: merge entries that say the same thing and remove stale or wrong "+
			"ones now, until it is under %d%% (%s characters).", memoryTargetPercent,
			thousands(limit*memoryTargetPercent/100))
	}

	return line
}

// thousands writes n with commas: 2,200.
func thousands(n int) string {
	s := strconv.Itoa(n)

	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}

	return s
}

// MemoryNote is a note of a memory (issue #589) as the start of a chat or a
// task and `hypomnema memory ls` list it: its path and size, as the memory
// tool's view writes it.
func MemoryNote(path string, bytes int) string {
	return path + " (" + HumanSize(bytes) + ")"
}

// DatedMemoryNote is a note as a prompt lists it (issue #2176): its path, size and the day it was last written, as
// MEMORY.md's entries carry theirs (MemoryEntry).
func DatedMemoryNote(path string, bytes int, updatedAt time.Time) string {
	return path + " (" + HumanSize(bytes) + ", " + memoryDay(updatedAt) + ")"
}

// MemoryEntry is an entry of MEMORY.md or USER.md as a prompt gives it (issue #2176): the day it was last written in
// brackets, then the entry, or "[undated]" for an entry written before dates were kept. The date leads the line so it
// reads as the store's and not as part of the entry, as Codex gives each memory block its updated_at beside it
// (codex-rs/memories/write/templates/memories/consolidation.md:241).
func MemoryEntry(text string, updatedAt time.Time) string {
	return "[" + memoryDay(updatedAt) + "] " + text
}

// MemoryDates says what the dates beside a memory's entries and notes are, for the prompt that lists them: Claude
// Code gives memory files their last-modified time "helping Claude reason about which memories are fresh vs. stale"
// (CHANGELOG.md:10696), and Codex weighs updated_at as "a first-class signal: fresher validated evidence usually wins"
// (consolidation.md:344).
const MemoryDates = "The day in brackets before an entry, and beside a note, is when it was last written (UTC); it " +
	"is kept by Hypomnema and is not part of the entry, so leave it out of old_str. An older entry is more likely " +
	"stale: check it before relying on it."

func memoryDay(t time.Time) string {
	if t.IsZero() {
		return "undated"
	}

	return t.UTC().Format(time.DateOnly)
}

// HumanSize is a size as du -h writes it, which Anthropic's memory tool's view
// shows: 512B, 1.5K.
func HumanSize(n int) string {
	if n < 1024 {
		return strconv.Itoa(n) + "B"
	}

	return strconv.FormatFloat(float64(n)/1024, 'f', 1, 64) + "K"
}
