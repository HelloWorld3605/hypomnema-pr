import type { AgentCli, Node, NodeTool } from "@/api/generated/types.gen"

// The agent CLIs every machine keeps (issue #919): their names as people know them, a machine's failed updates and
// what an update would download.

export const cliNames: Record<AgentCli["name"], string> = {
  claude: "Claude Code",
  codex: "Codex",
  omp: "omp",
  opencode: "opencode",
  // The official Antigravity CLI: it serves the model gateway's Antigravity turns, not workers (issue #1867).
  agy: "Antigravity CLI (agy)",
  // pi runs every Bot on the control plane's host rather than on worker nodes (issue #1813).
  pi: "pi",
}

const agentCLIs = new Set<string>(Object.keys(cliNames))

// failedUpdates are a machine's agent CLIs whose release it was told but does not use, with why: it keeps the
// version it has meanwhile.
export function failedUpdates(node: Node): NodeTool[] {
  return (node.tools ?? []).filter(
    (tool) => agentCLIs.has(tool.name) && (tool.wanted !== undefined || tool.error !== undefined),
  )
}

// updateNote says one failed update: the release, why, how often the machine tried and when it tries again. A
// machine that will not try again by itself says no time (internal/node/agentcli: RetryAt is zero then), so its
// limit on tries is not repeated here.
export function updateNote(tool: NodeTool, now = Date.now()) {
  const name = cliNames[tool.name as AgentCli["name"]] ?? tool.name
  const parts = [
    `${name} ${tool.wanted ?? ""}`.trim() + ` not used: ${tool.error ?? "no reason given"}`,
  ]
  if (tool.tries) parts.push(tool.tries === 1 ? "1 try" : `${tool.tries} tries`)
  if (tool.retry_at) {
    const at = new Date(tool.retry_at)
    parts.push(
      at.getTime() > now
        ? `next at ${at.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}`
        : "next soon",
    )
  } else if (tool.tries) {
    parts.push("no more until you press Try again")
  }

  return parts.join(" · ")
}

const megabytes = (bytes: number) => `${Math.ceil(bytes / 2 ** 20)} MB`

// downloadNote is the target's download for each system, as "linux/amd64 384 MB".
export function downloadNote(cli: AgentCli) {
  return cli.downloads.map((d) => `${d.system} ${megabytes(d.bytes)}`).join(" · ")
}
