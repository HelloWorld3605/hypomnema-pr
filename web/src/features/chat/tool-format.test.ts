import { describe, expect, test } from "vitest"

import type { Step } from "./chat-state"
import {
  bareToolName,
  groupActivitySteps,
  humanizeToolName,
  sumToolDuration,
  type ToolStep,
} from "./tool-format"
import { toolPhrase } from "./tool-row"

const call = (
  key: string,
  name: string,
  opts?: { args?: Record<string, unknown>; duration_ms?: number; error?: boolean; live?: boolean },
): ToolStep => ({
  kind: "tool",
  key,
  name,
  args: opts?.args,
  result: opts?.live
    ? undefined
    : {
        type: "tool_result",
        id: key,
        name,
        output: "ok",
        ...(opts?.error ? { error: true } : {}),
        ...(opts?.duration_ms !== undefined ? { duration_ms: opts.duration_ms } : {}),
      },
})

describe("humanizeToolName", () => {
  test("strips mcp__hypomnema__ and formats brands and acronyms", () => {
    expect(humanizeToolName("mcp__hypomnema__whatsapp_chats")).toBe("WhatsApp chats")
    expect(humanizeToolName("mcp__hypomnema__whatsapp_messages")).toBe("WhatsApp messages")
    expect(humanizeToolName("mcp__hypomnema__telegram_send")).toBe("Telegram send")
    expect(humanizeToolName("mcp__hypomnema__zalo_chats")).toBe("Zalo chats")
    expect(humanizeToolName("mcp__hypomnema__lark_messages")).toBe("Lark messages")
  })

  test("formats external MCP servers with middle dot and strips duplicate server prefix", () => {
    expect(humanizeToolName("mcp__github__list_issues")).toBe("GitHub · List issues")
    expect(humanizeToolName("mcp__github__create_pr")).toBe("GitHub · Create PR")
    expect(humanizeToolName("mcp__gmail__search_threads")).toBe("Gmail · Search threads")
    expect(humanizeToolName("mcp__slack__slack_post_message")).toBe("Slack · Post message")
  })

  test("maps codemode and general snake_case with acronyms", () => {
    expect(humanizeToolName("codemode")).toBe("Code")
    expect(humanizeToolName("mcp__hypomnema__codemode")).toBe("Code")
    expect(humanizeToolName("run_sql_query")).toBe("Run SQL query")
    expect(humanizeToolName("fetch_api_url")).toBe("Fetch API URL")
    expect(humanizeToolName("inspect_mcp_server")).toBe("Inspect MCP server")
  })

  test("preserves built-in harness tool names", () => {
    for (const name of ["bash", "read", "write", "edit", "grep", "find", "ls"]) {
      expect(humanizeToolName(name)).toBe(name)
    }
  })

  test("bareToolName strips mcp__hypomnema__ only", () => {
    expect(bareToolName("mcp__hypomnema__bash")).toBe("bash")
    expect(bareToolName("mcp__github__list_issues")).toBe("mcp__github__list_issues")
    expect(bareToolName("codemode")).toBe("codemode")
  })
})

describe("groupActivitySteps", () => {
  test("groups 2+ consecutive identical tool calls into one tool-group", () => {
    const steps: Exclude<Step, { kind: "app" }>[] = [
      call("c1", "mcp__hypomnema__whatsapp_chats", { duration_ms: 50 }),
      call("c2", "mcp__hypomnema__whatsapp_messages", { args: { chat: "a" }, duration_ms: 100 }),
      call("c3", "mcp__hypomnema__whatsapp_messages", { args: { chat: "b" }, duration_ms: 200 }),
      call("c4", "mcp__hypomnema__whatsapp_messages", { args: { chat: "c" }, duration_ms: 300 }),
    ]

    const grouped = groupActivitySteps(steps, toolPhrase)
    expect(grouped).toHaveLength(2)
    expect(grouped[0]?.kind).toBe("step")
    const second = grouped[1]
    expect(second?.kind).toBe("tool-group")
    const groupSteps = second?.kind === "tool-group" ? second.steps : []
    expect(groupSteps).toHaveLength(3)
    expect(sumToolDuration(groupSteps)).toBe(600)
  })

  test("does not group non-consecutive calls or calls separated by thinking", () => {
    const steps: Exclude<Step, { kind: "app" }>[] = [
      call("c1", "mcp__hypomnema__whatsapp_messages"),
      call("c2", "mcp__hypomnema__whatsapp_chats"),
      call("c3", "mcp__hypomnema__whatsapp_messages"),
      { kind: "thinking", key: "t1", text: "checking another chat" },
      call("c4", "mcp__hypomnema__whatsapp_messages"),
    ]

    const grouped = groupActivitySteps(steps, toolPhrase)
    expect(grouped).toHaveLength(5)
    expect(grouped.every((entry) => entry.kind === "step")).toBe(true)
  })

  test("does not group consecutive calls with distinct targets or different status", () => {
    const steps: Exclude<Step, { kind: "app" }>[] = [
      call("c1", "bash", { args: { command: "superset export" } }),
      call("c2", "bash", { args: { command: "lark send" } }),
      call("c3", "mcp__hypomnema__whatsapp_messages"),
      call("c4", "mcp__hypomnema__whatsapp_messages", { error: true }),
      call("c5", "mcp__hypomnema__whatsapp_messages", { live: true }),
    ]

    const grouped = groupActivitySteps(steps, toolPhrase)
    expect(grouped).toHaveLength(5)
    expect(grouped.every((entry) => entry.kind === "step")).toBe(true)
  })

  test("sumToolDuration returns undefined when no step reports duration", () => {
    const steps = [
      call("c1", "mcp__hypomnema__whatsapp_messages"),
      call("c2", "mcp__hypomnema__whatsapp_messages"),
    ]
    expect(sumToolDuration(steps)).toBeUndefined()
  })
})
