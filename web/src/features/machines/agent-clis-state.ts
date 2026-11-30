import type { AgentCli, Node, NodeTool } from "@/api/generated/types.gen"

// The agent CLIs every machine keeps (issue #919): their names as people know them, a machine's failed updates and
// what an update would download.

export const cliNames: Record<AgentCli["name"], string> = {
  claude: "Claude Code",
  codex: "Codex",
  omp: "omp",
  opencode: "opencode",
}

const agentCLIs = new Set<string>(Object.keys(cliNames))

// failedUpdates are a machine's agent CLIs whose release it was told but does not use, with why: it keeps the
// version it has meanwhile.
export function failedUpdates(node: Node): NodeTool[] {
  return (node.tools ?? []).filter(
    (tool) => agentCLIs.has(tool.name) && (tool.wanted !== undefined || tool.error !== undefined),
  )
}

// maxTries is how often a machine tries a release by itself (internal/node/agentcli MaxTries).
const maxTries = 3

// updateNote says one failed update: the release, why, and when the machine tries again.
export function updateNote(tool: NodeTool, now = Date.now()) {
  const name = cliNames[tool.name as AgentCli["name"]] ?? tool.name
  const parts = [
    `${name} ${tool.wanted ?? ""}`.trim() + ` not used: ${tool.error ?? "no reason given"}`,
  ]
  if (tool.tries) parts.push(`try ${tool.tries} of ${maxTries}`)
  if (tool.retry_at) {
    const at = new Date(tool.retry_at)
    parts.push(
      at.getTime() > now
        ? `next at ${at.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}`
        : "next soon",
    )
  } else if (tool.tries && tool.tries >= maxTries) {
    parts.push("gave up until you try again")
  }

  return parts.join(" · ")
}

// megabytes writes a size in whole MB.
export const megabytes = (bytes: number) => `${Math.ceil(bytes / 2 ** 20)} MB`

// downloadNote is the target's download for each system, as "linux/amd64 384 MB".
export function downloadNote(cli: AgentCli) {
  return cli.downloads.map((d) => `${d.system} ${megabytes(d.bytes)}`).join(" · ")
}
