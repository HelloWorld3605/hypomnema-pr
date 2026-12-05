import { act, render, screen } from "@testing-library/react"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import { SidebarWorkingStep } from "./sidebar-working-step"
import {
  clearChatLiveSteps,
  formatLiveToolPhrase,
  noteChatLiveStep,
  SIDEBAR_PHRASE_HOLD_MS,
  workingThreadId,
} from "./sidebar-working-step-state"

beforeEach(() => {
  vi.useFakeTimers()
  clearChatLiveSteps()
})

afterEach(() => {
  clearChatLiveSteps()
  vi.useRealTimers()
})

test("holds a live phrase for 5s and shows the latest one when the hold expires", () => {
  const { rerender } = render(<SidebarWorkingStep working phrase="Reading auth.ts" />)
  expect(screen.getByText("Reading auth.ts")).toBeInTheDocument()

  // Rapid updates within the 5s window do not flicker; the last phrase wins when the hold expires.
  act(() => {
    vi.advanceTimersByTime(1000)
  })
  rerender(<SidebarWorkingStep working phrase="Searching for login" />)
  expect(screen.getByText("Reading auth.ts")).toBeInTheDocument()

  act(() => {
    vi.advanceTimersByTime(1500)
  })
  rerender(<SidebarWorkingStep working phrase="Running pnpm test" />)
  expect(screen.getByText("Reading auth.ts")).toBeInTheDocument()

  act(() => {
    vi.advanceTimersByTime(SIDEBAR_PHRASE_HOLD_MS - 2500 - 1)
  })
  expect(screen.getByText("Reading auth.ts")).toBeInTheDocument()

  act(() => {
    vi.advanceTimersByTime(1)
  })
  expect(screen.getByText("Running pnpm test")).toBeInTheDocument()
})

test("clears immediately when the Bot finishes working", () => {
  const { rerender, container } = render(<SidebarWorkingStep working phrase="Reading auth.ts" />)
  expect(screen.getByText("Reading auth.ts")).toBeInTheDocument()

  act(() => {
    vi.advanceTimersByTime(500)
  })
  rerender(<SidebarWorkingStep working={false} phrase="Reading auth.ts" />)
  expect(container).toBeEmptyDOMElement()
})

test("shows immediately when transitioning from idle back to working", () => {
  const { rerender, container } = render(<SidebarWorkingStep working={false} />)
  expect(container).toBeEmptyDOMElement()

  act(() => {
    vi.advanceTimersByTime(200)
  })
  rerender(<SidebarWorkingStep working phrase="Editing bot-list.tsx" />)
  expect(screen.getByText("Editing bot-list.tsx")).toBeInTheDocument()
})

test("prefers live stream step from noteChatLiveStep over fallback and clears on idle", () => {
  render(<SidebarWorkingStep chatId="cht_1" working fallback="Working…" />)
  expect(screen.getByText("Working…")).toBeInTheDocument()

  act(() => {
    noteChatLiveStep("cht_1", formatLiveToolPhrase("read", { path: "web/src/app.tsx" }))
  })
  // Still held for the initial 5s window before replacing "Working…".
  expect(screen.getByText("Working…")).toBeInTheDocument()

  act(() => {
    vi.advanceTimersByTime(SIDEBAR_PHRASE_HOLD_MS)
  })
  expect(screen.getByText("Read web/src/app.tsx")).toBeInTheDocument()
})

test("workingThreadId prefers the working home chat, else the first working chat", () => {
  expect(
    workingThreadId("cht_home", [
      { id: "cht_other", working: true },
      { id: "cht_home", working: true },
    ]),
  ).toBe("cht_home")

  expect(
    workingThreadId("cht_home", [
      { id: "cht_other", working: true },
      { id: "cht_home", working: false },
    ]),
  ).toBe("cht_other")

  expect(workingThreadId("cht_home", [{ id: "cht_home", working: false }])).toBe("cht_home")
})
