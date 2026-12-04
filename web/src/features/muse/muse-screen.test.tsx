import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router"
import { act, fireEvent, render, screen, within } from "@testing-library/react"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import { SidebarProvider } from "@/components/ui/sidebar"

import { MuseScreen } from "./muse-screen"

vi.mock("@/features/browser/browser-view", () => ({
  BrowserView: () => <div data-testid="browser-view" />,
}))

beforeEach(() => {
  vi.useFakeTimers()
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

function mockMuse() {
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const path = new URL(request.url).pathname.replace("/api/v1", "")
    if (request.method === "GET" && path === "/gateway/muse") {
      return json({ accounts: [], tools_on: true })
    }
    if (request.method === "POST" && path === "/gateway/muse/sign-in") {
      return json({})
    }
    if (request.method === "POST" && path === "/gateway/muse/sign-in/check") {
      return json({ done: true, account: { label: "research" } })
    }
    return json({})
  })
}

async function renderMuse() {
  const router = createRouter({
    routeTree: createRootRoute({ component: MuseScreen }),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  })
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={queryClient}>
      <SidebarProvider>
        <RouterProvider router={router} />
      </SidebarProvider>
    </QueryClientProvider>,
  )
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0)
  })
  return view
}

// Regression (issue #1681): closing the "Signed in" Muse dialog and opening a new sign-in within 1.2s
// must cancel the old self-close timer so it never closes or resets the new sign-in.
test("closing and reopening Add account within 1.2s cancels the stale self-close timer", async () => {
  mockMuse()
  await renderMuse()

  fireEvent.click(screen.getByRole("button", { name: "Add account" }))
  const firstDialog = within(screen.getByRole("dialog"))
  fireEvent.click(firstDialog.getByRole("button", { name: "Open muse.ai" }))
  await act(async () => {})

  // First 2s poll returns done: true and schedules the 1.2s self-close timer.
  await act(async () => {
    await vi.advanceTimersByTimeAsync(2000)
  })
  expect(firstDialog.getByText("Signed in")).toBeInTheDocument()

  // Close manually before the 1.2s timer fires.
  await act(async () => {
    await vi.advanceTimersByTimeAsync(400)
  })
  fireEvent.click(firstDialog.getAllByRole("button", { name: "Close" })[0]!)
  expect(screen.queryByRole("dialog")).not.toBeInTheDocument()

  // Reopen Add account before the original 1.2s elapses and enter a new account name.
  await act(async () => {
    await vi.advanceTimersByTimeAsync(200)
  })
  fireEvent.click(screen.getByRole("button", { name: "Add account" }))
  const secondDialog = within(screen.getByRole("dialog"))
  const nameInput = secondDialog.getByLabelText("Name")
  fireEvent.change(nameInput, { target: { value: "second" } })
  expect(nameInput).toHaveValue("second")

  // Advance well past the original 1.2s timer.
  await act(async () => {
    await vi.advanceTimersByTimeAsync(2000)
  })

  expect(screen.getByRole("dialog")).toBeInTheDocument()
  expect(secondDialog.getByLabelText("Name")).toHaveValue("second")
  expect(secondDialog.getByRole("button", { name: "Open muse.ai" })).toBeInTheDocument()
})

// Normal flow: the dialog still closes itself 1.2s after Muse sign-in succeeds and resets for the next attempt.
test("closes automatically 1.2s after Muse sign-in succeeds and resets", async () => {
  mockMuse()
  await renderMuse()

  fireEvent.click(screen.getByRole("button", { name: "Add account" }))
  const dialog = within(screen.getByRole("dialog"))
  fireEvent.click(dialog.getByRole("button", { name: "Open muse.ai" }))
  await act(async () => {})

  await act(async () => {
    await vi.advanceTimersByTimeAsync(2000)
  })
  expect(dialog.getByText("Signed in")).toBeInTheDocument()

  await act(async () => {
    await vi.advanceTimersByTimeAsync(1199)
  })
  expect(screen.getByRole("dialog")).toBeInTheDocument()

  await act(async () => {
    await vi.advanceTimersByTimeAsync(1)
  })
  expect(screen.queryByRole("dialog")).not.toBeInTheDocument()

  fireEvent.click(screen.getByRole("button", { name: "Add account" }))
  const reopened = within(screen.getByRole("dialog"))
  expect(reopened.getByRole("button", { name: "Open muse.ai" })).toBeInTheDocument()
  expect(reopened.getByLabelText("Name")).toHaveValue("")
})

// Unmounting before the 1.2s timer fires cleans up the timer without errors.
test("unmounting while the 1.2s self-close timer is pending cancels it", async () => {
  mockMuse()
  const { unmount } = await renderMuse()

  fireEvent.click(screen.getByRole("button", { name: "Add account" }))
  const dialog = within(screen.getByRole("dialog"))
  fireEvent.click(dialog.getByRole("button", { name: "Open muse.ai" }))
  await act(async () => {})

  await act(async () => {
    await vi.advanceTimersByTimeAsync(2000)
  })
  expect(dialog.getByText("Signed in")).toBeInTheDocument()

  unmount()

  await act(async () => {
    await vi.advanceTimersByTimeAsync(2000)
  })
})
