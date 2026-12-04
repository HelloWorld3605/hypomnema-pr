import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, fireEvent, render, screen, within } from "@testing-library/react"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type { ListeningSource } from "@/api/generated/types.gen"

import { AccountPanel } from "./listening-account"

vi.mock("@/features/browser/browser-view", () => ({
  BrowserView: () => <div data-testid="browser-view" />,
}))

beforeEach(() => {
  vi.useFakeTimers()
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

const source: ListeningSource = {
  name: "x",
  label: "X",
  adds: "X posts.",
  on: true,
  group: "working",
  regressed: false,
  backends: [],
  signed: {
    consent: "Risks.",
    consented_at: "2026-11-28T08:00:00Z",
    sign_in_url: "https://x.com/login",
  },
}

function renderPanel() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <AccountPanel source={source} />
    </QueryClientProvider>,
  )
}

function mockSignIn(checkImpl?: () => Promise<Response>) {
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const path = new URL(request.url).pathname.replace("/api/v1", "")
    if (request.method === "POST" && path === "/gateway/listening/sources/x/sign-in") {
      return json({})
    }
    if (request.method === "POST" && path === "/gateway/listening/sources/x/sign-in/check") {
      return checkImpl ? checkImpl() : json({ done: true })
    }
    return json({ counts: { working: 1, unverified: 0, broken: 0, could_be_on: 0 }, sources: [] })
  })
}

// Regression (issue #1681): closing the "Signed in" dialog and starting another sign-in within 1.2s
// must cancel the old self-close timer so it never closes or resets the new sign-in.
test("closing and reopening within 1.2s cancels the stale self-close timer", async () => {
  mockSignIn()
  renderPanel()

  fireEvent.click(screen.getByRole("button", { name: "Sign in" }))
  const firstDialog = within(screen.getByRole("dialog"))
  fireEvent.click(firstDialog.getByRole("button", { name: "Open X" }))
  await act(async () => {})

  fireEvent.click(firstDialog.getByRole("button", { name: "I've signed in" }))
  await act(async () => {})
  expect(firstDialog.getByText("Signed in")).toBeInTheDocument()

  // Close manually before the 1.2s self-close timer fires.
  await act(async () => {
    await vi.advanceTimersByTimeAsync(400)
  })
  fireEvent.click(firstDialog.getAllByRole("button", { name: "Close" })[0]!)
  expect(screen.queryByRole("dialog")).not.toBeInTheDocument()

  // Start a new sign-in before the original 1.2s elapses and type into its Name field.
  await act(async () => {
    await vi.advanceTimersByTimeAsync(200)
  })
  fireEvent.click(screen.getByRole("button", { name: "Sign in" }))
  const secondDialog = within(screen.getByRole("dialog"))
  const nameInput = secondDialog.getByLabelText("Name")
  fireEvent.change(nameInput, { target: { value: "work" } })
  expect(nameInput).toHaveValue("work")

  // Advance well past the original 1.2s timer.
  await act(async () => {
    await vi.advanceTimersByTimeAsync(2000)
  })

  expect(screen.getByRole("dialog")).toBeInTheDocument()
  expect(secondDialog.getByLabelText("Name")).toHaveValue("work")
  expect(secondDialog.getByRole("button", { name: "Open X" })).toBeInTheDocument()
})

// Normal flow: the dialog still closes itself 1.2s after sign-in succeeds and resets for the next attempt.
test("closes automatically 1.2s after sign-in succeeds and resets", async () => {
  mockSignIn()
  renderPanel()

  fireEvent.click(screen.getByRole("button", { name: "Sign in" }))
  const dialog = within(screen.getByRole("dialog"))
  fireEvent.click(dialog.getByRole("button", { name: "Open X" }))
  await act(async () => {})

  fireEvent.click(dialog.getByRole("button", { name: "I've signed in" }))
  await act(async () => {})
  expect(dialog.getByText("Signed in")).toBeInTheDocument()

  await act(async () => {
    await vi.advanceTimersByTimeAsync(1199)
  })
  expect(screen.getByRole("dialog")).toBeInTheDocument()

  await act(async () => {
    await vi.advanceTimersByTimeAsync(1)
  })
  expect(screen.queryByRole("dialog")).not.toBeInTheDocument()

  // Reopening starts clean at the first step.
  fireEvent.click(screen.getByRole("button", { name: "Sign in" }))
  const reopened = within(screen.getByRole("dialog"))
  expect(reopened.getByRole("button", { name: "Open X" })).toBeInTheDocument()
  expect(reopened.getByLabelText("Name")).toHaveValue("")
})

// An in-flight check that resolves after the owner closed and reopened the dialog must not mark the new attempt done.
test("an in-flight check resolving after close does not affect a newly opened dialog", async () => {
  let resolveCheck: ((res: Response) => void) | undefined
  mockSignIn(
    () =>
      new Promise<Response>((resolve) => {
        resolveCheck = resolve
      }),
  )
  renderPanel()

  fireEvent.click(screen.getByRole("button", { name: "Sign in" }))
  const firstDialog = within(screen.getByRole("dialog"))
  fireEvent.click(firstDialog.getByRole("button", { name: "Open X" }))
  await act(async () => {})

  fireEvent.click(firstDialog.getByRole("button", { name: "I've signed in" }))
  await act(async () => {})

  // Close before the check finishes, then reopen.
  fireEvent.click(firstDialog.getByRole("button", { name: "Cancel" }))
  expect(screen.queryByRole("dialog")).not.toBeInTheDocument()

  fireEvent.click(screen.getByRole("button", { name: "Sign in" }))
  const secondDialog = within(screen.getByRole("dialog"))
  fireEvent.change(secondDialog.getByLabelText("Name"), { target: { value: "fresh" } })

  // Resolve the stale check from the first attempt.
  await act(async () => {
    resolveCheck?.(json({ done: true }))
  })
  await act(async () => {
    await vi.advanceTimersByTimeAsync(2000)
  })

  expect(screen.getByRole("dialog")).toBeInTheDocument()
  expect(secondDialog.getByLabelText("Name")).toHaveValue("fresh")
  expect(secondDialog.queryByText("Signed in")).not.toBeInTheDocument()
})
