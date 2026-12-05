package clientcli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Scenario: the owner writes what the reviewer profile keeps and what every
// agent knows about him; a Bot adds a fact about him, which every Bot then
// finds in its prompt, but not in a group's chat. A Bot may not touch a
// profile's memory. A change says how full the memory is, and asks for room
// from 80% (issue #21).
func TestTheMemoriesOfProfilesAndTheOwnerFromTheCLI(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	out, err := w.cmd(t, "memory", "show", "--profile", "reviewer")
	require.NoError(t, err)
	assert.Equal(t, "memory of profile reviewer: 0 of 2200 characters\n", out)

	out, err = w.cmdIn(t, "Run make verify before a review.\n", "memory", "set", "--profile", "reviewer", "-")
	require.NoError(t, err)
	assert.Contains(t, out, "- Run make verify before a review.\n")

	// --agent, its name until 2026-11-28 (issue #1336), still names the profile for one release.
	out, err = w.cmd(t, "memory", "show", "--agent", "reviewer")
	require.NoError(t, err)
	assert.Contains(t, out, "- Run make verify before a review.\n")

	_, err = w.cmd(t, "memory", "show", "--profile", "reviewer", "--agent", "explorer")
	require.ErrorIs(t, err, ErrUsage, "two profiles named")

	_, err = w.cmd(t, "memory", "show", "--profile", "nobody")
	require.ErrorContains(t, err, "not found")

	_, err = w.cmd(t, "memory", "show", "--profile", "reviewer", "--owner")
	require.ErrorIs(t, err, ErrUsage)

	pi := &world{svc: w.svc, url: w.url, home: filepath.Join(t.TempDir(), "coordinator")}
	pi.login(t, bearertoken.Coordinator)

	out, err = pi.cmd(t, "memory", "add", "--owner", "The owner writes in Vietnamese.")
	require.NoError(t, err)
	assert.Equal(t, "memory about the owner: 31 of 1375 characters\n- The owner writes in Vietnamese.\n"+
		"memory: 31 of 1,375 characters (2%)\n", out)

	_, err = pi.cmd(t, "memory", "add", "--profile", "reviewer", "x")
	require.ErrorContains(t, err, "forbidden", "a worker changes its agent's memory through the agent API")

	out, err = pi.cmd(t, "bots", "prompt", "coordinator")
	require.NoError(t, err)
	assert.Contains(t, out, "## About the owner\n\n")
	assert.Regexp(t, `31 of its 1375 characters are used\.\n\n`+
		`- \[\d{4}-\d{2}-\d{2}\] The owner writes in Vietnamese\.\n\n## Memory`, out, "each entry after the day it was last written (issue #2176)")

	// The API gives each entry with when it was last written (issue #2176).
	var owner openapi.Memory
	w.jsonCmd(t, &owner, "", "memory", "show", "--owner")
	require.NotNil(t, owner.Entries)
	require.Len(t, *owner.Entries, 1)
	assert.Equal(t, "The owner writes in Vietnamese.", (*owner.Entries)[0].Text)
	require.NotNil(t, (*owner.Entries)[0].UpdatedAt)
	assert.WithinDuration(t, time.Now(), *(*owner.Entries)[0].UpdatedAt, time.Minute)

	out, err = pi.cmd(t, "bots", "prompt", "--group", "coordinator")
	require.NoError(t, err)
	assert.NotContains(t, out, "Vietnamese", "a group's chat is not given the memory about the owner")

	// Nearly full, the change asks to make room.
	out, err = pi.cmd(t, "memory", "add", "--owner", strings.Repeat("a", 1100))
	require.NoError(t, err)
	assert.Contains(t, out, "memory: 1,132 of 1,375 characters (82%). It is nearly full")
}

