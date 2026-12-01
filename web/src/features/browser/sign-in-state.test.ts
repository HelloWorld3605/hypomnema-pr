import { describe, expect, it } from "vitest"

import { nextControl, pasteHint, type ControlEvent, type OwnerControl } from "./sign-in-state"

const run = (events: ControlEvent[], from: OwnerControl = { state: "connecting", had: false }) =>
  events.reduce(nextControl, from).state

describe("nextControl", () => {
  it("watches until control is taken, then has it", () => {
    expect(run(["agent"])).toBe("watching")
    expect(run(["agent", "take"])).toBe("taking")
    expect(run(["agent", "take", "you"])).toBe("you")
  })

  it("says a take answered by the agent's control was refused", () => {
    expect(run(["agent", "take", "agent"])).toBe("refused")
  })

  it("says a take that could not be sent was refused", () => {
    expect(run(["agent", "unsent"])).toBe("refused")
  })

  it("says control was lost when it went back without the owner handing it back", () => {
    expect(run(["agent", "take", "you", "agent"])).toBe("lost")
  })

  it("is only watching once the owner handed control back", () => {
    expect(run(["agent", "take", "you", "handBack", "agent"])).toBe("watching")
  })

  it("keeps control over a reconnect while the hold lasts, and says so when it did not", () => {
    expect(run(["agent", "take", "you", "disconnected", "you"])).toBe("you")
    expect(run(["agent", "take", "you", "disconnected"])).toBe("connecting")
    expect(run(["agent", "take", "you", "disconnected", "agent"])).toBe("lost")
  })

  it("says a take whose answer was lost to a reconnect was refused when the agent still holds the tab", () => {
    expect(run(["agent", "take", "disconnected", "agent"])).toBe("refused")
    expect(run(["agent", "take", "disconnected", "you"])).toBe("you")
  })

  it("keeps saying control was refused or lost until it is taken again", () => {
    expect(run(["agent", "take", "agent", "agent"])).toBe("refused")
    expect(run(["agent", "take", "you", "agent", "agent"])).toBe("lost")
    expect(run(["agent", "take", "you", "agent", "take", "you"])).toBe("you")
  })
})

describe("pasteHint", () => {
  it("names a Mac's paste key on a Mac and Ctrl+V elsewhere (linkedin-mcp-server's PASTE_HINT)", () => {
    expect(pasteHint("MacIntel")).toBe("⌘V pastes")
    expect(pasteHint("iPhone")).toBe("⌘V pastes")
    expect(pasteHint("Win32")).toBe("Ctrl+V pastes")
    expect(pasteHint("Linux x86_64")).toBe("Ctrl+V pastes")
  })
})
