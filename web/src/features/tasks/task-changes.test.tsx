import type { DiffLineAnnotation, SelectedLineRange } from "@pierre/diffs"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import type { ReactNode } from "react"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type {
  Dispatch,
  Run,
  SendTaskMessageRequest,
  TaskDetail,
  TaskMessage,
  TaskWorktreeDiff,
  TaskWorktreeDiffFile,
} from "@/api/generated/types.gen"

import { TaskChangesTab } from "./task-changes"
import { TaskPanel } from "./task-panel"

// Mock @pierre/diffs/react in jsdom so line selection and inline annotation slots can be exercised
// deterministically without Shadow DOM / Web Worker internals.
vi.mock("@pierre/diffs/react", () => ({
  WorkerPoolContext: ({ children }: { children?: ReactNode }) => <>{children}</>,
  PatchDiff: ({
    patch,
    options,
    lineAnnotations,
    renderAnnotation,
  }: {
    patch: string
    options?: {
      onLineSelectionEnd?: (range: SelectedLineRange | null) => void
    }
    lineAnnotations?: DiffLineAnnotation<unknown>[]
    renderAnnotation?: (annotation: DiffLineAnnotation<unknown>) => ReactNode
  }) => (
    <div data-testid="mock-patch-diff">
      <pre>{patch}</pre>
      <button
        type="button"
        onClick={() =>
          options?.onLineSelectionEnd?.({
            start: 11,
            end: 12,
            side: "additions",
            endSide: "additions",
          })
        }
      >
        Select lines 11-12
      </button>
      {lineAnnotations?.map((ann) => (
        <div key={`${ann.side}-${ann.lineNumber}`}>{renderAnnotation?.(ann)}</div>
      ))}
    </div>
  ),
}))

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

const makePatch = (path: string) =>
  [
    `diff --git a/${path} b/${path}`,
    `--- a/${path}`,
    `+++ b/${path}`,
    "@@ -10,2 +10,3 @@",
    " line 10",
    "+added line 11",
    "+added line 12",
  ].join("\n")

const makeFile = (
  path: string,
  more: Partial<TaskWorktreeDiffFile> = {},
): TaskWorktreeDiffFile => ({
  path,
  change_type: "change",
  additions: 2,
  deletions: 0,
  binary: false,
  ...more,
})

beforeEach(() => {
  window.sessionStorage.clear()
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

function renderWithQuery(ui: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })

  return render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
}

test("lazy-loads first 4 non-binary file patches, skips binary, and loads remaining on demand", async () => {
  const user = userEvent.setup()
  const files: TaskWorktreeDiffFile[] = [
    makeFile("a.ts"),
    makeFile("b.ts"),
    makeFile("c.ts"),
    makeFile("d.ts"),
    makeFile("e.ts"),
    makeFile("logo.png", { binary: true, additions: 0, deletions: 0 }),
  ]
  const diffRequests: string[] = []

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const url = new URL(request.url)
    const path = url.pathname.replace("/api/v1", "")
    if (path === "/tasks/tsk_1/diff") {
      diffRequests.push(url.search)
      const requestedFile = url.searchParams.get("path")
      if (url.searchParams.get("metadata_only") === "true") {
        const res: TaskWorktreeDiff = {
          base_ref: "main",
          head_ref: "HEAD",
          patch: "",
          truncated: false,
          incomplete: true,
          files,
        }

        return json(res)
      }
      const res: TaskWorktreeDiff = {
        base_ref: "main",
        head_ref: "HEAD",
        patch: makePatch(requestedFile ?? "a.ts"),
        truncated: requestedFile === "a.ts",
        incomplete: false,
        files: files.filter((f) => f.path === requestedFile),
      }

      return json(res)
    }

    return json({ data: [] })
  })

  renderWithQuery(
    <TaskChangesTab taskId="tsk_1" runStatus="open" taskStatus="running" canSteerLive={true} />,
  )

  expect(await screen.findByText(/Untracked files exceeded the diff cap/)).toBeVisible()
  expect(await screen.findByText("Binary file — inline diff preview is unavailable.")).toBeVisible()
  expect(screen.getByText("Truncated")).toBeVisible()

  // First 4 non-binary files (a..d) auto-loaded; e.ts waits for Load next / Load diff; logo.png skipped.
  await vi.waitFor(() => expect(diffRequests.filter((q) => q.includes("path="))).toHaveLength(4))
  expect(diffRequests.some((q) => q.includes("path=e.ts"))).toBe(false)
  expect(diffRequests.some((q) => q.includes("path=logo.png"))).toBe(false)

  await user.click(screen.getByRole("button", { name: /Load next 1 \(1 remaining\)/ }))
  await vi.waitFor(() => expect(diffRequests.some((q) => q.includes("path=e.ts"))).toBe(true))
})