// Scenario (issue #2176): a Bot's prompt gives each entry of its memory and of the one about the owner after the day
// it was last written, an entry kept before dates were as undated, and each note with the day it was written.
func TestABotsPromptDatesEachEntryAndNote(t *testing.T) {
	t.Parallel()

	written := time.Date(2026, 12, 3, 22, 30, 0, 0, time.UTC)
	b := openapi.Bot{
		Id: "bot_fake", Name: "fake", Memory: "Kept before dates.\nDeploys on Tuesdays.", MemoryLimit: 2200,
		MemoryEntries: &[]openapi.MemoryEntry{
			{Text: "Kept before dates."}, {Text: "Deploys on Tuesdays.", UpdatedAt: &written},
		},
	}
	owner := kept{
		text: "Writes in Vietnamese.", limit: 1375,
		dated: &[]openapi.MemoryEntry{{Text: "Writes in Vietnamese.", UpdatedAt: &written}},
	}
	notes := []openapi.MemoryNoteInfo{{Path: "/memories/release.md", Bytes: 15, UpdatedAt: written}}

	out := botPrompt(b, owner, notes)

	assert.Contains(t, out, "\n- [2026-12-03] Writes in Vietnamese.\n")
	assert.Contains(t, out, "Your MEMORY.md now:\n\n- [undated] Kept before dates.\n- [2026-12-03] Deploys on Tuesdays.\n")
	assert.Contains(t, out, "\n- /memories/release.md (15B, 2026-12-03)\n")
	assert.Contains(t, out, "The day in brackets before an entry, and beside a note, is when it was last written")
}

// datedEntries is what `memory show --json` gives of a memory's entries, read into a struct of its own rather than the
// API's types, so that the test also runs against a release from before entries were dated (issue #2176 review).
type datedEntries struct {
	Entries []struct {
		Text      string     `json:"text"`
		UpdatedAt *time.Time `json:"updated_at"`
	} `json:"entries"`
}

// Scenario (issue #2176): a Bot adds a fact about the owner from the CLI; reading the memory back as JSON gives the
// entry with the day it was written, today, and the Bot's prompt shows that day before the entry.
func TestAMemoryEntryWrittenFromTheCLIIsDated(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	pi := &world{svc: w.svc, url: w.url, home: filepath.Join(t.TempDir(), "coordinator")}
	pi.login(t, bearertoken.Coordinator)

	_, err := pi.cmd(t, "memory", "add", "--owner", "Reviews on Fridays.")
	require.NoError(t, err)

	var got datedEntries
	w.jsonCmd(t, &got, "", "memory", "show", "--owner")
	require.Len(t, got.Entries, 1, "the memory's entries, each with its date")
	assert.Equal(t, "Reviews on Fridays.", got.Entries[0].Text)
	require.NotNil(t, got.Entries[0].UpdatedAt, "a written entry is dated")
	assert.WithinDuration(t, time.Now(), *got.Entries[0].UpdatedAt, time.Minute)

	out, err := pi.cmd(t, "bots", "prompt", "coordinator")
	require.NoError(t, err)
	assert.Contains(t, out, "\n- ["+got.Entries[0].UpdatedAt.UTC().Format(time.DateOnly)+"] Reviews on Fridays.\n")
}

// Scenario (issue #2176): an entry the memory held before dates were kept is given no date, neither its memory's day
// nor today's: the JSON leaves its date out and the Bot's prompt says it is undated, while an entry added after it is
// dated.
func TestAMemoryEntryFromBeforeDatesReadsAsUndated(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	// The memory about the owner as an earlier release kept it: its text and its day, and no dates of entries.
	w.exec(`INSERT INTO memories (kind, name, memory, updated_at) VALUES ('owner', '', ?, ?)`,
		"Writes in Vietnamese.", time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC).UnixMilli())

	pi := &world{svc: w.svc, url: w.url, home: filepath.Join(t.TempDir(), "coordinator")}
	pi.login(t, bearertoken.Coordinator)

	_, err := pi.cmd(t, "memory", "add", "--owner", "Reviews on Fridays.")
	require.NoError(t, err)

	var got datedEntries
	w.jsonCmd(t, &got, "", "memory", "show", "--owner")
	require.Len(t, got.Entries, 2, "the memory's entries, each with its date")
	assert.Equal(t, "Writes in Vietnamese.", got.Entries[0].Text)
	assert.Nil(t, got.Entries[0].UpdatedAt, "an entry from before dates were kept is undated")
	assert.Equal(t, "Reviews on Fridays.", got.Entries[1].Text)
	assert.NotNil(t, got.Entries[1].UpdatedAt, "the entry added after it is dated")

	out, err := pi.cmd(t, "bots", "prompt", "coordinator")
	require.NoError(t, err)
	assert.Contains(t, out, "\n- [undated] Writes in Vietnamese.\n")
}
