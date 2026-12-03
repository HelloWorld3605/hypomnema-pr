package memorystore_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
)

// topicListCases is the file of notes and the topic list each gives, which the triage's replay holds its own list to
// as well (deploy/thu-ky/triage-memory.test.mjs).
const topicListCases = "../../../../deploy/thu-ky/topic-list-cases.json"

// Scenario: issue #1468, decision 3: a prompt run of a Bot's Routines gets, after the core of the owner's context,
// the list of its topic notes, each note directly under /memories/context/ but the core, by its path and the title,
// description and other names of its frontmatter, at most 40 topics and 2,000 characters (OpenMausBot's topic index,
// server/memory-topics.ts renderTopicIndex). A Bot with no topic note gets no list, so its runs are as before. The
// triage's replay gives the model the same list: both are held to one file of cases, so they cannot drift.
func TestTheTopicListIsTheReplaysAndOpenMausBotsIndex(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(topicListCases)
	require.NoError(t, err)

	var file struct {
		Cases []struct {
			Name  string            `json:"name"`
			Notes map[string]string `json:"notes"`
			Want  string            `json:"want"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &file))
	require.Len(t, file.Cases, 6)

	for _, c := range file.Cases {
		// A map has no order: the list sorts the notes by path itself, as the store lists them.
		var notes []memorystore.Topic
		for path, text := range c.Notes {
			notes = append(notes, memorystore.Topic{Path: memorystore.Root + "/" + path, Text: text})
		}

		assert.Equal(t, c.Want, memorystore.TopicList(notes), c.Name)
	}

	assert.Empty(t, memorystore.TopicList(nil), "no note, no list")
	assert.Equal(t, memorystore.Frontmatter{Title: "Bếp Lửa", Aliases: []string{"b", "c"}},
		memorystore.ParseFrontmatter("  ---  \ntitle: first\ntitle: \"Bếp Lửa\" \naliases: [a]\n"+
			"aliases: [ 'b' , , c ]\n---"), "a key given twice keeps its last value")
}

// Scenario: issue #1468 step 3: a Routine's read run, which nobody watches, may only add to the notes of the owner's
// context, directly under /memories/context/: create a note there, or insert lines into one. Every command that
// rewrites or removes text is refused whatever it names, as Hermes's unattended background review keeps `add` and is
// refused `patch` and `remove` (tools/memory_tool.py, _background_delete_gate); so is every write elsewhere.
func TestAReadRunMayOnlyAddToTheOwnersContext(t *testing.T) {
	t.Parallel()

	text := "x"
	line := 0
	for path, may := range map[string]bool{
		"/memories/context/owner.md":            true,
		"/memories/context/lumen.md":            true,
		"  /memories/context/kite.md  ":         true,
		"/memories/context/../context/lumen.md": false,
		"/memories/context/../owner.md":         false,
		"/memories/context/a/b.md":              false,
		"/memories/context":                     false,
		"/memories/MEMORY.md":                   false,
		"/memories/USER.md":                     false,
		"/memories/projects/lumen.md":           false,
		"/memories/owner.md":                    false,
		"/memories/context2/x.md":               false,
	} {
		for _, c := range []memorystore.Command{
			{Command: memorystore.Create, Path: path, FileText: &text},
			{Command: memorystore.Insert, Path: path, InsertLine: &line, InsertText: &text},
		} {
			assert.Equal(t, may, memorystore.ReadRunMayChange(c), "%s %s", c.Command, path)
			assert.False(t, memorystore.Rewrites(c), "%s %s", c.Command, path)
		}

		for _, c := range []memorystore.Command{
			{Command: memorystore.StrReplace, Path: path, OldStr: &text, NewStr: &text},
			{Command: memorystore.Delete, Path: path},
			{Command: memorystore.Rename, OldPath: path, NewPath: "/memories/context/new.md"},
		} {
			assert.False(t, memorystore.ReadRunMayChange(c), "%s %s", c.Command, path)
			assert.True(t, memorystore.Rewrites(c), "%s %s", c.Command, path)
		}

		assert.True(t, memorystore.ReadRunMayChange(memorystore.Command{Command: memorystore.View, Path: path}), path)
	}

	assert.False(t, memorystore.ReadRunMayChange(memorystore.Command{Command: "undo", Path: memorystore.ContextFile}))
	assert.False(t, memorystore.Rewrites(memorystore.Command{Command: "undo", Path: memorystore.ContextFile}))
}
