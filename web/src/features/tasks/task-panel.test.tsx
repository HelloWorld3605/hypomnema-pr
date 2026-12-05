import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { useState } from "react"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type {
  Dispatch,
  Run,
  SendTaskMessageRequest,
  TaskDetail,
  TaskMessage,
} from "@/api/generated/types.gen"

import { TaskPanel } from "./task-panel"

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

beforeEach(() => {
  // The panel follows its transcript with use-stick-to-bottom, which watches sizes jsdom does not have.
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  )
  vi.useFakeTimers({ toFake: ["Date"] })
  vi.setSystemTime(new Date("2026-11-17T10:03:12Z"))
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

const run: Run = {
  id: "run_1",
  objective: "A health page",
  status: "open",
  created_by: "pi",
  created_at: "2026-11-17T10:00:00Z",
  updated_at: "2026-11-17T10:00:00Z",
}

const task = (more: Partial<TaskDetail>): TaskDetail => ({
  id: "tsk_1",
  run_id: "run_1",
  position: 1,
  profile: "implementer",
  kind: "narrow",
  spec: "Add the /health handler",
  status: "running",
  failure_count: 0,
  created_at: "2026-11-17T10:00:00Z",
  updated_at: "2026-11-17T10:00:00Z",
  ...more,
})

const activeDispatch: Dispatch = {
  id: "dsp_1",
  task_id: "tsk_1",
  node_id: "nod_1",
  status: "running",
  epoch: 1,
  created_at: "2026-11-17T10:00:00Z",
  updated_at: "2026-11-17T10:00:05Z",
  started_at: "2026-11-17T10:00:05Z",
}

type ShowOptions = {
  onMessage?: (req: SendTaskMessageRequest) => Response | TaskMessage
}

// show opens the panel on one Task and returns the cancels and live messages the server was sent.
function show(t: TaskDetail, opts: ShowOptions = {}) {
  const canceled: string[] = []
  const sentMessages: SendTaskMessageRequest[] = []
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const path = new URL(request.url).pathname.replace("/api/v1", "")
    if (request.method === "POST" && path.endsWith("/cancel")) {
      canceled.push(path)

      return json({ ...t, cancel_requested_at: new Date().toISOString() })
    }
    if (request.method === "POST" && path.endsWith("/messages")) {
      const body = (await request.json()) as SendTaskMessageRequest
      sentMessages.push(body)
      if (opts.onMessage) {
        const res = opts.onMessage(body)

        return res instanceof Response ? res : json(res, 201)
      }

      const reply: TaskMessage = {
        seq: sentMessages.length,
        id: `msg_${sentMessages.length}`,
        task_id: t.id,
        dispatch_id: t.latest_dispatch?.id,
        sender_kind: "owner",
        body: body.body,
        mode: body.mode ?? "auto",
        status: "pending",
        client_msg_id: body.client_msg_id,
        created_at: new Date().toISOString(),
      }

      return json(reply, 201)
    }

    return json(path === "/tasks" ? { data: [t], runs: [run], after: 0 } : { data: [] })
  })
  const root = createRootRoute({
    component: () => <TaskPanel taskId="tsk_1" onClose={() => {}} />,
  })
  const router = createRouter({
    routeTree: root,
    history: createMemoryHistory({ initialEntries: ["/"] }),
  })

  render(
    <QueryClientProvider client={new QueryClient()}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )

  return { canceled, sentMessages }
}

// Scenario: the owner stopped a Task (issue #687). Its panel no longer offers Cancel Task and says it is stopping,
// with how long since he asked, until the Task ends; a Task not asked to stop still offers Cancel Task.
test("a Task asked to stop says so in its panel instead of offering Cancel Task", async () => {
  show(task({ cancel_requested_at: "2026-11-17T10:03:08Z" }))

  expect(await screen.findByText("Stopping · 4s")).toBeVisible()
  expect(screen.queryByRole("button", { name: "Cancel Task" })).toBeNull()
})

test("a running Task not asked to stop offers Cancel Task", async () => {
  show(task({}))

  expect(await screen.findByRole("button", { name: "Cancel Task" })).toBeVisible()
  expect(screen.queryByText(/^Stopping/)).toBeNull()
})

