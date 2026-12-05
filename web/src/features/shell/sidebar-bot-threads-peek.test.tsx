import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type { Chat } from "@/api/generated/types.gen"

import { PEEK_LIMIT, peekThreads } from "./peek-threads"
import { SidebarBotThreadsPeek } from "./sidebar-bot-threads-peek"

const chat = (id: string, title: string, minutesAgo: number, extra: Partial<Chat> = {}): Chat => ({
  id,
  title,
  bot: "coordinator",
  working: false,
  coordinator: true,
  routine: false,
  channel: false,
  created_at: new Date(Date.now() - (minutesAgo + 10) * 60_000).toISOString(),
  updated_at: new Date(Date.now() - minutesAgo * 60_000).toISOString(),
  ...extra,
})

let deletedPaths: string[] = []

beforeEach(() => {
  deletedPaths = []
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    const url = new URL(input instanceof Request ? input.url : String(input), "http://h")
    const method = input instanceof Request ? input.method : (init?.method ?? "GET")
    if (url.pathname.startsWith("/api/v1/chats/") && method === "DELETE") {
      deletedPaths.push(url.pathname)
      return new Response(JSON.stringify({ files_left: [] }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      })
    }
    return new Response(JSON.stringify({ data: [] }), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    })
  })
})

afterEach(() => vi.restoreAllMocks())

test("peekThreads returns main chat plus up to 3 recent secondary chats, skipping routines and channels", () => {
  const chats = [
    chat("cht_main", "Main thread", 120),
    chat("cht_r1", "Recent 1", 5),
    chat("cht_routine", "Nightly run", 6, { routine: true }),
    chat("cht_channel", "Lark: Team", 7, { channel: true }),
    chat("cht_r2", "Recent 2", 10),
    chat("cht_r3", "Recent 3", 15),
    chat("cht_r4", "Older 4", 30),
    chat("cht_old_current", "Older open", 60),
  ]

  expect(peekThreads({ mainChat: "cht_main", chats }).map((c) => c.id)).toEqual([
    "cht_main",
    "cht_r1",
    "cht_r2",
    "cht_r3",
  ])
  expect(PEEK_LIMIT).toBe(3)

  // Always includes the currently viewed thread even if older than top 3.
  expect(peekThreads({ mainChat: "cht_main", chats }, "cht_old_current").map((c) => c.id)).toEqual([
    "cht_main",
    "cht_r1",
    "cht_r2",
    "cht_r3",
    "cht_old_current",
  ])
})

function renderPeek(chats: Chat[], current?: string, waiting = new Set<string>()) {
  const rootRoute = createRootRoute({
    component: () => (
      <div>
        <SidebarBotThreadsPeek
          bot="coordinator"
          name="coordinator"
          row={{ mainChat: "cht_main", chats }}
          current={current}
          waiting={waiting}
        />
        <Outlet />
      </div>
    ),
  })
  const indexRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/",
    component: () => <div data-testid="route-index">index</div>,
  })
  const chatRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/chats/$chatId",
    component: () => <div data-testid="route-chat">chat</div>,
  })
  const router = createRouter({
    routeTree: rootRoute.addChildren([indexRoute, chatRoute]),
    history: createMemoryHistory({ initialEntries: [current ? `/chats/${current}` : "/"] }),
  })
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })

  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )

  return { router }
}

test("opens on click only, lists main + 3 recent threads, and navigates on + New chat and thread click", async () => {
  const user = userEvent.setup()
  const chats = [
    chat("cht_main", "Main thread", 120),
    chat("cht_1", "Fix sidebar peek", 5),
    chat("cht_2", "Audit mobile layout", 10, { working: true }),
    chat("cht_3", "Review PR checks", 20),
    chat("cht_4", "Excluded fourth", 40),
  ]

  const { router } = renderPeek(chats, "cht_main")
  const trigger = await screen.findByRole("button", { name: "Recent threads for coordinator" })

  // Hovering does not open the popover.
  await user.hover(trigger)
  expect(screen.queryByRole("button", { name: "New chat" })).not.toBeInTheDocument()

  // Clicking opens the popover with + New chat, main thread, and 3 recent secondary threads.
  await user.click(trigger)
  expect(await screen.findByRole("button", { name: "New chat" })).toBeInTheDocument()
  expect(screen.getByRole("button", { name: /^Main thread/ })).toHaveAttribute(
    "aria-current",
    "page",
  )
  expect(screen.getByRole("button", { name: /^Fix sidebar peek/ })).toBeInTheDocument()
  expect(screen.getByRole("button", { name: /^Audit mobile layout/ })).toBeInTheDocument()
  expect(screen.getByRole("button", { name: /^Review PR checks/ })).toBeInTheDocument()
  expect(screen.queryByRole("button", { name: /Excluded fourth/ })).not.toBeInTheDocument()

  // Main thread has no delete action; working thread's delete button is disabled.
  expect(screen.queryByRole("button", { name: "Delete Main thread" })).not.toBeInTheDocument()
  expect(screen.getByRole("button", { name: "Delete Audit mobile layout" })).toBeDisabled()

  // Clicking a secondary thread navigates to that chat and closes the popover.
  await user.click(screen.getByRole("button", { name: /^Fix sidebar peek/ }))
  await waitFor(() => expect(router.state.location.pathname).toBe("/chats/cht_1"))

  // Reopen and click + New chat -> navigates to /?bot=coordinator.
  await user.click(trigger)
  await user.click(await screen.findByRole("button", { name: "New chat" }))
  await waitFor(() => {
    expect(router.state.location.pathname).toBe("/")
    expect(router.state.location.search).toEqual({ bot: "coordinator" })
  })
})

test("deletes a secondary thread after confirmation", async () => {
  const user = userEvent.setup()
  const chats = [chat("cht_main", "Main thread", 60), chat("cht_1", "Old draft", 5)]

  renderPeek(chats)
  const trigger = await screen.findByRole("button", { name: "Recent threads for coordinator" })
  await user.click(trigger)

  await user.click(await screen.findByRole("button", { name: "Delete Old draft" }))
  expect(await screen.findByRole("alertdialog")).toBeInTheDocument()
  await user.click(screen.getByRole("button", { name: "Delete" }))

  await waitFor(() => expect(deletedPaths).toEqual(["/api/v1/chats/cht_1"]))
})
