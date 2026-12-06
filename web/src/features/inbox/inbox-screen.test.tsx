import { render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { beforeEach, expect, test, vi } from "vitest"

import type { Todo } from "@/api/generated/types.gen"

import { InboxScreen } from "./inbox-screen"
import type { Row } from "./inbox-state"

const rowsMock = vi.fn<() => { rows: Row[]; loading: boolean; error: null }>()

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, ...props }: React.ComponentProps<"a">) => <a {...props}>{children}</a>,
}))

vi.mock("@/components/page-header", () => ({
  PageHeader: () => null,
  PageHeading: ({ title, children }: { title: string; children?: React.ReactNode }) => (
    <div>
      <h1>{title}</h1>
      {children}
    </div>
  ),
}))

vi.mock("@/hooks/use-mobile", () => ({
  useIsMobile: () => false,
}))

vi.mock("@/features/bots/use-bots", () => ({
  useBots: () => ({ data: [] }),
  useBotNames: () => (id: string) => id,
}))

vi.mock("./use-inbox", () => ({
  useInbox: () => rowsMock(),
  useProjects: () => ({ data: [] }),
}))

vi.mock("./use-origin", () => ({
  useKeptChats: () => new Map(),
  useOrigin: () => undefined,
}))

vi.mock("./inbox-seen", () => ({
  useSeen: () => ({ unread: () => false, markSeen: () => {} }),
}))

vi.mock("./use-row-actions", () => ({
  useRowActions: () => ({
    pending: false,
    run: () => {},
    setPriority: () => {},
    setProject: () => {},
    hand: () => {},
    saveDraft: () => {},
  }),
}))

vi.mock("./scan-now", () => ({ ScanNow: () => null }))
vi.mock("./command-menu", () => ({ CommandMenu: () => null }))
vi.mock("./inbox-detail", () => ({ InboxDetail: () => <div data-testid="inbox-detail" /> }))

function makeTodoRow(id: string, title: string): Row {
  const todo: Todo = {
    id,
    revision: 1,
    title,
    notes: "",
    done_when: "",
    draft: "",
    due: { kind: "none" },
    assignee: { kind: "me" },
    state: "open",
    source: { kind: "owner" },
    created_by: { kind: "owner" },
    close_reason: "",
    evidence: [],
    stale: false,
    priority: 0,
    priority_reason: "",
    created_at: "2026-11-15T09:00:00Z",
    updated_at: "2026-11-15T09:00:00Z",
  }

  return { kind: "todo", key: `todo:${id}`, todo, needsYou: false }
}

beforeEach(() => {
  Element.prototype.scrollIntoView = vi.fn<() => void>()
})

test("InboxScreen uses roving tabindex with ArrowUp/ArrowDown/Home/End navigation", async () => {
  const user = userEvent.setup()
  rowsMock.mockReturnValue({
    rows: [
      makeTodoRow("t1", "First item"),
      makeTodoRow("t2", "Second item"),
      makeTodoRow("t3", "Third item"),
    ],
    loading: false,
    error: null,
  })

  render(<InboxScreen onSelect={vi.fn<(key: string | undefined) => void>()} />)

  const first = screen.getByRole("button", { name: "First item" })
  const second = screen.getByRole("button", { name: "Second item" })
  const third = screen.getByRole("button", { name: "Third item" })

  // Single Tab stop: only the active row has tabIndex 0.
  expect(first).toHaveAttribute("tabindex", "0")
  expect(second).toHaveAttribute("tabindex", "-1")
  expect(third).toHaveAttribute("tabindex", "-1")

  first.focus()
  await user.keyboard("{ArrowDown}")
  expect(document.activeElement).toBe(second)
  expect(first).toHaveAttribute("tabindex", "-1")
  expect(second).toHaveAttribute("tabindex", "0")

  await user.keyboard("{End}")
  expect(document.activeElement).toBe(third)
  expect(third).toHaveAttribute("tabindex", "0")

  await user.keyboard("{ArrowUp}")
  expect(document.activeElement).toBe(second)
  expect(second).toHaveAttribute("tabindex", "0")

  await user.keyboard("{Home}")
  expect(document.activeElement).toBe(first)
  expect(first).toHaveAttribute("tabindex", "0")
})

test("InboxScreen no-match empty state offers an actionable Clear filters button", async () => {
  const user = userEvent.setup()
  rowsMock.mockReturnValue({
    rows: [makeTodoRow("t1", "Reply to Sam")],
    loading: false,
    error: null,
  })

  render(<InboxScreen onSelect={vi.fn<(key: string | undefined) => void>()} />)

  const search = screen.getByRole("searchbox", { name: "Search the Inbox" })
  await user.type(search, "zzz-no-match")

  expect(screen.getByText("Nothing matches.")).toBeInTheDocument()
  const clearBtn = screen.getByRole("button", { name: "Clear filters" })
  await user.click(clearBtn)

  expect(screen.getByRole("button", { name: "Reply to Sam" })).toBeInTheDocument()
})

test("InboxScreen virtualizes large lists (>40 rows) and scrolls on keyboard navigation", async () => {
  const user = userEvent.setup()
  const onSelect = vi.fn<(key: string | undefined) => void>()
  const total = 120
  const rows = Array.from({ length: total }, (_, i) =>
    makeTodoRow(`t${i + 1}`, `Inbox task ${i + 1}`),
  )
  rowsMock.mockReturnValue({ rows, loading: false, error: null })

  const { container } = render(<InboxScreen onSelect={onSelect} />)

  // While folded to the initial group cap (5 rows), virtualization stays off.
  expect(container.querySelector('[data-virtualized="true"]')).not.toBeInTheDocument()

  // Expanding all 120 rows engages the virtualizer and mounts strictly fewer rows than total.
  await user.click(screen.getByRole("button", { name: `Show ${total - 5} more` }))
  expect(container.querySelector('[data-virtualized="true"]')).toBeInTheDocument()
  const mountedRows = container.querySelectorAll('[data-testid="inbox-row"]')
  expect(mountedRows.length).toBeGreaterThan(0)
  expect(mountedRows.length).toBeLessThan(total)

  // Roving tabindex starts on the first row; pressing End jumps to the last row and focuses it.
  const first = screen.getByRole("button", { name: "Inbox task 1" })
  expect(first).toHaveAttribute("tabindex", "0")
  first.focus()

  await user.keyboard("{End}")
  const last = screen.getByRole("button", { name: `Inbox task ${total}` })
  expect(document.activeElement).toBe(last)
  expect(last).toHaveAttribute("tabindex", "0")

  // Pressing Home jumps back to the first row and restores focus.
  await user.keyboard("{Home}")
  const firstAgain = screen.getByRole("button", { name: "Inbox task 1" })
  expect(document.activeElement).toBe(firstAgain)
  expect(firstAgain).toHaveAttribute("tabindex", "0")

  // j steps selection forward across the virtualized list.
  await user.keyboard("j")
  expect(onSelect).toHaveBeenCalledWith("todo:t1")
})
