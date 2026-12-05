package agenttool

import (
	"fmt"
	"slices"
	"strings"
)

// The lines of the "Tools" block (ToolGuide) for a remote MCP server's tools (issue #1772, PR 9): a server whose own
// tools an agent has, named <label>__<tool> (integration's agentToolName), gets the line its tools call for, as a
// family of Hypomnema's own gets its WhenToUse. It is keyed by the server's tool names, not by its address or its
// label: the owner may name the Connection as he likes, and the line is shown only when the agent was given the tools
// themselves, which is so only when it may use the Connection (a Bot's list with the Connection on for chats, a
// worker's Run or the workers switch) and neither tool was taken away by its include and exclude lists. OpenClaw
// gates a tool's hint on the tool being there (src/agents/system-prompt.ts:598-653) and Hermes drops a line whose
// tool is absent (agent/prompt_builder.py:525-533).

// ServerGuide is the line of a remote MCP server whose agent has every one of Tools, by their names at the server.
type ServerGuide struct {
	// Title names the line, as a family's title does.
	Title string
	// Tools are the server's tools the line is about, by their own names, in the order WhenToUse names them.
	Tools []string
	// WhenToUse is the line, with a %s for each of Tools, which becomes its name as the agent calls it.
	WhenToUse string
}

// ServerGuides are the remote MCP servers with a line of their own: Context7, the first server the owner added for
// every Bot and worker (owner, 2026-12-04), whose two tools work as a pair: its server tells an agent to call
// resolve-library-id before query-docs unless it is given the id (upstash/context7 packages/mcp/src/index.ts:363,
// :464 at 864b5aa). The line's words are the owner's (issue #1772, PR 9).
var ServerGuides = []ServerGuide{
	{
		Title: "Context7", Tools: []string{"resolve-library-id", "query-docs"},
		WhenToUse: "For a library's API, configuration or version, resolve the id first (%s), then query with the " +
			"whole question (%s).",
	},
}

// serverGuideLines are the lines of the servers whose tools are among tools: one for each label that has them all.
func serverGuideLines(tools []string) []string {
	var lines []string

	for _, g := range ServerGuides {
		if len(g.Tools) == 0 {
			continue
		}

		var labels []string

		for _, name := range tools {
			label, ok := strings.CutSuffix(name, "__"+g.Tools[0])
			if !ok || label == "" || slices.Contains(labels, label) {
				continue
			}

			if !slices.ContainsFunc(g.Tools[1:], func(t string) bool { return !slices.Contains(tools, label+"__"+t) }) {
				labels = append(labels, label)
			}
		}

		slices.Sort(labels)

		for _, label := range labels {
			names := make([]any, 0, len(g.Tools))
			for _, t := range g.Tools {
				names = append(names, label+"__"+t)
			}

			lines = append(lines, "- "+g.Title+": "+fmt.Sprintf(g.WhenToUse, names...)+"\n")
		}
	}

	return lines
}
