package serviceproxy

import (
	"strings"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
)

// MCPID is the Integration of the remote MCP servers (issue #1772), whose Connections are each a server.
const MCPID = "mcp"

// MCPInputSuffix ends the id of the action of a server's request for input during a call of one of its tools (MRTR):
// <tool>#input. No tool's name holds a # (MCP's tool names are letters, digits, _, - and ., SEP-986), so it is never
// one of the tools the owner sets an answer for, and it always asks.
const MCPInputSuffix = "#input"

// maxMCPActionID bounds the id of an MCP server's action: its tool's name, as long as MCP allows (SEP-986).
const maxMCPActionID = 128

// MCPAction is a remote MCP server's tool as an action of its Connection (issue #1772, decision 9): its id is the
// tool's own name, and it asks until the owner sets another answer, as Omnara asks for an MCP tool by default and
// Onyx's actions that name no default ask. The tools are the server's, so the catalog names them as they come.
func MCPAction(tool, title, description string) Action {
	if capability := integration.MCPCapabilityTitle(tool); capability != "" {
		return Action{
			ID: tool, Service: "Resources and prompts", Name: capability, Text: firstLine(description), Kind: NeedsCare,
		}
	}

	name := title
	if name == "" {
		name = tool
	}

	return Action{ID: tool, Service: "Tools", Name: name, Text: firstLine(description), Kind: NeedsCare}
}

// MCPInputAction is a server's request for input during a call of its tool (MRTR, resultType input_required): the
// owner answers it on his approval card, always, since the server asks him.
func MCPInputAction(tool string) Action {
	return Action{
		ID: tool + MCPInputSuffix, Service: "Questions", Name: "Answer " + tool + "'s question",
		Text: "The server asks something before the tool goes on", Kind: NeedsCare,
	}
}

// mcpCatalog names an MCP server's actions from their ids: each of its tools, and each tool's input. Which tools a
// server has is the server's, read by the integration service; the catalog takes any id a tool may have.
func mcpCatalog() Catalog {
	return Catalog{Integration: MCPID, Known: func(id string) (Action, bool) {
		if tool, ok := strings.CutSuffix(id, MCPInputSuffix); ok && mcpToolID(tool) {
			return MCPInputAction(tool), true
		}

		if !mcpToolID(id) && integration.MCPCapabilityTitle(id) == "" {
			return Action{}, false
		}

		return MCPAction(id, "", ""), true
	}}
}

// mcpToolID says whether id may be a tool's name: 1 to 128 printable characters, no # and no space.
func mcpToolID(id string) bool {
	if id == "" || len(id) > maxMCPActionID || !utf8.ValidString(id) {
		return false
	}

	return !strings.ContainsFunc(id, func(r rune) bool { return r <= ' ' || r == '#' || r == 0x7f })
}

// firstLine is a description's first line, clipped as a title is, for the owner's list of actions.
func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")

	return clipTitle(s)
}