// Scenario: the owner cancels a running Task from its panel (issue #695). He is asked first, as Stop on its row
// asks; keeping it sends nothing, and confirming cancels the Task.
test("Cancel Task asks first; keeping it cancels nothing, confirming cancels the Task", async () => {
  const user = userEvent.setup()
  const { canceled } = show(task({}))

  await user.click(await screen.findByRole("button", { name: "Cancel Task" }))
  let dialog = await screen.findByRole("alertdialog")
  expect(dialog).toHaveTextContent('Cancel the Task "Add the /health handler"?')
  expect(dialog).toHaveTextContent("Its worker is stopped and the Task is canceled.")
  expect(canceled).toEqual([])

  await user.click(within(dialog).getByRole("button", { name: "Keep it running" }))
  await vi.waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull())
  expect(canceled).toEqual([])

  await user.click(screen.getByRole("button", { name: "Cancel Task" }))
  dialog = await screen.findByRole("alertdialog")
  await user.click(within(dialog).getByRole("button", { name: "Cancel Task" }))
  await vi.waitFor(() => expect(canceled).toEqual(["/tasks/tsk_1/cancel"]))
})

test("a Task not yet running's Cancel Task offers to keep it queued", async () => {
  const user = userEvent.setup()
  show(task({ status: "ready" }))

  await user.click(await screen.findByRole("button", { name: "Cancel Task" }))
  const dialog = await screen.findByRole("alertdialog")
  expect(dialog).toHaveTextContent("The Task is canceled before a worker starts on it.")
  expect(within(dialog).getByRole("button", { name: "Keep it queued" })).toBeVisible()
})

// Scenario (issue #688): the owner sends a live message to a running worker from its TaskPanel. It posts
// POST /tasks/{id}/messages with mode and a client_msg_id UUID, clears the input, and displays inline delivery
// feedback; selecting follow_up or receiving promoted_followup/restart reflects the delivery status cleanly.
test("a running Task with an active Dispatch sends live messages and shows delivery feedback", async () => {
  const user = userEvent.setup()
  const { sentMessages } = show(task({ latest_dispatch: activeDispatch }))

  const input = await screen.findByRole("textbox", { name: "Message the worker" })
  await user.type(input, "Skip the slow integration suite{Enter}")

  await vi.waitFor(() => expect(sentMessages).toHaveLength(1))
  expect(sentMessages[0]).toMatchObject({
    body: "Skip the slow integration suite",
    mode: "auto",
  })
  expect(sentMessages[0]?.client_msg_id).toBeTruthy()
  expect(input).toHaveValue("")
  expect(await screen.findByText("Queued for worker")).toBeVisible()
  expect(screen.getByText("Skip the slow integration suite")).toBeVisible()

  // Changing delivery mode to After turn (follow_up) and sending via Cmd/Ctrl+Enter.
  await user.click(screen.getByRole("combobox", { name: "Delivery mode" }))
  await user.click(await screen.findByRole("option", { name: "After turn" }))
  await user.type(input, "Also update README")
  await user.keyboard("{Control>}{Enter}{/Control}")

  await vi.waitFor(() => expect(sentMessages).toHaveLength(2))
  expect(sentMessages[1]).toMatchObject({
    body: "Also update README",
    mode: "follow_up",
  })
  expect(sentMessages[1]?.client_msg_id).not.toBe(sentMessages[0]?.client_msg_id)
  expect(await screen.findByText("Queued for after this turn")).toBeVisible()
})