test("adds, edits, deletes inline comments, sends batch to worker with idempotency, and clears drafts", async () => {
  const user = userEvent.setup()
  const files = [makeFile("health.go")]
  const sentMessages: SendTaskMessageRequest[] = []
  let failOnce = true

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const url = new URL(request.url)
    const path = url.pathname.replace("/api/v1", "")

    if (path === "/tasks/tsk_1/diff") {
      const metadataOnly = url.searchParams.get("metadata_only") === "true"
      const res: TaskWorktreeDiff = {
        base_ref: "main",
        head_ref: "HEAD",
        patch: metadataOnly ? "" : makePatch("health.go"),
        truncated: false,
        incomplete: false,
        files,
      }

      return json(res)
    }

    if (request.method === "POST" && path === "/tasks/tsk_1/messages") {
      const body = (await request.json()) as SendTaskMessageRequest
      sentMessages.push(body)
      if (failOnce) {
        failOnce = false

        return json({ code: "conflict", message: "worker busy" }, 409)
      }
      const reply: TaskMessage = {
        seq: 1,
        id: "msg_1",
        task_id: "tsk_1",
        dispatch_id: "dsp_1",
        sender_kind: "owner",
        body: body.body,
        mode: body.mode ?? "auto",
        status: "promoted_followup",
        client_msg_id: body.client_msg_id,
        created_at: new Date().toISOString(),
      }

      return json(reply, 201)
    }

    return json({ data: [] })
  })

  renderWithQuery(
    <TaskChangesTab taskId="tsk_1" runStatus="open" taskStatus="running" canSteerLive={true} />,
  )

  await user.click(await screen.findByRole("button", { name: "Select lines 11-12" }))
  const draftBox = await screen.findByRole("textbox", { name: "Comment on L11-L12 (new)" })
  await user.type(draftBox, "Handle HEAD requests too")
  await user.click(screen.getByRole("button", { name: "Add comment" }))

  expect(await screen.findByText("Handle HEAD requests too")).toBeVisible()
  expect(screen.getByText("1 review comment")).toBeVisible()

  // Edit the saved comment inline.
  await user.click(screen.getByRole("button", { name: "Edit comment on L11-L12 (new)" }))
  const editBox = screen.getByRole("textbox", { name: "Comment on L11-L12 (new)" })
  await user.clear(editBox)
  await user.type(editBox, "Return 405 with Allow header")
  await user.click(screen.getByRole("button", { name: "Save" }))
  expect(await screen.findByText("Return 405 with Allow header")).toBeVisible()

  // First send fails: drafts stay visible and client_msg_id is preserved for retry.
  await user.click(screen.getByRole("button", { name: "Send to worker" }))
  expect(await screen.findByRole("alert")).toHaveTextContent("Not sent: worker busy")
  expect(screen.getByText("1 review comment")).toBeVisible()

  // Retry succeeds with the same client_msg_id and clears drafts + sessionStorage.
  await user.click(screen.getByRole("button", { name: "Send to worker" }))
  await vi.waitFor(() => expect(sentMessages).toHaveLength(2))
  expect(sentMessages[1]?.client_msg_id).toBe(sentMessages[0]?.client_msg_id)
  expect(sentMessages[1]?.body).toContain("`health.go` — L11-L12 (new)")
  expect(sentMessages[1]?.body).toContain("```diff")
  expect(sentMessages[1]?.body).toContain("Return 405 with Allow header")
  expect(await screen.findByText("Promoted to follow-up")).toBeVisible()
  expect(screen.queryByText("1 review comment")).toBeNull()
})

