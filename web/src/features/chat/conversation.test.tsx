import { render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { beforeAll, describe, expect, test, vi } from "vitest"

import type { ChatMessage } from "@/api/generated/types.gen"

import { emptyChat, type ChatView } from "./chat-state"
import { Conversation } from "./conversation"

beforeAll(() => {
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class ResizeObserver {
      observe() {}
      unobserve() {}
      disconnect() {}
    }
  }
})

vi.mock("./chat-items", () => ({
  ChatItemView: ({ item }: { item: { key: string; message?: ChatMessage; text?: string } }) => (
    <div data-testid="chat-item" data-item-key={item.key}>
      {item.message?.text ?? item.text ?? item.key}
    </div>
  ),
}))

function makeMessages(count: number): ChatMessage[] {
  return Array.from({ length: count }, (_, i) => ({
    seq: i + 1,
    chat_id: "cht_test",
    role: i % 2 === 0 ? "owner" : "coordinator",
    text: `Message number ${i + 1}`,
    created_at: "2026-11-15T09:00:00Z",
  }))
}

function makeView(count: number, overrides: Partial<ChatView> = {}): ChatView {
  return {
    ...emptyChat,
    loaded: true,
    messages: makeMessages(count),
    ...overrides,
  }
}

describe("Conversation", () => {
  test("renders small conversations directly without virtualization", () => {
    const { container } = render(
      <Conversation view={makeView(10)} botName="Builder" empty={<div>Empty</div>} />,
    )

    expect(container.querySelector('[data-virtualized="true"]')).not.toBeInTheDocument()
    expect(screen.getAllByTestId("chat-item")).toHaveLength(10)
    expect(screen.getByText("Message number 1")).toBeInTheDocument()
    expect(screen.getByText("Message number 10")).toBeInTheDocument()
  })

  test("virtualizes long conversations (>60 items) and preserves Load earlier messages", async () => {
    const user = userEvent.setup()
    const onLoadEarlier = vi.fn<() => void>()
    const total = 120

    const { container } = render(
      <Conversation
        view={makeView(total, { earlier: true })}
        botName="Builder"
        empty={<div>Empty</div>}
        onLoadEarlier={onLoadEarlier}
      />,
    )

    const virtualBox = container.querySelector<HTMLElement>('[data-virtualized="true"]')
    expect(virtualBox).toBeInTheDocument()
    expect(Number.parseInt(virtualBox?.style.height ?? "0", 10)).toBeGreaterThan(0)

    const mounted = screen.getAllByTestId("chat-item")
    expect(mounted.length).toBeGreaterThan(0)
    expect(mounted.length).toBeLessThan(total)

    const loadEarlierBtn = screen.getByRole("button", { name: "Load earlier messages" })
    await user.click(loadEarlierBtn)
    expect(onLoadEarlier).toHaveBeenCalledTimes(1)
  })
})
