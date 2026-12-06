import { render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test } from "vitest"

import type { ChatPart } from "@/api/generated/types.gen"

import { ChatItemView } from "./chat-items"
import type { Step } from "./chat-state"
import { outputPreview, toolDuration, toolPhrase } from "./tool-row"

const tool = (
  name: string,
  args: Record<string, unknown> | undefined,
  result: ChatPart,
  key = name,
): Step => ({
  kind: "tool",
  key,
  name,
  args,
  result,
})

const drawn = (steps: Step[]) =>
  render(
    <ChatItemView
      item={{ kind: "activity", key: "a1", steps, open: true }}
      working={false}
      botName="reporter"
    />,
  )

describe("a tool row's words (issue #441)", () => {
  test("say what the call did, as Codex names a finished call", () => {
    expect(toolPhrase("bash", { command: "ls -la\necho done" })).toEqual({
      verb: "Ran",
      target: "ls -la",
    })
    expect(toolPhrase("read", { path: "report.sql" })).toEqual({
      verb: "Read",
      target: "report.sql",
    })
    expect(toolPhrase("grep", { pattern: "TODO" })).toEqual({
      verb: "Searched for",
      target: "TODO",
    })
    expect(toolPhrase("hypomnema_web", { query: "lark cards" })).toEqual({
      verb: "Hypomnema web",
      target: "lark cards",
    })
    expect(toolPhrase("mcp__hypomnema__whatsapp_messages", { chat: "123@g.us" })).toEqual({
      verb: null,
      target: "WhatsApp messages",
    })
    expect(toolPhrase("mcp__github__list_issues", undefined)).toEqual({
      verb: null,
      target: "GitHub · List issues",
    })
    expect(toolPhrase("codemode", undefined)).toEqual({
      verb: null,
      target: "Code",
    })
  })

  test("name the tool alone when its Bot shows no arguments", () => {
    expect(toolPhrase("bash", undefined)).toEqual({ verb: null, target: "bash" })
  })

  test("give the time as Orca does", () => {
    expect(toolDuration(42)).toBe("42ms")
    expect(toolDuration(4200)).toBe("4s")
    expect(toolDuration(65_000)).toBe("1m 5s")
    expect(toolDuration(undefined)).toBeNull()
  })

  test("show the first 1,000 characters of an output until all is asked for", () => {
    const long = "x".repeat(1500)
    expect(outputPreview(long, false)).toEqual({ text: "x".repeat(1000), more: true })
    expect(outputPreview(long, true)).toEqual({ text: long, more: false })
    expect(outputPreview("short", false)).toEqual({ text: "short", more: false })
  })
})