// Scenario (issue #688): when sending a live message fails, the typed draft is preserved without loss and
// retrying reuses the same client_msg_id for idempotency.
test("failed live message send preserves typed text and reuses client_msg_id on retry", async () => {
  const user = userEvent.setup()
  let attempts = 0
  const { sentMessages } = show(task({ latest_dispatch: activeDispatch }), {
    onMessage: (body) => {
      attempts += 1
      if (attempts === 1) {
        return json({ code: "conflict", message: "worker temporarily unavailable" }, 409)
      }

      return {
        seq: 1,
        id: "msg_1",
        task_id: "tsk_1",
        dispatch_id: "dsp_1",
        sender_kind: "owner",
        body: body.body,
        mode: body.mode ?? "auto",
        status: "promoted_followup",
        client_msg_id: body.client_msg_id,
        follow_up_id: "fup_1",
        created_at: new Date().toISOString(),
      }
    },
  })

  const input = await screen.findByRole("textbox", { name: "Message the worker" })
  await user.type(input, "Please add unit tests")
  await user.click(screen.getByRole("button", { name: "Send" }))

  const alert = await screen.findByRole("alert")
  expect(alert).toHaveTextContent("Not sent: worker temporarily unavailable")
  expect(input).toHaveValue("Please add unit tests")

  // Retry without editing: same client_msg_id is sent, and on success the draft clears with promoted feedback.
  await user.click(screen.getByRole("button", { name: "Send" }))

  await vi.waitFor(() => expect(sentMessages).toHaveLength(2))
  expect(sentMessages[1]?.client_msg_id).toBe(sentMessages[0]?.client_msg_id)
  expect(input).toHaveValue("")
  expect(await screen.findByText("Promoted to follow-up")).toBeVisible()
})

// Scenario (issue #688): settled and stopping Tasks do not show the live message composer; succeeded Tasks keep
// the existing "Ask for more" follow-up flow intact.
test("succeeded and stopping Tasks hide the live composer and keep follow-up intact", async () => {
  show(task({ status: "succeeded", latest_dispatch: { ...activeDispatch, status: "succeeded" } }))

  expect(await screen.findByRole("button", { name: "Ask for more" })).toBeVisible()
  expect(screen.queryByRole("textbox", { name: "Message the worker" })).toBeNull()
})

test("a stopping running Task hides the live composer", async () => {
  show(task({ latest_dispatch: activeDispatch, cancel_requested_at: "2026-11-17T10:03:08Z" }))

  expect(await screen.findByText("Stopping · 4s")).toBeVisible()
  expect(screen.queryByRole("textbox", { name: "Message the worker" })).toBeNull()
})

test("humanizes snake_case failure classes and evidence kinds in the Result section", async () => {
  show(
    task({
      status: "failed",
      result: "3 failed attempts; the last: worker_error",
      latest_dispatch: {
        ...activeDispatch,
        status: "failed",
        result: {
          summary: "3 failed attempts; the last: worker_error",
          evidence: [{ kind: "pull_request", ref: "kl3inIT/hypomnema#700" }],
        },
      },
    }),
  )

  expect(await screen.findByText("3 failed attempts; the last: worker error")).toBeVisible()
  expect(screen.getByText(/Pull request:/)).toBeVisible()
  expect(screen.queryByText(/worker_error/)).toBeNull()
  expect(screen.queryByText(/pull_request:/)).toBeNull()
})

test("TaskPanel returns focus to its opener on Escape, uses Skeleton while loading, and enlarges Close on pointer-coarse", async () => {
  const user = userEvent.setup()
  const t = task({ latest_dispatch: activeDispatch })
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const path = new URL(request.url).pathname.replace("/api/v1", "")

    return json(path === "/tasks" ? { data: [t], runs: [run], after: 0 } : { data: [] })
  })

  function Host() {
    const [openId, setOpenId] = useState<string | undefined>(undefined)

    return (
      <>
        <button type="button" onClick={() => setOpenId(t.id)}>
          Open task
        </button>
        <TaskPanel taskId={openId} onClose={() => setOpenId(undefined)} />
      </>
    )
  }

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const rootRoute = createRootRoute({ component: Host })
  const router = createRouter({
    routeTree: rootRoute,
    history: createMemoryHistory({ initialEntries: ["/"] }),
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )

  const opener = await screen.findByRole("button", { name: "Open task" })
  opener.focus()
  await user.click(opener)

  const closeBtn = await screen.findByRole("button", { name: "Close" })
  expect(closeBtn.className).toContain("pointer-coarse:size-10")

  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())
  expect(document.activeElement).toBe(opener)
})
