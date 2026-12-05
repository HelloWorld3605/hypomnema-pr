import { render, screen } from "@testing-library/react"
import { describe, expect, test } from "vitest"

import type { ChatMessage } from "@/api/generated/types.gen"

import { ChatItemView } from "./chat-items"
import { chatItems, chatReducer, emptyChat } from "./chat-state"

// Issue #2156 (rows 3 & 5): a moved-Runs notice stays for pi with the Run ids, while the web shows it as a small,
// muted system line with no internal ids and no message bubble.
describe("moved-Runs notice", () => {
  const renderNotice = (m: ChatMessage) => {
    const items = chatItems(chatReducer(emptyChat, { type: "message", message: m }))
    expect(items).toHaveLength(1)
    expect(items[0]?.kind).toBe("notice")

    return render(<ChatItemView item={items[0]!} working={false} botName="coordinator" />)
  }

  test("renders the new main chat notice as a muted line with no internal ids", () => {
    const piText =
      "Runs run_aaa, run_bbb moved here from chat cht_old1 when this chat became the Bot's main chat; " +
      "this chat coordinates them now and their events wake it. Read each one's current Tasks, unanswered " +
      "questions and review evidence before acting: hypomnema runs show <run> --json"

    renderNotice({
      seq: 10,
      chat_id: "cht_new1",
      role: "system",
      kind: "wake",
      text: piText,
      display_text: "2 Runs moved to this chat",
      created_at: "2026-12-05T10:00:00Z",
    })

    const note = screen.getByRole("note", { name: "Update from the control plane" })
    expect(note).toHaveClass("text-2xs", "text-muted-foreground")
    expect(note).toHaveTextContent("2 Runs moved to this chat")
    expect(note.textContent).not.toMatch(/run_|cht_/)
    expect(screen.queryByTestId("reply")).not.toBeInTheDocument()
    expect(screen.queryByTestId("owner-message")).not.toBeInTheDocument()
  })

  test("renders the former main chat line as a muted line with no internal ids", () => {
    renderNotice({
      seq: 11,
      chat_id: "cht_old1",
      role: "system",
      kind: "wake",
      text: "Run run_aaa moved to chat cht_new1, the Bot's main chat now; their events wake that chat.",
      display_text: "1 Run moved to the main chat",
      created_at: "2026-12-05T10:00:00Z",
    })

    const note = screen.getByRole("note", { name: "Update from the control plane" })
    expect(note).toHaveClass("text-2xs", "text-muted-foreground")
    expect(note).toHaveTextContent("1 Run moved to the main chat")
    expect(note.textContent).not.toMatch(/run_|cht_/)
  })

  test("renders pre-migration stored new-main notice without display_text and without internal ids", () => {
    renderNotice({
      seq: 12,
      chat_id: "cht_new1",
      role: "system",
      kind: "wake",
      text:
        "Runs run_aaa, run_bbb moved here from chat cht_old1 when this chat became the Bot's main chat; " +
        "this chat coordinates them now and their events wake it. Read each one's current Tasks, unanswered " +
        "questions and review evidence before acting: hypomnema runs show <run> --json",
      created_at: "2026-12-04T10:00:00Z",
    })

    const note = screen.getByRole("note", { name: "Update from the control plane" })
    expect(note).toHaveClass("text-2xs", "text-muted-foreground")
    expect(note.textContent).not.toMatch(/run_|cht_/)
  })

  test("renders pre-migration stored former-main notice without display_text and without internal ids", () => {
    renderNotice({
      seq: 13,
      chat_id: "cht_old1",
      role: "system",
      kind: "wake",
      text: "Runs run_aaa, run_bbb moved to chat cht_new1, the Bot's main chat now; their events wake that chat.",
      created_at: "2026-12-04T10:00:00Z",
    })

    const note = screen.getByRole("note", { name: "Update from the control plane" })
    expect(note).toHaveClass("text-2xs", "text-muted-foreground")
    expect(note.textContent).not.toMatch(/run_|cht_/)
  })
})