describe("a tool row", () => {
  // Scenario: the Bot shows its calls in full. A failed bash call's row says what it ran, the time and that it
  // failed; it opens to the command and the output's first 1,000 characters, and Show all gives the rest.
  test("opens to the command and the output, with Show all for a long one", async () => {
    const user = userEvent.setup()
    const output = `${"row\n".repeat(300)}END`
    drawn([
      tool(
        "bash",
        { command: "cat report.sql" },
        { type: "tool_result", id: "t1", name: "bash", output, error: true, duration_ms: 4200 },
      ),
    ])

    const row = screen.getByRole("button", { name: /Ran cat report\.sql/ })
    expect(within(row).getByLabelText("failed")).toBeInTheDocument()
    expect(within(row).getByText("4s")).toBeInTheDocument()

    await user.click(row)
    expect(screen.getByLabelText("Input")).toHaveTextContent("cat report.sql")
    expect(screen.getByLabelText("Output")).not.toHaveTextContent("END")

    await user.click(screen.getByRole("button", { name: /Show all \(1,203 characters\)/ }))
    expect(screen.getByLabelText("Output")).toHaveTextContent("END")
    expect(screen.queryByRole("button", { name: /Show all/ })).not.toBeInTheDocument()
  })

  // Scenario: the Bot shows its calls on, so the server sent the tool's name without arguments, output or time.
  // The row names the tool and does not open.
  test("is a line that does not open when its Bot shows no detail", () => {
    drawn([tool("bash", undefined, { type: "tool_result", id: "t1", name: "bash" })])

    expect(screen.getByText("bash")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: /bash/ })).not.toBeInTheDocument()
    expect(screen.queryByLabelText("Output")).not.toBeInTheDocument()
  })

  test("humanizes MCP tool names and keeps the raw name inside the expanded detail", async () => {
    const user = userEvent.setup()
    drawn([
      tool(
        "mcp__hypomnema__whatsapp_chats",
        { limit: 20 },
        {
          type: "tool_result",
          id: "t1",
          name: "mcp__hypomnema__whatsapp_chats",
          output: '{"chats": []}',
          duration_ms: 120,
        },
        "k1",
      ),
    ])

    const row = screen.getByRole("button", { name: /WhatsApp chats/ })
    expect(screen.queryByText("mcp__hypomnema__whatsapp_chats")).not.toBeInTheDocument()

    await user.click(row)
    expect(screen.getByLabelText("Tool name")).toHaveTextContent("mcp__hypomnema__whatsapp_chats")
    expect(screen.getByLabelText("Input")).toHaveTextContent('"limit": 20')
  })

  test("groups consecutive identical MCP calls into one expandable row with total duration", async () => {
    const user = userEvent.setup()
    const steps: Step[] = [
      tool(
        "mcp__hypomnema__whatsapp_chats",
        { limit: 10 },
        {
          type: "tool_result",
          id: "c0",
          name: "mcp__hypomnema__whatsapp_chats",
          output: "chats",
          duration_ms: 100,
        },
        "c0",
      ),
      ...Array.from({ length: 4 }, (_, i) =>
        tool(
          "mcp__hypomnema__whatsapp_messages",
          { chat: `chat_${i + 1}` },
          {
            type: "tool_result",
            id: `m${i + 1}`,
            name: "mcp__hypomnema__whatsapp_messages",
            output: `messages for chat ${i + 1}`,
            duration_ms: 500,
          },
          `m${i + 1}`,
        ),
      ),
    ]
    drawn(steps)

    await user.click(screen.getByRole("button", { name: /Ran 5 tools/ }))

    const groupRow = screen.getByRole("button", { name: /WhatsApp messages\s*× 4/ })
    expect(within(groupRow).getByText("2s")).toBeInTheDocument()
    expect(screen.queryByLabelText("Input")).not.toBeInTheDocument()

    await user.click(groupRow)
    const individualRows = screen.getAllByRole("button", { name: /^WhatsApp messages took 500ms$/ })
    expect(individualRows).toHaveLength(4)

    await user.click(individualRows[1]!)
    expect(screen.getByLabelText("Tool name")).toHaveTextContent(
      "mcp__hypomnema__whatsapp_messages",
    )
    expect(screen.getByLabelText("Input")).toHaveTextContent('"chat": "chat_2"')
    expect(screen.getByLabelText("Output")).toHaveTextContent("messages for chat 2")
  })

  test("renders grouped repeated calls without detail as a non-expandable row", async () => {
    const user = userEvent.setup()
    drawn([
      tool(
        "mcp__hypomnema__whatsapp_messages",
        undefined,
        { type: "tool_result", id: "m1", name: "mcp__hypomnema__whatsapp_messages" },
        "m1",
      ),
      tool(
        "mcp__hypomnema__whatsapp_messages",
        undefined,
        { type: "tool_result", id: "m2", name: "mcp__hypomnema__whatsapp_messages" },
        "m2",
      ),
    ])

    await user.click(screen.getByRole("button", { name: /Ran 2 tools/ }))
    expect(screen.getByText("WhatsApp messages")).toBeInTheDocument()
    expect(screen.getByText("× 2")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: /WhatsApp messages/ })).not.toBeInTheDocument()
  })
})
