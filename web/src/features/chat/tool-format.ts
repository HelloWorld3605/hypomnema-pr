import type { Step } from "./chat-state"

// Humanize MCP and snake_case tool names and collapse consecutive identical tool calls:
// - MCP prefix stripping & sentence casing: adapted from web/src/features/tasks/tool-title.ts
//   (from Omnigent web/src/lib/toolTitle.ts), Orca native-chat-tool-identity.ts, and
//   OpenMausBot src/lib/tool-step-label.ts.
// - Consecutive identical call grouping with `× N`: from Rakazo ToolActivityDisclosure.tsx.

const BUILTIN_NAMES = new Set(["bash", "read", "write", "edit", "grep", "find", "ls"])

const EXACT_LABELS: Record<string, string> = {
  codemode: "Code",
}

const SPECIAL_WORDS: Record<string, string> = {
  ai: "AI",
  api: "API",
  cli: "CLI",
  csv: "CSV",
  db: "DB",
  github: "GitHub",
  gmail: "Gmail",
  html: "HTML",
  http: "HTTP",
  https: "HTTPS",
  hypomnema: "Hypomnema",
  id: "ID",
  ids: "IDs",
  json: "JSON",
  lark: "Lark",
  linear: "Linear",
  llm: "LLM",
  mcp: "MCP",
  muse: "Muse",
  notion: "Notion",
  oauth: "OAuth",
  openai: "OpenAI",
  os: "OS",
  pdf: "PDF",
  pr: "PR",
  prs: "PRs",
  sdk: "SDK",
  slack: "Slack",
  sql: "SQL",
  ssh: "SSH",
  superset: "Superset",
  telegram: "Telegram",
  ui: "UI",
  uri: "URI",
  url: "URL",
  urls: "URLs",
  whatsapp: "WhatsApp",
  youtube: "YouTube",
  zalo: "Zalo",
}

const MCP_PREFIX_RE = /^mcp__([A-Za-z0-9](?:[\w-]*?[A-Za-z0-9])?)__([\s\S]+)$/

function ownValue<T>(record: Readonly<Record<string, T>>, key: string): T | undefined {
  return Object.hasOwn(record, key) ? record[key] : undefined
}

function identifierWords(identifier: string): string[] {
  return identifier
    .replace(/([a-z0-9])([A-Z])/g, "$1 $2")
    .replace(/([A-Z]+)([A-Z][a-z])/g, "$1 $2")
    .split(/[\s_.-]+/)
    .filter((word) => word.length > 0)
    .map((word) => word.toLowerCase())
}

function sentenceCase(words: string[]): string {
  return words
    .map((word, index) => {
      const special = ownValue(SPECIAL_WORDS, word)
      if (special !== undefined) return special

      return index === 0 ? word.charAt(0).toUpperCase() + word.slice(1) : word
    })
    .join(" ")
}

/** Strip Hypomnema's own MCP server prefix so built-in verbs/icons match bare and prefixed names. */
export function bareToolName(name: string): string {
  const trimmed = name.trim()

  return trimmed.startsWith("mcp__hypomnema__") ? trimmed.slice("mcp__hypomnema__".length) : trimmed
}

/**
 * Turn a raw tool identifier into a human-friendly label:
 * - `mcp__hypomnema__whatsapp_messages` -> `"WhatsApp messages"`
 * - `mcp__github__list_issues` -> `"GitHub · List issues"`
 * - `codemode` -> `"Code"`
 * - Built-in harness names (`bash`, `read`, ...) stay lowercase when shown bare.
 */
export function humanizeToolName(name: string): string {
  const trimmed = name.trim()
  if (trimmed === "") return name

  const match = MCP_PREFIX_RE.exec(trimmed)
  if (match !== null) {
    const server = match[1]!
    const tool = match[2]!
    if (server === "hypomnema") return humanizeToolName(tool)

    const serverWords = identifierWords(server)
    let toolWords = identifierWords(tool)
    let shared = 0
    while (shared < serverWords.length && shared < toolWords.length - 1) {
      if (toolWords[shared] !== serverWords[shared]) break
      shared += 1
    }
    toolWords = toolWords.slice(shared)

    const serverLabel = sentenceCase(serverWords) || server
    const toolLabel = ownValue(EXACT_LABELS, tool) ?? (sentenceCase(toolWords) || tool)

    return `${serverLabel} · ${toolLabel}`
  }

  if (BUILTIN_NAMES.has(trimmed)) return trimmed

  const exact = ownValue(EXACT_LABELS, trimmed)
  if (exact !== undefined) return exact

  const label = sentenceCase(identifierWords(trimmed))

  return label.length > 0 ? label : trimmed
}

export type ToolStep = Extract<Step, { kind: "tool" }>
type ActivityStep = Exclude<Step, { kind: "app" }>

type ActivityEntry =
  | { kind: "step"; key: string; step: ActivityStep }
  | { kind: "tool-group"; key: string; name: string; steps: ToolStep[] }

type PhraseLike = { verb: string | null; target: string }
type PhraseFn = (name: string, args?: Record<string, unknown>) => PhraseLike

const defaultPhrase: PhraseFn = (name) => ({ verb: null, target: humanizeToolName(name) })

function groupSignature(step: ToolStep, phraseOf: PhraseFn): string {
  const phrase = phraseOf(step.name, step.args)
  const state = !step.result ? "running" : step.result.error ? "error" : "ok"

  return `${step.name}\0${state}\0${phrase.verb ?? ""}\0${phrase.target}`
}

/**
 * Collapse 2+ consecutive identical tool calls (same tool name, rendered phrase, and status)
 * into a single grouped entry; non-consecutive calls and calls with distinct targets stay separate.
 */
export function groupActivitySteps(
  steps: readonly ActivityStep[],
  phraseOf: PhraseFn = defaultPhrase,
): ActivityEntry[] {
  const entries: ActivityEntry[] = []
  let i = 0

  while (i < steps.length) {
    const current = steps[i]!
    if (current.kind !== "tool") {
      entries.push({ kind: "step", key: current.key, step: current })
      i += 1
      continue
    }

    const sig = groupSignature(current, phraseOf)
    const run: ToolStep[] = [current]
    let j = i + 1

    while (j < steps.length) {
      const next = steps[j]!
      if (next.kind !== "tool" || groupSignature(next, phraseOf) !== sig) break
      run.push(next)
      j += 1
    }

    if (run.length === 1) {
      entries.push({ kind: "step", key: current.key, step: current })
    } else {
      entries.push({
        kind: "tool-group",
        key: `group-${current.key}`,
        name: current.name,
        steps: run,
      })
    }

    i = j
  }

  return entries
}

/** Sum finite durations across a group of tool calls, or undefined when none report a duration. */
export function sumToolDuration(steps: readonly ToolStep[]): number | undefined {
  let total = 0
  let any = false

  for (const step of steps) {
    const ms = step.result?.duration_ms
    if (typeof ms === "number" && Number.isFinite(ms) && ms >= 0) {
      total += ms
      any = true
    }
  }

  return any ? total : undefined
}
