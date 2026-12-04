import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type {
  RewindTaskRequest,
  TaskCheckpoint,
  TaskCheckpointDiff,
  TaskRewindResult,
} from "@/api/generated/types.gen"

import { TaskCheckpoints } from "./task-checkpoints"

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] })
  vi.setSystemTime(new Date("2026-12-04T12:00:00Z"))
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

const baseCheckpoints: TaskCheckpoint[] = [
  {
    id: 1,
    task_id: "tsk_1",
    dispatch_id: "dsp_1",
    phase: "pre",
    ref_name: "refs/hypomnema/checkpoints/tsk_1/dsp_1/pre",
    commit_oid: "11111111aaaa",
    head_oid: "00000000aaaa",
    status: "ready",
    created_at: "2026-12-04T11:55:00Z",
  },
  {
    id: 2,
    task_id: "tsk_1",
    dispatch_id: "dsp_1",
    phase: "post",
    ref_name: "refs/hypomnema/checkpoints/tsk_1/dsp_1/post",
    commit_oid: "22222222bbbb",
    head_oid: "00000000bbbb",
    status: "ready",
    created_at: "2026-12-04T11:58:00Z",
  },
]

function renderCheckpoints(opts: {
  active?: boolean
  initialCheckpoints?: TaskCheckpoint[]
  alreadyPushed?: boolean
}) {
  let checkpoints = [...(opts.initialCheckpoints ?? baseCheckpoints)]
  const rewindRequests: RewindTaskRequest[] = []

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const path = new URL(request.url).pathname.replace("/api/v1", "")

    if (request.method === "GET" && path === "/tasks/tsk_1/checkpoints") {
      return json({ data: checkpoints })
    }

    if (request.method === "GET" && path === "/tasks/tsk_1/checkpoints/2/diff") {
      const diff: TaskCheckpointDiff = {
        from_checkpoint_id: 1,
        to_checkpoint_id: 2,
        patch: "diff --git a/handler.go b/handler.go\n+return nil\n",
        truncated: false,
        files: [{ path: "handler.go", additions: 1, deletions: 0, binary: false }],
      }
      return json(diff)
    }

    if (request.method === "POST" && path === "/tasks/tsk_1/rewind") {
      const body = (await request.json()) as RewindTaskRequest
      rewindRequests.push(body)

      const target = checkpoints.find((c) => c.id === body.checkpoint_id) ?? checkpoints[0]!
      const undoCheckpoint: TaskCheckpoint = {
        id: Math.max(...checkpoints.map((c) => c.id)) + 1,
        task_id: "tsk_1",
        dispatch_id: "dsp_1",
        phase: "pre_rewind",
        ref_name: "refs/hypomnema/checkpoints/tsk_1/rwd_1/pre-rewind",
        commit_oid: "99999999cccc",
        head_oid: target.head_oid,
        status: "ready",
        created_at: "2026-12-04T11:59:30Z",
      }
      checkpoints = [
        ...checkpoints.map((c) => (c.id > target.id ? { ...c, status: "stale" as const } : c)),
        undoCheckpoint,
      ]

      const res: TaskRewindResult = {
        task_id: "tsk_1",
        target_checkpoint: target,
        undo_checkpoint: undoCheckpoint,
        already_pushed: Boolean(opts.alreadyPushed),
      }
      return json(res)
    }

    return json({ data: [] })
  })

  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <TaskCheckpoints taskId="tsk_1" active={Boolean(opts.active)} enabled />
    </QueryClientProvider>,
  )

  return { rewindRequests }
}

test("lists checkpoints, previews diff, rewinds with already_pushed notice, and supports undo rewind", async () => {
  const user = userEvent.setup()
  const { rewindRequests } = renderCheckpoints({ alreadyPushed: true })

  const section = await screen.findByRole("region", { name: "Checkpoints" })
  expect(within(section).getByText(/#1 · Before turn/)).toBeInTheDocument()
  expect(within(section).getByText(/#2 · After turn/)).toBeInTheDocument()
  expect(within(section).queryByRole("button", { name: "Undo rewind" })).not.toBeInTheDocument()

  // Preview diff on checkpoint #2.
  const diffButtons = within(section).getAllByRole("button", { name: "Diff" })
  await user.click(diffButtons[1]!)
  expect(await within(section).findByText("handler.go")).toBeInTheDocument()
  expect(within(section).getByText(/\+return nil/)).toBeInTheDocument()

  // Rewind to checkpoint #1 via confirmation dialog.
  const rewindButtons = within(section).getAllByRole("button", { name: "Rewind to here" })
  await user.click(rewindButtons[0]!)

  const dialog = await screen.findByRole("alertdialog")
  expect(dialog).toHaveTextContent("Rewind worktree to checkpoint #1?")
  await user.click(within(dialog).getByRole("button", { name: "Rewind worktree" }))

  expect(rewindRequests).toEqual([{ checkpoint_id: 1 }])
  expect(await within(section).findByText(/Rewound worktree to checkpoint #1/)).toBeInTheDocument()
  expect(
    within(section).getByText(
      /Commits were already pushed to the branch\. HEAD and commit history were preserved without a force-push/,
    ),
  ).toBeInTheDocument()

  // Undo rewind button appears because a ready pre_rewind checkpoint (#3) now exists.
  const undoButton = await within(section).findByRole("button", { name: "Undo rewind" })
  await user.click(undoButton)

  const undoDialog = await screen.findByRole("alertdialog")
  expect(undoDialog).toHaveTextContent("Undo rewind using checkpoint #3?")
  await user.click(within(undoDialog).getByRole("button", { name: "Undo rewind" }))

  expect(rewindRequests).toEqual([{ checkpoint_id: 1 }, { checkpoint_id: 3 }])
})

test("disables rewind and undo buttons while the worker is active", async () => {
  renderCheckpoints({
    active: true,
    initialCheckpoints: [
      ...baseCheckpoints,
      {
        id: 3,
        task_id: "tsk_1",
        dispatch_id: "dsp_1",
        phase: "pre_rewind",
        ref_name: "refs/hypomnema/checkpoints/tsk_1/rwd_1/pre-rewind",
        commit_oid: "99999999cccc",
        head_oid: "00000000aaaa",
        status: "ready",
        created_at: "2026-12-04T11:59:00Z",
      },
    ],
  })

  const section = await screen.findByRole("region", { name: "Checkpoints" })
  expect(
    within(section).getByText("Rewind is disabled while the worker is active."),
  ).toBeInTheDocument()
  for (const btn of within(section).getAllByRole("button", { name: "Rewind to here" })) {
    expect(btn).toBeDisabled()
  }
  expect(within(section).getByRole("button", { name: "Undo rewind" })).toBeDisabled()
})
