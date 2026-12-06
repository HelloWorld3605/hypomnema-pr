import { act, fireEvent, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"

import { useAttachments } from "./attachments"
import { Composer } from "./composer"
import { draftsKey } from "./drafts"
import { syncPromptStash } from "./prompt-stash"

const setup = (working = false, send: (text: string) => Promise<void> = async () => {}) => {
  const onSend = vi.fn<(text: string, files: unknown[]) => Promise<void>>(send)
  const onStop = vi.fn<() => void>()
  render(<Composer onSend={onSend} onStop={onStop} working={working} botName="coordinator" />)

  return { onSend, onStop, box: screen.getByRole("textbox", { name: "Message" }) }
}

// Scenario: the owner types a message; Enter sends it and clears the box, Shift+Enter starts a new line.
test("Enter sends and Shift+Enter breaks the line", async () => {
  const user = userEvent.setup()
  const { onSend, box } = setup()

  await user.type(box, "add a page{Shift>}{Enter}{/Shift}with a test")
  expect(onSend).not.toHaveBeenCalled()

  await user.type(box, "{Enter}")
  expect(onSend).toHaveBeenCalledWith("add a page\nwith a test", [])
  expect(box).toHaveValue("")
})

// Scenario: typing Vietnamese with an input method, Enter confirms the composed word and must not send.
test("Enter while an input method composes does not send", () => {
  const { onSend, box } = setup()

  fireEvent.change(box, { target: { value: "thêm trang" } })
  fireEvent.keyDown(box, { key: "Enter", isComposing: true })

  expect(onSend).not.toHaveBeenCalled()
})

// Scenario: the server refuses the message. The box says why and gives the text back to send again.
test("a failed send keeps the text and says why", async () => {
  const user = userEvent.setup()
  const { box } = setup(false, async () => {
    throw { code: "unavailable", message: "the coordinator is not running" }
  })

  await user.type(box, "add a page{Enter}")

  expect(await screen.findByRole("alert")).toHaveTextContent(
    "Not sent: the coordinator is not running",
  )
  expect(box).toHaveValue("add a page")

  await user.click(screen.getByRole("button", { name: "Dismiss" }))
  expect(screen.queryByRole("alert")).not.toBeInTheDocument()
})

// Scenario: the Bot is working; the owner can stop it, or add a message it gets as a follow-up. The box names the
// chat's Bot.
test("while pi works, Stop shows and asks it to stop", async () => {
  const user = userEvent.setup()
  const { onStop } = setup(true)

  await user.click(screen.getByRole("button", { name: "Stop" }))
  expect(onStop).toHaveBeenCalled()
  expect(screen.getByRole("textbox", { name: "Message" })).toHaveAttribute(
    "placeholder",
    "Add to what coordinator is doing",
  )
})

test("an empty message cannot be sent", () => {
  setup()

  expect(screen.getByRole("button", { name: "Send" })).toBeDisabled()
})

// Scenario: the owner sends a message and reloads before its answer came. The page going stops the send, which may
// have reached the server; the page saves its drafts as it goes, and the sent text is not among them (issue #480).
// A send whose answer is lost and the page stays: the text is back a moment later, to send again.
test("a send whose answer is lost is not kept as the draft as the page goes", async () => {
  vi.useFakeTimers()
  try {
    const onSend = vi.fn<(text: string, files: unknown[]) => Promise<void>>(async () => {
      throw new TypeError("Failed to fetch")
    })
    render(
      <Composer
        onSend={onSend}
        onStop={() => {}}
        working={false}
        botName="coordinator"
        draft={{ key: "chat:cht_lost" }}
      />,
    )
    const box = screen.getByRole("textbox", { name: "Message" })

    fireEvent.change(box, { target: { value: "and a test for it" } })
    fireEvent.keyDown(box, { key: "Enter" })
    await act(async () => {})
    expect(onSend).toHaveBeenCalledWith("and a test for it", [])
    expect(box).toHaveValue("")

    window.dispatchEvent(new Event("pagehide"))
    expect(JSON.parse(localStorage.getItem(draftsKey) ?? "{}")).not.toHaveProperty("chat:cht_lost")

    await act(() => vi.advanceTimersByTimeAsync(1000))
    expect(box).toHaveValue("and a test for it")
    expect(screen.getByRole("alert")).toHaveTextContent("Not sent: Failed to fetch")
  } finally {
    vi.useRealTimers()
  }
})

// Scenario: the owner edits a queued message (issue #497): its text comes into the box, after what is typed there.
test("a queued message taken back to edit goes into the box", async () => {
  const user = userEvent.setup()
  const props = {
    onSend: vi.fn<(text: string) => Promise<void>>(),
    onStop: vi.fn<() => void>(),
    working: true,
    botName: "coordinator",
  }
  const { rerender } = render(<Composer {...props} put={{ text: "and the totals", at: 1 }} />)
  const box = screen.getByRole("textbox", { name: "Message" })

  expect(box).toHaveValue("and the totals")

  await user.clear(box)
  await user.type(box, "first")
  rerender(<Composer {...props} put={{ text: "then this", at: 2 }} />)

  expect(box).toHaveValue("first\n\nthen this")
})

// A composer whose files are a draft's, as the New chat page's are after a reload (issue #433).
function WithFiles({
  onSend,
  onSendingChange,
  draftKey,
}: {
  onSend: () => Promise<unknown>
  onSendingChange?: (sending: boolean) => void
  draftKey: string
}) {
  const attachments = useAttachments("cht_sent", "coordinator", { files: [report] })

  return (
    <Composer
      onSend={onSend}
      onSendingChange={onSendingChange}
      onStop={() => {}}
      working={false}
      botName="coordinator"
      attachments={attachments}
      draft={{ key: draftKey, chat: "cht_sent", bot: "coordinator" }}
    />
  )
}

const report = { name: "report.pdf", path: "attachments/cht_sent/report.pdf", size: 15 }
const stored = () => JSON.parse(localStorage.getItem(draftsKey) ?? "{}") as Record<string, unknown>

// Scenario: the owner sends a message with a file from the New chat page, and the page goes (a reload, the next
// New chat) before the send has finished: on the New chat page it ends only after the chat's page has opened. The
// message went with its file, so neither its text nor its file is the next draft (issue #1080).
test("a message being sent leaves nothing in the draft as the page goes", async () => {
  let sent: () => void = () => {}
  render(
    <WithFiles draftKey="new:sending" onSend={() => new Promise<void>((done) => (sent = done))} />,
  )
  const box = screen.getByRole("textbox", { name: "Message" })

  fireEvent.change(box, { target: { value: "summarise this report" } })
  fireEvent.keyDown(box, { key: "Enter" })
  await act(async () => {})

  window.dispatchEvent(new Event("pagehide"))
  expect(stored()).not.toHaveProperty("new:sending")

  await act(async () => sent())
  window.dispatchEvent(new Event("pagehide"))
  expect(stored()).not.toHaveProperty("new:sending")
})

// Scenario: the server refuses the message: its text and its file are the draft again, to send later.
test("a message that was not sent is the draft again", async () => {
  render(
    <WithFiles
      draftKey="new:refused"
      onSend={async () => {
        throw { code: "unavailable", message: "the coordinator is not running" }
      }}
    />,
  )
  const box = screen.getByRole("textbox", { name: "Message" })

  fireEvent.change(box, { target: { value: "summarise this report" } })
  fireEvent.keyDown(box, { key: "Enter" })
  expect(await screen.findByRole("alert")).toHaveTextContent("Not sent")

  window.dispatchEvent(new Event("pagehide"))
  expect(stored()["new:refused"]).toEqual({
    text: "summarise this report",
    files: [report],
    chat: "cht_sent",
    bot: "coordinator",
  })
})

test("a page that hides as a send is refused saves the draft with its file", async () => {
  let saved: unknown
  const onSend = vi.fn<() => Promise<void>>(async () => {
    throw { code: "unavailable", message: "the coordinator is not running" }
  })
  render(
    <WithFiles
      draftKey="new:refused-and-hidden"
      onSend={onSend}
      onSendingChange={(sending) => {
        if (sending) return
        window.dispatchEvent(new Event("pagehide"))
        saved = stored()["new:refused-and-hidden"]
      }}
    />,
  )
  const box = screen.getByRole("textbox", { name: "Message" })

  fireEvent.change(box, { target: { value: "summarise this report" } })
  await act(async () => {
    fireEvent.keyDown(box, { key: "Enter" })
  })

  expect(onSend).toHaveBeenCalledWith("summarise this report", [report])
  expect(saved).toEqual({
    text: "summarise this report",
    files: [report],
    chat: "cht_sent",
    bot: "coordinator",
  })
})

test("Stop/Send swap keeps focus in the composer instead of dropping to body", async () => {
  const user = userEvent.setup()
  const onSend = vi.fn<(text: string, files: unknown[]) => Promise<void>>(async () => {})
  const onStop = vi.fn<() => void>()
  const { rerender } = render(
    <Composer onSend={onSend} onStop={onStop} working={true} botName="coordinator" />,
  )

  const box = screen.getByRole("textbox", { name: "Message" })
  const stopButton = screen.getByRole("button", { name: "Stop" })
  stopButton.focus()
  expect(document.activeElement).toBe(stopButton)

  // Agent finishes while Stop holds focus: focus returns to the composer box, not document.body.
  rerender(<Composer onSend={onSend} onStop={onStop} working={false} botName="coordinator" />)
  expect(document.activeElement).toBe(box)

  // Clicking Send returns focus to the composer box rather than dropping when Send disables.
  await user.type(box, "hello")
  const sendButton = screen.getByRole("button", { name: "Send" })
  sendButton.focus()
  await user.click(sendButton)
  expect(onSend).toHaveBeenCalledWith("hello", [])
  expect(document.activeElement).toBe(box)
})

const testSkills = [
  { name: "code-review", description: "Review pull requests" },
  { name: "deploy", description: "Ship release artifacts" },
]

const testMentions = [
  { kind: "bot" as const, id: "bot_builder", name: "builder", subtitle: "Bot" },
  { kind: "routine" as const, id: "rtn_daily", name: "daily-standup", subtitle: "Routine" },
]

test("slash picker selects skill chip with keyboard, sends prefixed message, and supports removal", async () => {
  const user = userEvent.setup()
  const onSend = vi.fn<(text: string, files: unknown[]) => Promise<void>>(async () => {})
  render(
    <Composer
      onSend={onSend}
      onStop={() => {}}
      working={false}
      botName="coordinator"
      skills={testSkills}
      mentions={testMentions}
    />,
  )

  const box = screen.getByRole("textbox", { name: "Message" })
  await user.type(box, "/")
  expect(screen.getByTestId("slash-picker")).toBeInTheDocument()

  // ArrowDown + Enter selects the second skill without sending.
  await user.keyboard("{ArrowDown}{Enter}")
  expect(onSend).not.toHaveBeenCalled()
  expect(screen.getByTestId("skill-chip")).toHaveTextContent("/deploy")
  expect(box).toHaveValue("")

  // Removing the skill chip via its button clears it.
  await user.click(screen.getByRole("button", { name: "Remove skill deploy" }))
  expect(screen.queryByTestId("skill-chip")).not.toBeInTheDocument()

  // Re-pick first skill and send with body text.
  await user.type(box, "/rev{Enter}please check PR #42{Enter}")
  expect(onSend).toHaveBeenCalledWith("/code-review\nplease check PR #42", [])
  expect(screen.queryByTestId("skill-chip")).not.toBeInTheDocument()
})

test("Enter on exact built-in slash commands (/new, /stop) sends the command even when skills match, while /ne and Tab still pick a skill", async () => {
  const user = userEvent.setup()
  const onSend = vi.fn<(text: string, files: unknown[]) => Promise<void>>(async () => {})
  const skills = [
    { name: "daily-brief", description: "Summarize daily news" },
    { name: "release-checklist", description: "One-stop release checklist" },
  ]
  render(
    <Composer
      onSend={onSend}
      onStop={() => {}}
      working={false}
      botName="coordinator"
      skills={skills}
    />,
  )

  const box = screen.getByRole("textbox", { name: "Message" })

  // Exact /new wins over a skill whose description contains "new" ("news").
  await user.type(box, "/new")
  expect(screen.getByTestId("slash-picker")).toBeInTheDocument()
  await user.keyboard("{Enter}")
  expect(onSend).toHaveBeenCalledWith("/new", [])
  expect(screen.queryByTestId("skill-chip")).not.toBeInTheDocument()
  expect(box).toHaveValue("")

  // Exact /stop wins over a skill whose description contains "stop".
  await user.type(box, "/stop")
  expect(screen.getByTestId("slash-picker")).toBeInTheDocument()
  await user.keyboard("{Enter}")
  expect(onSend).toHaveBeenCalledWith("/stop", [])
  expect(screen.queryByTestId("skill-chip")).not.toBeInTheDocument()

  // Tab on /new still explicitly picks the highlighted skill.
  await user.type(box, "/new")
  expect(screen.getByTestId("slash-picker")).toBeInTheDocument()
  await user.keyboard("{Tab}")
  expect(screen.getByTestId("skill-chip")).toHaveTextContent("/daily-brief")
  expect(onSend).toHaveBeenCalledTimes(2)
  await user.click(screen.getByRole("button", { name: "Remove skill daily-brief" }))

  // Reverse case: partial /ne + Enter still picks the matching skill.
  await user.type(box, "/ne")
  expect(screen.getByTestId("slash-picker")).toBeInTheDocument()
  await user.keyboard("{Enter}")
  expect(screen.getByTestId("skill-chip")).toHaveTextContent("/daily-brief")
  expect(onSend).toHaveBeenCalledTimes(2)
})

test("mid-path `/foo/bar` never opens slash picker and Enter sends normally", async () => {
  const user = userEvent.setup()
  const onSend = vi.fn<(text: string, files: unknown[]) => Promise<void>>(async () => {})
  render(
    <Composer
      onSend={onSend}
      onStop={() => {}}
      working={false}
      botName="coordinator"
      skills={testSkills}
    />,
  )

  const box = screen.getByRole("textbox", { name: "Message" })
  await user.type(box, "/foo/bar")
  expect(screen.queryByTestId("slash-picker")).not.toBeInTheDocument()

  await user.keyboard("{Enter}")
  expect(onSend).toHaveBeenCalledWith("/foo/bar", [])
})

test("@mention picker filters bots and routines, completes on Tab, and dismisses on Escape", async () => {
  const user = userEvent.setup()
  const onSend = vi.fn<(text: string, files: unknown[]) => Promise<void>>(async () => {})
  render(
    <Composer
      onSend={onSend}
      onStop={() => {}}
      working={false}
      botName="coordinator"
      mentions={testMentions}
    />,
  )

  const box = screen.getByRole("textbox", { name: "Message" })
  await user.type(box, "ask @dai")
  expect(screen.getByTestId("mention-picker")).toBeInTheDocument()
  expect(screen.getByRole("option", { name: "@daily-standup, Routine" })).toBeInTheDocument()

  await user.keyboard("{Tab}")
  expect(box).toHaveValue("ask @daily-standup ")
  expect(screen.queryByTestId("mention-picker")).not.toBeInTheDocument()
  expect(document.activeElement).toBe(box)

  // Opening and dismissing with Escape leaves text intact and does not send.
  await user.type(box, "@bui")
  expect(screen.getByTestId("mention-picker")).toBeInTheDocument()
  await user.keyboard("{Escape}")
  expect(screen.queryByTestId("mention-picker")).not.toBeInTheDocument()
  expect(onSend).not.toHaveBeenCalled()
})

test("stashing a draft saves it, clears the composer, and lets the owner restore or delete it", async () => {
  window.localStorage.clear()
  syncPromptStash()

  const user = userEvent.setup()
  const onSend = vi.fn<(text: string, files: unknown[]) => Promise<void>>(async () => {})
  render(
    <Composer
      onSend={onSend}
      onStop={() => {}}
      working={false}
      botName="coordinator"
      draft={{ key: "chat:cht_stash" }}
      skills={testSkills}
    />,
  )

  const box = screen.getByRole("textbox", { name: "Message" })
  expect(screen.queryByRole("button", { name: "Stash draft" })).not.toBeInTheDocument()

  await user.type(box, "/rev")
  await user.keyboard("{Enter}")
  await user.type(box, "check the migration diff carefully")

  const stashButton = screen.getByRole("button", { name: "Stash draft" })
  await user.click(stashButton)

  expect(box).toHaveValue("")
  expect(screen.queryByTestId("skill-chip")).not.toBeInTheDocument()
  expect(screen.queryByRole("button", { name: "Stash draft" })).not.toBeInTheDocument()

  // Send an urgent message while the long draft is stashed.
  await user.type(box, "urgent ping{Enter}")
  expect(onSend).toHaveBeenCalledWith("urgent ping", [])

  // Restore the stashed draft from the popover.
  const trigger = screen.getByRole("button", { name: "Stashed drafts (1)" })
  await user.click(trigger)
  await user.click(screen.getByRole("button", { name: /check the migration diff carefully/i }))

  expect(box).toHaveValue("check the migration diff carefully")
  expect(screen.getByTestId("skill-chip")).toHaveTextContent("/code-review")
  expect(document.activeElement).toBe(box)
  expect(screen.queryByRole("button", { name: /Stashed drafts/i })).not.toBeInTheDocument()

  // Stash again and delete from the popover without altering the composer.
  await user.click(screen.getByRole("button", { name: "Stash draft" }))
  await user.click(screen.getByRole("button", { name: "Stashed drafts (1)" }))
  await user.click(screen.getByRole("button", { name: "Delete stashed draft" }))

  expect(screen.queryByRole("button", { name: /Stashed drafts/i })).not.toBeInTheDocument()
  expect(box).toHaveValue("")

  window.localStorage.clear()
  syncPromptStash()
})
