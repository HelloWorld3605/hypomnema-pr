package memorystore

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// The topic notes of the owner's context (issue #1468, decisions 2 and 3): the details of one subject each, a
// client, a project, a group, in a note directly under /memories/context/ beside the core, ContextFile. A prompt run
// of the Bot's Routines gets the core in full and then the list of these notes, each by its path and the title,
// description and other names (aliases) of its frontmatter, so that it reads one when its subject comes up. The list
// is OpenMausBot's topic index (server/memory-topics.ts, parseTopicHeader and renderTopicIndex; server/workspace.ts,
// topicIndexBlock): the server builds it, so that no model has to keep it right. Its limits, 40 topics and 2,000
// characters of entries, are OpenMausBot's (TOPIC_INDEX_MAX_TOPICS, TOPIC_INDEX_MAX_CHARS). The triage's replay
// gives the same list (deploy/thu-ky/triage-memory.mjs, topicList), which topiclist_test.go holds to this one.

// Limits of the list of topic notes.
const (
	maxTopics     = 40
	maxTopicChars = 2000
)

// Topic is a note of the owner's context beside the core: its path under /memories and its text.
type Topic struct {
	Path string
	Text string
}

// Frontmatter is what a topic note says of itself in its frontmatter.
type Frontmatter struct {
	Title       string
	Description string
	Aliases     []string
}

// ParseFrontmatter reads a note's frontmatter: the lines between a first line "---" and the next "---", each
// "key: value", aliases as "[a, b]" or "a, b", a value in matching quotes unquoted. A note without one, or whose
// frontmatter never closes, has none. A key given twice keeps its last value.
func ParseFrontmatter(text string) Frontmatter {
	lines := strings.Split(text, "\n")
	if strings.TrimSpace(lines[0]) != "---" {
		return Frontmatter{}
	}

	end := -1

	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i

			break
		}
	}

	if end < 0 {
		return Frontmatter{}
	}

	var fm Frontmatter

	for _, line := range lines[1:end] {
		key, value, ok := strings.Cut(line, ":")
		if !ok || key == "" {
			continue
		}

		value = strings.TrimSpace(value)

		switch strings.TrimSpace(key) {
		case "title":
			fm.Title = unquote(value)
		case "description":
			fm.Description = unquote(value)
		case "aliases":
			if inner, ok := strings.CutPrefix(value, "["); ok {
				if inner, ok = strings.CutSuffix(inner, "]"); ok {
					value = inner
				}
			}

			fm.Aliases = nil

			for _, a := range strings.Split(value, ",") {
				if a = unquote(a); a != "" {
					fm.Aliases = append(fm.Aliases, a)
				}
			}
		}
	}

	return fm
}

// unquote is a value without the spaces around it and a pair of matching quotes, " or ', around it.
func unquote(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		v = strings.TrimSpace(v[1 : len(v)-1])
	}

	return v
}

// TopicList is the list of topic notes a prompt run gets after the core, empty when there is none: each note directly
// under context/ but the core, by path, with its title, description and other names. At most 40 topics and 2,000
// characters of entries, whole entries; what is left out is counted on a last line. A first entry over the limit
// alone is cut between characters.
func TopicList(notes []Topic) string {
	var topics []Topic

	for _, n := range notes {
		rel, err := relPath(n.Path)
		if err == nil && isContextNote(rel) && rel != contextNote {
			topics = append(topics, Topic{Path: full(rel), Text: n.Text})
		}
	}

	if len(topics) == 0 {
		return ""
	}

	slices.SortFunc(topics, func(a, b Topic) int { return strings.Compare(a.Path, b.Path) })

	var (
		entries []string
		used    int
	)

	for _, t := range topics {
		if len(entries) >= maxTopics {
			break
		}

		fm := ParseFrontmatter(t.Text)
		entry := "- " + t.Path

		var label []string

		for _, s := range []string{fm.Title, fm.Description} {
			if s != "" {
				label = append(label, s)
			}
		}

		if len(label) > 0 {
			entry += ": " + strings.Join(label, " — ")
		}

		if len(fm.Aliases) > 0 {
			entry += " (also: " + strings.Join(fm.Aliases, ", ") + ")"
		}

		// Each entry after the first also takes the newline before it.
		sep := min(len(entries), 1)
		if used+sep+utf8.RuneCountInString(entry) > maxTopicChars {
			if len(entries) > 0 {
				break
			}

			entry = string([]rune(entry)[:maxTopicChars-1]) + "…"
		}

		entries = append(entries, entry)
		used += sep + utf8.RuneCountInString(entry)
	}

	out := "## The owner's topic notes\nThe notes beside your note of the owner's context, as they were when this " +
		"run began: read one with `memory` view when its subject comes up.\n\n" + strings.Join(entries, "\n")
	if more := len(topics) - len(entries); more > 0 {
		out += "\n(" + strconv.Itoa(more) + " more topic notes: view " + ContextDir + " to list them)"
	}

	return out
}

// BotTopicsTx is the list of a Bot's topic notes (TopicList), empty when it has none, with the caller's queries: what a
// prompt run of its Routines gets after the core.
func BotTopicsTx(ctx context.Context, q *store.Queries, id string) (string, error) {
	rows, err := q.ListMemoryNotesUnder(ctx, store.ListMemoryNotesUnderParams{
		Kind: ofBot, Name: id, Pattern: contextDir + "/*",
	})
	if err != nil {
		return "", fmt.Errorf("listing the topic notes of bot %s: %w", id, err)
	}

	topics := make([]Topic, 0, len(rows))
	for _, r := range rows {
		topics = append(topics, Topic{Path: full(r.Path), Text: r.Text})
	}

	return TopicList(topics), nil
}