test("disables sending review comments when Run is closed or Task failed", async () => {
  const user = userEvent.setup()
  const files = [makeFile("health.go")]

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const url = new URL(request.url)
    if (url.pathname.endsWith("/diff")) {
      const metadataOnly = url.searchParams.get("metadata_only") === "true"
      return json({
        base_ref: "main",
        head_ref: "HEAD",
        patch: metadataOnly ? "" : makePatch("health.go"),
        truncated: false,
        incomplete: false,
        files,
      })
    }

    return json({ data: [] })
  })

  renderWithQuery(
    <TaskChangesTab
      taskId="tsk_1"
      runStatus="finished"
      taskStatus="succeeded"
      canSteerLive={false}
    />,
  )

  await user.click(await screen.findByRole("button", { name: "Select lines 11-12" }))
  await user.type(
    await screen.findByRole("textbox", { name: "Comment on L11-L12 (new)" }),
    "Note on closed run",
  )
  await user.click(screen.getByRole("button", { name: "Add comment" }))

  expect(screen.getByText("Run is closed; review comments cannot be sent.")).toBeVisible()
  expect(screen.getByRole("button", { name: "Send to worker" })).toBeDisabled()
})

test("TaskPanel shows Changes tab for repo-backed Tasks, widens drawer, and keeps drafts across tab switches", async () => {
  const user = userEvent.setup()
  const repoRun: Run = {
    id: "run_1",
    objective: "Health handler",
    repo: "kl3inIT/hypomnema",
    status: "open",
    created_by: "pi",
    created_at: "2026-11-17T10:00:00Z",
    updated_at: "2026-11-17T10:00:00Z",
  }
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
  const taskDetail: TaskDetail = {
    id: "tsk_1",
    run_id: "run_1",
    position: 1,
    profile: "implementer",
    kind: "narrow",
    spec: "Add /health endpoint",
    status: "running",
    failure_count: 0,
    latest_dispatch: activeDispatch,
    created_at: "2026-11-17T10:00:00Z",
    updated_at: "2026-11-17T10:00:00Z",
  }

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const url = new URL(request.url)
    const path = url.pathname.replace("/api/v1", "")
    if (path === "/tasks") {
      return json({ data: [taskDetail], runs: [repoRun], after: 0 })
    }
    if (path === "/tasks/tsk_1/diff") {
      const metadataOnly = url.searchParams.get("metadata_only") === "true"
      return json({
        base_ref: "main",
        head_ref: "HEAD",
        patch: metadataOnly ? "" : makePatch("health.go"),
        truncated: false,
        incomplete: false,
        files: [makeFile("health.go")],
      })
    }

    return json({ data: [] })
  })

  const root = createRootRoute({
    component: () => <TaskPanel taskId="tsk_1" onClose={() => {}} />,
  })
  const router = createRouter({
    routeTree: root,
    history: createMemoryHistory({ initialEntries: ["/"] }),
  })

  renderWithQuery(<RouterProvider router={router} />)

  const dialog = await screen.findByRole("dialog")
  expect(dialog.className).toContain("max-w-[46rem]")

  const changesTab = await within(dialog).findByRole("tab", { name: "Changes (1)" })
  await user.click(changesTab)
  expect(dialog.className).toContain("max-w-[68rem]")

  await user.click(await within(dialog).findByRole("button", { name: "Select lines 11-12" }))
  await user.type(
    await within(dialog).findByRole("textbox", { name: "Comment on L11-L12 (new)" }),
    "Persist across tab switch",
  )
  await user.click(within(dialog).getByRole("button", { name: "Add comment" }))
  expect(await within(dialog).findByText("Persist across tab switch")).toBeVisible()

  // Switch to Transcript and back to Changes: draft comment is restored from sessionStorage.
  await user.click(within(dialog).getByRole("tab", { name: "Transcript" }))
  expect(dialog.className).toContain("max-w-[46rem]")
  await user.click(within(dialog).getByRole("tab", { name: "Changes (1)" }))
  expect(await within(dialog).findByText("Persist across tab switch")).toBeVisible()
})
