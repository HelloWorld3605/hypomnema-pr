import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router"
import { act, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import { SidebarProvider } from "@/components/ui/sidebar"
import { CALM_STATUS_SCHEDULE } from "@/lib/calm-connection"
import { resetLiveConnection, setLiveConnectionState } from "@/lib/live-connection"

import { AppSidebar, LiveUpdates } from "./app-shell"

beforeEach(() => {
  window.localStorage.clear()
  document.cookie = "sidebar_state=; max-age=0; path=/"
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
  // Every list the sidebar reads is empty; the Tasks' board has its own shape.
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = new URL(input instanceof Request ? input.url : String(input), "http://h")
    const body = url.pathname.endsWith("/tasks") ? { after: 0, data: [], runs: [] } : { data: [] }
    return new Response(JSON.stringify(body), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    })
  })
})
afterEach(() => {
  resetLiveConnection()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

function open(defaultOpen = true) {
  const router = createRouter({
    routeTree: createRootRoute({ component: () => <AppSidebar /> }),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  })
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })

  render(
    <QueryClientProvider client={queryClient}>
      <SidebarProvider defaultOpen={defaultOpen}>
        <RouterProvider router={router} />
      </SidebarProvider>
    </QueryClientProvider>,
  )
}

// Scenario (issue #941): on a computer the owner hides the sidebar from its button, which leaves a strip with the
// button that brings it back; Ctrl+B does the same, and the choice is kept in the cookie for the next visit.
test("the sidebar hides and shows from its button and Ctrl+B, and remembers the choice", async () => {
  open()
  const user = userEvent.setup()

  await user.click(await screen.findByRole("button", { name: "Hide sidebar" }))
  expect(screen.getByRole("button", { name: "Show sidebar" })).toBeInTheDocument()
  expect(screen.queryByRole("link", { name: "Hypomnema" })).not.toBeInTheDocument()
  expect(document.cookie).toContain("sidebar_state=false")

  await user.keyboard("{Control>}b{/Control}")
  expect(await screen.findByRole("button", { name: "Hide sidebar" })).toBeInTheDocument()
  expect(screen.getByRole("link", { name: "Hypomnema" })).toBeInTheDocument()
  expect(document.cookie).toContain("sidebar_state=true")
})

test("a sidebar hidden last time opens hidden", async () => {
  open(false)

  expect(await screen.findByRole("button", { name: "Show sidebar" })).toBeInTheDocument()
  expect(screen.queryByRole("button", { name: "Hide sidebar" })).not.toBeInTheDocument()
})

// Scenario (issue #1093, #2156, #2165): Inbox sits at the top of the sidebar with its Needs you count and a subtle
// working dot while any Bot works; general New chat is removed (new chats start from a Bot), and secondary places live
// in the collapsible More group above Settings & Sign out.
test("the sidebar puts Inbox first, omits general New chat, and puts secondary places in More", async () => {
  vi.mocked(globalThis.fetch).mockImplementation(async (input) => {
    const url = new URL(input instanceof Request ? input.url : String(input), "http://h")
    const body = url.pathname.endsWith("/inbox/needs-you")
      ? { count: 4 }
      : url.pathname.endsWith("/chats")
        ? {
            data: [
              {
                id: "cht_1",
                bot: "coordinator",
                title: "Build release",
                last_line: "Running checks",
                working: true,
                updated_at: "2026-12-05T10:00:00Z",
              },
            ],
          }
        : url.pathname.endsWith("/bots")
          ? {
              data: [
                { id: "coordinator", name: "coordinator", main_chat: "cht_1" },
                { id: "writer", name: "writer" },
              ],
            }
          : url.pathname.endsWith("/tasks")
            ? {
                after: 0,
                data: [
                  {
                    id: "tsk_1",
                    run_id: "run_1",
                    title: "Approve deploy",
                    status: "blocked",
                    updated_at: "2026-12-05T10:00:00Z",
                  },
                ],
                runs: [{ id: "run_1", status: "open", title: "Deploy" }],
              }
            : { data: [] }
    return new Response(JSON.stringify(body), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    })
  })
  open()
  const user = userEvent.setup()

  // General New chat is removed from the sidebar (issue #2156); new chats start from a Bot.
  expect(await screen.findByRole("navigation", { name: "Places" })).toBeInTheDocument()
  expect(screen.queryByRole("link", { name: "New chat" })).not.toBeInTheDocument()

  // Inbox is the sole top-level entry in Places, showing its count and working dot.
  const places = screen.getByRole("navigation", { name: "Places" })
  const placeLinks = Array.from(places.querySelectorAll("a"), (a) => a.textContent)
  expect(placeLinks).toEqual([expect.stringMatching(/^Inbox/)])
  expect(await screen.findByLabelText("4 need you")).toBeInTheDocument()
  expect(await screen.findByTestId("inbox-working-dot")).toBeInTheDocument()

  // Bot Roster sits immediately below Inbox with 36px working-ring avatar and live line-2 status.
  const botsNav = await screen.findByRole("navigation", { name: "Bots" })
  expect(botsNav).toHaveTextContent("Working…")
  expect(botsNav).toHaveTextContent("No chat yet")
  expect(await screen.findByTestId("working-ring")).toBeInTheDocument()

  // Secondary operational places are tucked into More, which surfaces Team's waiting badge while collapsed.
  const moreToggle = screen.getByRole("button", { name: /More/ })
  expect(moreToggle).toHaveAttribute("aria-expanded", "false")
  expect(moreToggle).toHaveTextContent("1")
  expect(screen.queryByRole("link", { name: "Studio" })).not.toBeInTheDocument()

  await user.click(moreToggle)
  expect(moreToggle).toHaveAttribute("aria-expanded", "true")
  const moreNav = screen.getByRole("navigation", { name: "More" })
  const moreLinks = Array.from(moreNav.querySelectorAll("a"), (a) => a.textContent)
  expect(moreLinks).toEqual([
    expect.stringMatching(/^Team/),
    "Routines",
    "Meetings",
    "Studio",
    "Bots",
  ])
})

// Scenario (issue #2210): the global connection banner stays quiet on brief reconnect drops,
// reveals after the calm grace window, and surfaces offline and auth failures immediately.
test("LiveUpdates shows the calm connection banner only for sustained drops, offline, or auth failures", () => {
  vi.useFakeTimers()
  vi.setSystemTime(10_000)

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={queryClient}>
      <LiveUpdates />
    </QueryClientProvider>,
  )

  expect(screen.queryByRole("status")).not.toBeInTheDocument()

  act(() => {
    setLiveConnectionState("connected", 10_000)
  })
  expect(screen.queryByRole("status")).not.toBeInTheDocument()

  // Brief drop stays hidden inside the calm grace window.
  act(() => {
    setLiveConnectionState("reconnecting", 10_000)
  })
  act(() => {
    vi.advanceTimersByTime(CALM_STATUS_SCHEDULE.revealDelayMs - 100)
  })
  expect(screen.queryByRole("status")).not.toBeInTheDocument()

  // Past the grace window, the subtle banner appears.
  act(() => {
    vi.advanceTimersByTime(100)
  })
  expect(screen.getByRole("status")).toHaveTextContent("Live updates reconnecting…")

  // Offline surfaces immediately.
  act(() => {
    setLiveConnectionState("offline", 14_000)
  })
  expect(screen.getByRole("status")).toHaveTextContent("Offline — waiting for network")

  // Auth failure surfaces immediately.
  act(() => {
    setLiveConnectionState("auth-failed", 15_000)
  })
  expect(screen.getByRole("status")).toHaveTextContent("Session expired — sign in again")
})
